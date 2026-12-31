package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/store"
)

// setTurns puts turns, as its JSON is spelled, into the home's agent.json.
func setTurns(t *testing.T, home, turns string) {
	t.Helper()
	p := filepath.Join(home, "agent.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	top["turns"] = json.RawMessage(turns)
	raw, err = json.Marshal(top)
	if err := errors.Join(err, os.WriteFile(p, raw, 0o600)); err != nil {
		t.Fatal(err)
	}
}

// budgetRows are the spellings of a turn budget (pull request 379's table):
// the budget used, and the configured one when it is above the ceiling.
var budgetRows = []struct {
	spelling    string
	used, above float64
}{
	{"", 2, 0}, {"null", 2, 0}, {"0", 2, 0}, {"-0", 2, 0}, {"-1", 2, 0},
	{"0.000001", 0.000001, 0}, {"1.5", 1.5, 0}, {"9999.99", 9999.99, 0},
	{"9999.999999999999", 9999.999999999998, 0},
	{"9999.9999999999999", 10000, 0}, {"10000", 10000, 0}, {"10000.0", 10000, 0}, {"1e4", 10000, 0}, {"1E+4", 10000, 0},
	{"0.1e5", 10000, 0}, {"10000.0000000000001", 10000, 0},
	{"10000.000000000001", 10000, 10000.000000000002}, {"10000.01", 10000, 10000.01}, {"10001", 10000, 10001},
	{"1.0001e4", 10000, 10001}, {"1e5", 10000, 100000}, {"1e308", 10000, 1e308},
}

func budgetTurns(spelling string) string {
	if spelling == "" {
		return `{"model":"haiku"}`
	}
	return `{"model":"haiku","daily_budget_usd":1e6,"turn_budget_usd":` + spelling + `}`
}

// pendingHost is the launcher's host on a real aicrewd, with one message
// pending, so each tick is due a turn.
type pendingHost struct {
	turnHost
	pending PendingMessage
}

func (h *pendingHost) PendingNow(context.Context) ([]PendingMessage, *PauseNote, error) {
	return []PendingMessage{h.pending}, nil, nil
}

// Every turn budget the configuration accepts is recorded the same in the
// home and on aicrewd, and is what the client is given.
func TestTurnBudgetIsRecordedOnBothSides(t *testing.T) {
	if maxTurnBudgetUSD != store.MaxTurnCostUSD {
		t.Fatalf("the launcher's ceiling is %d and aicrewd's %d", maxTurnBudgetUSD, store.MaxTurnCostUSD)
	}
	ctx := context.Background()
	// One time for the launcher and the store, a second before midnight UTC:
	// a clock of either that went on would give the rows two days.
	clock := beforeMidnight()
	now := clock()
	s := setupStepsWith(t, crewOptions{clock: clock, role: store.RoleCoordinator, steps: true, shortHome: true})
	defer swapAccess(fakeAccess{})()
	steps := serveSteps(s.d.Session.(*Engine))
	if steps == nil {
		t.Fatal("the step channel is not served")
	}
	total := 0.0
	for i, c := range budgetRows {
		t.Run("budget "+c.spelling, func(t *testing.T) {
			setTurns(t, s.cfg.Home, budgetTurns(c.spelling))
			if l := must(ReadTurnLimits(s.cfg.Home)); l.TurnBudgetUSD != c.used || l.TurnBudgetAbove != c.above || l.Model != "haiku" {
				t.Fatalf("the limits are %+v, want %v, above %v", l, c.used, c.above)
			}
			// A home without a state takes its figures from aicrewd.
			if err := os.RemoveAll(turnStatePath(s.cfg.Home)); err != nil {
				t.Fatal(err)
			}
			var given TurnSpec
			l := &TurnLoop{Home: s.cfg.Home, Client: "claude", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
				Host: &pendingHost{steps, PendingMessage{ID: fmt.Sprintf("m%d", i), Seq: int64(i + 1), Kind: "message"}},
				Now:  func() time.Time { return now }, Head: func(context.Context, string) string { return "" },
				Clean: func(context.Context, string) bool { return true },
				Run: func(_ context.Context, spec TurnSpec) TurnResult {
					given = spec
					return TurnResult{Outcome: TurnFailed, CostUSD: spec.BudgetUSD, CostSource: CostNotKnown}
				}}
			l.Tick(ctx)
			args := ClaudeTurnArgs(given)
			if at := slices.Index(args, "--max-budget-usd"); given.BudgetUSD != c.used || at < 0 ||
				args[at+1] != fmt.Sprintf("%.2f", c.used) {
				t.Fatalf("the client was given %v, %q", given.BudgetUSD, args)
			}
			total += c.used
			hub, err := steps.TurnTotals(ctx, "")
			home := readTurnState(s.cfg.Home).Days[dayOf(now)]
			if err != nil || hub.DayUSD != home || home < total*(1-1e-12) || home > total*(1+1e-12) {
				t.Errorf("the home counts %v and aicrewd %v (%v), want %v on both", home, hub.DayUSD, err, total)
			}
		})
	}
}

// A turn the launcher did not see end counts the ceiling too, whatever its
// mark keeps.
func TestTurnBudgetAboveTheCeilingAfterARestart(t *testing.T) {
	for name, kept := range map[string]float64{
		"the mark of this launcher": store.MaxTurnCostUSD, "a mark without a budget": 0, "a mark with a budget above": 20000,
	} {
		t.Run(name, func(t *testing.T) {
			e := newRestartEnv(t)
			setTurns(t, e.home, `{"turn_budget_usd":20000}`)
			e.killInTurn(t, stream(streamInit, spendUnlisted))
			st := readTurnState(e.home)
			if st.RunningBudgetUSD != store.MaxTurnCostUSD {
				t.Fatalf("the mark keeps %v", st.RunningBudgetUSD)
			}
			st.RunningBudgetUSD = kept
			if err := writeTurnState(e.home, st); err != nil {
				t.Fatal(err)
			}
			e.start()
			e.counted(t, TurnInterrupted, CostNotKnown, store.MaxTurnCostUSD)
		})
	}
}

// The launcher warns of a budget above the ceiling at its start and when the
// value changes, once each, and no turn waits for it.
func TestTurnBudgetWarnsOncePerValue(t *testing.T) {
	e := newLoopEnv(t)
	e.acks = true
	var logs bytes.Buffer
	e.loop.Log = slog.New(slog.NewTextHandler(&logs, nil))
	warned := func(step string, want ...string) {
		t.Helper()
		var got []string
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.Contains(line, "turn_budget_usd") {
				got = append(got, line)
			}
		}
		logs.Reset()
		if len(got) != len(want) {
			t.Fatalf("%s: %d warnings %q, want %q", step, len(got), got, want)
		}
		for i, w := range want {
			if !strings.Contains(got[i], "level=WARN") || !strings.Contains(got[i], "turns.turn_budget_usd in agent.json is "+w+
				" USD, above 10000 USD, the most aicrewd records for one turn: 10000 USD is used") {
				t.Fatalf("%s: %q does not say %s", step, got[i], w)
			}
		}
	}
	tick := func() {
		t.Helper()
		n := len(e.specs)
		e.host.pending = []PendingMessage{msg(fmt.Sprintf("m%d", n), "message")}
		e.tick(t)
		if len(e.specs) != n+1 {
			t.Fatal("no turn ran")
		}
	}
	setTurns(t, e.home, `{"turn_budget_usd":20000}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = e.loop.Loop(ctx)
	warned("the start", "20000")
	tick()
	tick()
	warned("the same value")
	setTurns(t, e.home, `{"turn_budget_usd":10000.01}`)
	tick()
	tick()
	warned("another value above", "10000.01")
	setTurns(t, e.home, `{"turn_budget_usd":10000}`)
	tick()
	warned("the ceiling itself")
	setTurns(t, e.home, `{"turn_budget_usd":10000.01}`)
	tick()
	warned("above again", "10000.01")
}

// check names a turns home's budget above the ceiling and does not block. A
// stop-hook home has no turns.
func TestCheckTurnBudget(t *testing.T) {
	for _, c := range []struct {
		name, mode, budget string
		want               bool
	}{
		{"above", WakeTurns, "20000", true},
		{"the ceiling", WakeTurns, "10000", false},
		{"no turns", "stop-hook", "20000", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setupCheck(t, readyTools, "aimem", "claude")
			e.installSkills(t, "1.26.1", "oh-code-review")
			path := filepath.Join(e.home, "agent.json")
			doc := readJSON(t, path)
			doc["wake"] = map[string]any{"mode": c.mode}
			raw, _ := json.Marshal(doc)
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			setTurns(t, e.home, `{"turn_budget_usd":`+c.budget+`}`)
			rep := e.check(t, "claude")
			if rep.Status == JoinBlocked || hasNotice(rep, "turns.turn_budget_usd in agent.json is 20000 USD, above 10000 USD") != c.want {
				t.Fatalf("status %s, notices %q", rep.Status, rep.Notices)
			}
		})
	}
}
