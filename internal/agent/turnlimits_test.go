package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/store"
)

// The kinds of value a field of the turns object can hold, each by its
// spellings: what a field makes of them is the row in turnsRows.
var (
	notText   = map[string]string{"45": "a number", "1e400": "a number", "true": "true or false", "{}": "an object", "[]": "a list"}
	notNumber = map[string]string{`"7"`: "a string", `"1e2"`: "a string", `""`: "a string", "true": "true or false",
		"false": "true or false", "{}": "an object", "[]": "a list", "[7]": "a list"}
)

const (
	outOfRange = "a number out of range"
	notWhole   = "a number that is not whole or is out of range"
)

// turnsRow is one field of the turns object: the spellings that are used,
// with the value they give, those that leave the field's default, and those
// that cannot be read, with what is said of them.
type turnsRow struct {
	field     string
	get       func(TurnLimits) any
	used      map[string]any
	defaulted []string
	unread    []map[string]string
}

func turnsRows() []turnsRow {
	usd := map[string]any{"7": 7.0, "7.0": 7.0, "7.5": 7.5, "1e2": 100.0, "1E+2": 100.0, "1e-7": 1e-7}
	noUSD := []string{"null", "0", "-0", "-1", "1e-400"}
	badUSD := []map[string]string{notNumber, {"1e400": outOfRange, "-1e400": outOfRange}}
	return []turnsRow{
		{"turn_budget_usd", func(l TurnLimits) any { return l.TurnBudgetUSD }, usd, noUSD, badUSD},
		{"attempt_budget_usd", func(l TurnLimits) any { return l.AttemptBudgetUSD }, usd, noUSD, badUSD},
		{"daily_budget_usd", func(l TurnLimits) any { return l.DailyBudgetUSD }, usd, noUSD, badUSD},
		{"max_continuations", func(l TurnLimits) any { return l.MaxContinuations }, map[string]any{"0": 0, "-0": 0, "7": 7},
			[]string{"null", "-1"}, []map[string]string{notNumber, {"1.5": notWhole, "7.0": notWhole, "1e2": notWhole,
				"1e-7": notWhole, "1e400": notWhole, "99999999999999999999": notWhole}}},
		{"turn_timeout", func(l TurnLimits) any { return l.TurnTimeout },
			map[string]any{`"45m"`: 45 * time.Minute, `"0.75h"`: 45 * time.Minute, `"2700s"`: 45 * time.Minute, `"\u00345m"`: 45 * time.Minute},
			[]string{"null", `""`, `"45"`, `" 45m"`, `"45M"`, `"-45m"`, `"1ns"`, `"999h"`}, []map[string]string{notText}},
		{"unacked_wait", func(l TurnLimits) any { return l.UnackedWait },
			map[string]any{`"45m"`: 45 * time.Minute, `"0.75h"`: 45 * time.Minute, `"2700s"`: 45 * time.Minute, `"\u00345m"`: 45 * time.Minute},
			[]string{"null", `""`, `"45"`, `" 45m"`, `"45M"`, `"-45m"`, `"1ns"`, `"999h"`}, []map[string]string{notText}},
		{"model", func(l TurnLimits) any { return l.Model },
			map[string]any{`"haiku"`: "haiku", `"h\u0061iku"`: "haiku", `"claude-x[1m]"`: "claude-x[1m]"},
			[]string{"null", `""`, `" haiku"`, `"-x"`, `"a b"`, `"é"`}, []map[string]string{notText}},
	}
}

func limitsOf(turns string) TurnLimits {
	top := map[string]json.RawMessage{}
	if turns != "" {
		top["turns"] = json.RawMessage(turns)
	}
	return agentDoc{top: top}.turnLimits()
}

const unreadEnd = ". The defaults are used for all turn limits and the model"

// The table of the turns object's fields (task 01a2b351): every field by the
// kinds of value it can hold. Beside each field another is set, which only a
// field that cannot be read takes along.
func TestTurnsObjectFields(t *testing.T) {
	defaults := limitsOf("")
	for _, r := range turnsRows() {
		beside, kept := `"daily_budget_usd":33`, func(l TurnLimits) bool { return l.DailyBudgetUSD == 33 }
		if r.field == "daily_budget_usd" {
			beside, kept = `"attempt_budget_usd":33`, func(l TurnLimits) bool { return l.AttemptBudgetUSD == 33 }
		}
		at := func(value string) TurnLimits { return limitsOf(`{` + beside + `,"` + r.field + `":` + value + `}`) }
		t.Run(r.field+"/used", func(t *testing.T) {
			for v, want := range r.used {
				if l := at(v); r.get(l) != want || !kept(l) || l.Unread != "" {
					t.Errorf("%s: %v, want %v; %+v", v, r.get(l), want, l)
				}
			}
		})
		t.Run(r.field+"/default", func(t *testing.T) {
			for _, v := range r.defaulted {
				if l := at(v); r.get(l) != r.get(defaults) || !kept(l) || l.Unread != "" {
					t.Errorf("%s: %v, want the default %v; %+v", v, r.get(l), r.get(defaults), l)
				}
			}
		})
		t.Run(r.field+"/unread", func(t *testing.T) {
			for _, kinds := range r.unread {
				for v, kind := range kinds {
					l := at(v)
					if want := "turns in agent.json could not be read: " + r.field + " is " + kind + unreadEnd; l.unreadNotice() != want {
						t.Errorf("%s: %q, want %q", v, l.unreadNotice(), want)
					}
					if l.UnreadText == "" {
						t.Errorf("%s: the object's text is not kept", v)
					}
					if l.Unread, l.UnreadText = "", ""; l != defaults {
						t.Errorf("%s: %+v, want the defaults", v, l)
					}
				}
			}
		})
	}
}

// The object itself, a field written twice or in another case, and more than
// one that cannot be read.
func TestTurnsObjectAsAWhole(t *testing.T) {
	defaults := limitsOf("")
	for _, c := range []struct{ name, turns, unread string }{
		{"absent", "", ""}, {"null", "null", ""}, {"empty", "{}", ""},
		{"a list", "[]", "it is a list"}, {"a number", "7", "it is a number"}, {"an overflowing number", "1e400", "it is a number"},
		{"a string", `"x"`, "it is a string"}, {"a boolean", "true", "it is true or false"},
		{"two fields", `{"model":"haiku","daily_budget_usd":1e400,"turn_budget_usd":"20000"}`,
			"turn_budget_usd is a string, daily_budget_usd is a number out of range"},
		{"twice, the last unread", `{"turn_budget_usd":3,"turn_budget_usd":"4"}`, "turn_budget_usd is a string"},
		{"twice, the first unread", `{"turn_budget_usd":"4","turn_budget_usd":3}`, "turn_budget_usd is a string"},
		{"twice, both unread", `{"turn_budget_usd":"4","turn_budget_usd":true}`, "turn_budget_usd is a string"},
		{"twice in two cases, one unread", `{"TURN_BUDGET_USD":"4","turn_budget_usd":3}`, "turn_budget_usd is a string"},
		{"another case, unread", `{"Turn_Budget_USD":true}`, "turn_budget_usd is true or false"},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := limitsOf(c.turns)
			if l.Unread != c.unread || (l.unreadNotice() == "") != (c.unread == "") {
				t.Errorf("%q and %q, want %q", l.Unread, l.unreadNotice(), c.unread)
			}
			if l.Unread, l.UnreadText = "", ""; l != defaults {
				t.Errorf("%+v, want the defaults", l)
			}
		})
	}
	for name, c := range map[string]struct {
		turns string
		want  float64
	}{
		"twice, the last is used": {`{"turn_budget_usd":3,"turn_budget_usd":4}`, 4},
		"twice, the last is null": {`{"turn_budget_usd":3,"turn_budget_usd":null}`, defaultTurnBudgetUSD},
		"another case":            {`{"Turn_Budget_USD":3}`, 3},
		"twice in two cases":      {`{"turn_budget_usd":3,"TURN_BUDGET_USD":4}`, 4},
		"an escape in the name":   {`{"turn_budget_\u0075sd":3}`, 3},
		"beside an unknown field": {`{"turn_budget_usd":3,"nosuch":1e400}`, 3},
		"beside an unread allow":  {`{"turn_budget_usd":3,"allow":7}`, 3},
	} {
		if l := limitsOf(c.turns); l.TurnBudgetUSD != c.want || l.Unread != "" {
			t.Errorf("%s: %v and %q, want %v", name, l.TurnBudgetUSD, l.Unread, c.want)
		}
	}
	// A last null takes a number back to its default and leaves a text.
	want := defaults
	want.Model, want.TurnTimeout, want.UnackedWait = "haiku", 45*time.Minute, 45*time.Minute
	if l := limitsOf(`{"max_continuations":3,"max_continuations":null,"model":"haiku","model":null,` +
		`"turn_timeout":"45m","turn_timeout":null,"unacked_wait":"45m","unacked_wait":null}`); l != want {
		t.Errorf("a last null in each: %+v, want %+v", l, want)
	}
}

// What is said names the kind of a value and never the value, which can be
// as long as the file.
func TestTurnsObjectSaysNoValue(t *testing.T) {
	const secret = "s3cr3t-value"
	for _, v := range []string{`"` + secret + `"`, `{"` + secret + `":1}`, `["` + secret + `"]`, strings.Repeat("9", 60000)} {
		for _, f := range []string{"turn_budget_usd", "max_continuations", "turn_timeout", "model"} {
			if f == "turn_timeout" || f == "model" {
				if v[0] == '"' {
					continue // a string is what these take
				}
			}
			s := limitsOf(`{"` + f + `":` + v + `}`).unreadNotice()
			if s == "" || len(s) > 250 || strings.Contains(s, secret) || strings.Contains(s, "999") {
				t.Errorf("%s: %d bytes: %.300q", f, len(s), s)
			}
		}
	}
}

// unreadWarnings are the launcher's warnings of an unread turns object since
// the last call.
func unreadWarnings(t *testing.T, logs *bytes.Buffer) []string {
	t.Helper()
	var got []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "turns in agent.json could not be read") {
			if !strings.Contains(line, "level=WARN") {
				t.Errorf("not a warning: %q", line)
			}
			got = append(got, line)
		}
	}
	logs.Reset()
	return got
}

// The launcher runs on the defaults, says at its start and once when the
// object's text changes what it could not read, and holds no turn for it.
func TestTurnsUnreadIsSaidOncePerText(t *testing.T) {
	e := newLoopEnv(t)
	e.acks = true
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	e.loop.Log = log
	said := func(step string, want ...string) {
		t.Helper()
		got := unreadWarnings(t, &logs)
		if len(got) != len(want) {
			t.Fatalf("%s: %d warnings %q, want %q", step, len(got), got, want)
		}
		for i, w := range want {
			if !strings.Contains(got[i], w+unreadEnd) {
				t.Fatalf("%s: %q does not say %q", step, got[i], w)
			}
		}
	}
	start := func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_ = e.loop.Loop(ctx)
	}
	turn := func(budget float64, model string) {
		t.Helper()
		n := len(e.specs)
		e.host.pending = []PendingMessage{msg(fmt.Sprintf("m%d", n), "message")}
		e.tick(t)
		if len(e.specs) != n+1 || e.specs[n].BudgetUSD != budget || e.specs[n].Model != model {
			t.Fatalf("turns %+v; want one more, with %v and %q", e.specs[n:], budget, model)
		}
	}
	const bad = `{"model":"haiku","turn_budget_usd":"20000"}`
	setTurns(t, e.home, bad)
	start()
	said("the start", "turn_budget_usd is a string")
	turn(defaultTurnBudgetUSD, "")
	turn(defaultTurnBudgetUSD, "")
	said("the same text")

	doc := readJSON(t, filepath.Join(e.home, "agent.json"))
	doc["elsewhere"] = 1
	raw, _ := json.Marshal(doc)
	if err := os.WriteFile(filepath.Join(e.home, "agent.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	turn(defaultTurnBudgetUSD, "")
	said("a change elsewhere in the file")

	setTurns(t, e.home, `{"model":"haiku","turn_budget_usd":"30000"}`)
	turn(defaultTurnBudgetUSD, "")
	turn(defaultTurnBudgetUSD, "")
	said("another text with the same fault", "turn_budget_usd is a string")

	setTurns(t, e.home, `{"model":"haiku","turn_budget_usd":20000}`)
	turn(maxTurnBudgetUSD, "haiku")
	said("a text that can be read")
	setTurns(t, e.home, `{"model":"haiku","turn_budget_usd":"30000"}`)
	turn(defaultTurnBudgetUSD, "")
	said("unread again, with the text of before", "turn_budget_usd is a string")

	e.loop = &TurnLoop{Home: e.loop.Home, Client: e.loop.Client, Log: log, Host: e.loop.Host, Now: e.loop.Now,
		Head: e.loop.Head, Clean: e.loop.Clean, Run: e.loop.Run}
	start()
	said("a restart with the same text", "turn_budget_usd is a string")
	turn(defaultTurnBudgetUSD, "")
	said("a turn after the restart")
}

// check says it too, does not block, and leaves a home without turns alone.
// It reads the file: a launcher runs on the same home, and each time has read
// the other text last.
func TestCheckTurnsUnread(t *testing.T) {
	const notice = "turns in agent.json could not be read: turn_budget_usd is a string, model is true or false" + unreadEnd
	e := setupCheck(t, readyTools, "aimem", "claude")
	e.installSkills(t, "1.26.1", "oh-code-review")
	path := filepath.Join(e.home, "agent.json")
	const unread, read = `{"turn_budget_usd":"20000","model":true}`, `{"turn_budget_usd":3,"model":"haiku"}`
	launcher := newLoopEnv(t)
	launcher.home, launcher.loop.Home = e.home, e.home
	var logs bytes.Buffer
	launcher.loop.Log = slog.New(slog.NewTextHandler(&logs, nil))
	for _, c := range []struct {
		name, mode, turns string
		want              bool
	}{
		{"unread", WakeTurns, unread, true},
		{"repaired", WakeTurns, read, false},
		{"unread again", WakeTurns, unread, true},
		{"no turns", "stop-hook", unread, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			doc := readJSON(t, path)
			doc["wake"] = map[string]any{"mode": c.mode}
			raw, _ := json.Marshal(doc)
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			other := unread
			if c.turns == unread {
				other = read
			}
			setTurns(t, e.home, other)
			launcher.tick(t)
			if got := unreadWarnings(t, &logs); (len(got) == 1) != (other == unread) {
				t.Fatalf("the launcher warned %q of %s", got, other)
			}
			setTurns(t, e.home, c.turns)
			if rep := e.check(t, "claude"); rep.Status == JoinBlocked || hasNotice(rep, notice) != c.want {
				t.Fatalf("status %s, notices %q", rep.Status, rep.Notices)
			}
		})
	}
}

// costRows are a recorded cost by its source: only one that is not known is
// counted as the ceiling when it is above.
var costRows = []struct {
	source        string
	cost, counted float64
}{
	{CostNotKnown, 20000, 10000}, {CostNotKnown, 10000.01, 10000}, {CostNotKnown, 1e308, 10000},
	{CostNotKnown, 10000, 10000}, {CostNotKnown, 9999.99, 9999.99}, {CostNotKnown, 2, 2},
	{CostLowerBound, 20000, 20000}, {CostUnpriced, 20000, 20000}, {CostNoCall, 0, 0},
}

// A completed record an older launcher left with its mark, unreported, is
// counted in the home and reported to aicrewd at the same amount. The log's
// line stays as it was written.
func TestTurnRestartCountsAnOlderRecordAtTheCeiling(t *testing.T) {
	for _, c := range costRows {
		t.Run(fmt.Sprintf("%s %v", c.source, c.cost), func(t *testing.T) {
			e := newRestartEnv(t)
			e.killInTurn(t, stream(streamInit, spendUnlisted))
			st := readTurnState(e.home)
			rec := *st.Running
			rec.EndedAt, rec.Outcome, rec.CostUSD, rec.CostSource = e.clock, TurnFinished, c.cost, c.source
			st.RunningBudgetUSD = c.cost
			if err := errors.Join(appendTurnRecord(e.home, rec), writeTurnState(e.home, st)); err != nil {
				t.Fatal(err)
			}
			logged := must(os.ReadFile(filepath.Join(e.home, filepath.FromSlash(TurnLogFile))))
			e.start()
			st = readTurnState(e.home)
			r, ok := e.hub.turns[rec.ID]
			if day := st.Days[dayOf(rec.StartedAt)]; day != c.counted || st.attempt("att-1").CostUSD != c.counted ||
				!ok || r.CostUSD != c.counted || r.CostSource != c.source || len(st.Unreported) != 0 || st.Running != nil {
				t.Errorf("the home counts %v and %v, aicrewd %+v; want %v", day, st.attempt("att-1").CostUSD, r, c.counted)
			}
			if now := must(os.ReadFile(filepath.Join(e.home, filepath.FromSlash(TurnLogFile)))); !bytes.Equal(now, logged) {
				t.Errorf("the log changed:\n%s\nbefore:\n%s", now, logged)
			}
		})
	}
}

// A report an older launcher could not send waits in the state at its budget.
// It reaches a real aicrewd at the ceiling; a known cost above it is refused
// and dropped, as before. The home keeps the higher total it counted then.
func TestQueuedReportOfAnOlderLauncherIsSentAtTheCeiling(t *testing.T) {
	ctx := context.Background()
	clock := beforeMidnight()
	now := clock()
	s := setupStepsWith(t, crewOptions{clock: clock, role: store.RoleCoordinator, steps: true, shortHome: true})
	defer swapAccess(fakeAccess{})()
	steps := serveSteps(s.d.Session.(*Engine))
	if steps == nil {
		t.Fatal("the step channel is not served")
	}
	hub, home := 0.0, 0.0
	for i, c := range costRows {
		t.Run(fmt.Sprintf("%s %v", c.source, c.cost), func(t *testing.T) {
			var logs bytes.Buffer
			l := &TurnLoop{Home: s.cfg.Home, Client: "claude", Log: slog.New(slog.NewTextHandler(&logs, nil)),
				Host: &pendingHost{steps, PendingMessage{ID: fmt.Sprintf("m%d", i), Seq: int64(i + 1), Kind: "message"}},
				Now:  func() time.Time { return now }, Head: func(context.Context, string) string { return "" },
				Clean: func(context.Context, string) bool { return true },
				Run:   func(context.Context, TurnSpec) TurnResult { t.Error("a turn ran"); return TurnResult{} }}
			home += c.cost
			st := turnState{Days: map[string]float64{dayOf(now): home},
				Unreported: []turnReport{{ID: fmt.Sprintf("old-%d", i), CostUSD: c.cost, CostSource: c.source}}}
			l.reportTurns(ctx, &st)
			refused := c.counted > store.MaxTurnCostUSD
			if !refused {
				hub += c.counted
			}
			got, err := steps.TurnTotals(ctx, "")
			if err != nil || got.DayUSD != hub || st.Days[dayOf(now)] != home || len(st.Unreported) != 0 {
				t.Errorf("aicrewd counts %v (%v), want %v; the home %v, want %v; still queued %+v",
					got.DayUSD, err, hub, st.Days[dayOf(now)], home, st.Unreported)
			}
			if strings.Contains(logs.String(), "aicrewd refused the turn's cost") != refused {
				t.Errorf("refused %v, the log: %s", refused, logs.String())
			}
		})
	}
}
