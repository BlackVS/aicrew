package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// coordinatorEnv is a coordinator's loop with one message pending.
func coordinatorEnv(t *testing.T) *loopEnv {
	t.Helper()
	e := newLoopEnv(t)
	e.host.role = "coordinator"
	e.give(lifecycleMsg("n1", nil, "A note."))
	e.next = func(_ TurnSpec, h *fakeHost) TurnResult { h.ack("n1"); return TurnResult{Outcome: TurnFinished} }
	return e
}

// briefPart is the brief's part under heading, up to the next part.
func briefPart(t *testing.T, brief, heading string) string {
	t.Helper()
	i := strings.Index(brief, "\n## "+heading+"\n")
	if i < 0 {
		t.Fatalf("no part %q in:\n%s", heading, brief)
	}
	rest := brief[i+1:]
	if j := strings.Index(rest[3:], "\n## "); j >= 0 {
		rest = rest[:j+4]
	}
	return rest
}

// inOrder fails unless each of want is in got, in that order.
func inOrder(t *testing.T, got string, want ...string) {
	t.Helper()
	last := -1
	for _, w := range want {
		i := strings.Index(got, w)
		if i <= last {
			t.Fatalf("%q missing or out of order:\n%s", w, got)
		}
		last = i
	}
}

// A coordinator's brief names its open escalations, oldest first, with
// their category, urgency, age, task and the question's first line.
func TestBriefOpenEscalations(t *testing.T) {
	e := coordinatorEnv(t)
	task := &TaskRef{HubID: "hub-1", ProjectID: "project-1", TaskID: "task-9"}
	e.host.openEsc = []fakeEsc{
		{ID: "esc-1", Question: "Which base?\nThe second line.", Category: "scope", Urgency: "high",
			CreatedAt: e.clock.Add(-72 * time.Hour), Task: task},
		{ID: "esc-2", Question: "Merge now?", Category: "merge", Urgency: "normal", CreatedAt: e.clock.Add(-5 * time.Hour),
			Task: task},
		{ID: "esc-3", Question: "Later?", Category: "other", Urgency: "low", CreatedAt: e.clock.Add(-30 * time.Minute),
			Task: task},
	}
	e.tick(t)
	got := briefPart(t, promptBrief(t, lastPrompt(e)), "Your open escalations")
	inOrder(t, got,
		"- Escalation esc-1 (scope, high, open for 3 days, task task-9): Which base?\n",
		"- Escalation esc-2 (merge, normal, open for 5 h, task task-9): Merge now?\n",
		"- Escalation esc-3 (other, low, open for 30 min, task task-9): Later?\n")
	if strings.Contains(got, "second line") || strings.Contains(got, "More are open") {
		t.Fatalf("the part:\n%s", got)
	}

	t.Run("none", func(t *testing.T) {
		e := coordinatorEnv(t)
		e.tick(t)
		if got := briefPart(t, promptBrief(t, lastPrompt(e)), "Your open escalations"); !strings.Contains(got, "None are open.") {
			t.Fatalf("the part:\n%s", got)
		}
	})
	// An unread page is named as such, never as none.
	t.Run("not read", func(t *testing.T) {
		e := coordinatorEnv(t)
		e.loop.Host = garbledEscalations{e.host}
		e.tick(t)
		got := briefPart(t, promptBrief(t, lastPrompt(e)), "Your open escalations")
		if !strings.Contains(got, "could not be read for the brief") || strings.Contains(got, "None") {
			t.Fatalf("the part:\n%s", got)
		}
	})
	// A field the page does not give is named unknown, never a value.
	t.Run("unknown values", func(t *testing.T) {
		e := coordinatorEnv(t)
		e.host.openEsc = []fakeEsc{{ID: "esc-1", Question: "Q?"}}
		e.tick(t)
		got := briefPart(t, promptBrief(t, lastPrompt(e)), "Your open escalations")
		if !strings.Contains(got, "- Escalation esc-1 (unknown, unknown, open for an unknown time, task unknown): Q?\n") {
			t.Fatalf("the part:\n%s", got)
		}
	})
	// One page is read: a next cursor is a line, not a second read.
	t.Run("more pages", func(t *testing.T) {
		e := coordinatorEnv(t)
		e.host.escPage = 20
		for i := range 25 {
			e.host.openEsc = append(e.host.openEsc, fakeEsc{ID: fmt.Sprintf("esc-%02d", i), Question: "Q?",
				CreatedAt: e.clock})
		}
		e.tick(t)
		got := briefPart(t, promptBrief(t, lastPrompt(e)), "Your open escalations")
		if strings.Count(got, "- Escalation ") != 20 || !strings.Contains(got, "More are open") ||
			len(e.callsOf("escalations")) != 1 {
			t.Fatalf("%d reads; the part:\n%s", len(e.callsOf("escalations")), got)
		}
	})
	// The whole part, its heading and closing lines included, holds at most
	// maxBriefTeam bytes; it counts the lines left out and, for a page with
	// a cursor, still says more are open.
	t.Run("at its bound", func(t *testing.T) {
		e := coordinatorEnv(t)
		e.host.escPage = 20
		for i := range 21 {
			e.host.openEsc = append(e.host.openEsc, fakeEsc{ID: fmt.Sprintf("esc-%02d", i),
				Question: strings.Repeat("q", 2*maxBriefText), Category: strings.Repeat("c", 600), CreatedAt: e.clock})
		}
		e.tick(t)
		got := briefPart(t, promptBrief(t, lastPrompt(e)), "Your open escalations")
		n := strings.Count(got, "- Escalation ")
		if n == 0 || n == 20 || !strings.Contains(got, fmt.Sprintf("%d more were left out", 20-n)) ||
			!strings.Contains(got, "More are open") || len("\n"+got) > maxBriefTeam {
			t.Fatalf("%d lines in %d bytes:\n%s", n, len(got), got)
		}
	})
	// Lines that fit within the room the closing line would take need no
	// count: twenty lines just under the bound are all carried.
	t.Run("all fit", func(t *testing.T) {
		e := coordinatorEnv(t)
		for i := range 20 {
			e.host.openEsc = append(e.host.openEsc, fakeEsc{ID: fmt.Sprintf("esc-%02d", i), Question: "Q?",
				Category: strings.Repeat("c", 300), CreatedAt: e.clock})
		}
		e.tick(t)
		got := briefPart(t, promptBrief(t, lastPrompt(e)), "Your open escalations")
		if strings.Count(got, "- Escalation ") != 20 || strings.Contains(got, "left out") || len("\n"+got) > maxBriefTeam {
			t.Fatalf("%d bytes:\n%s", len(got), got)
		}
	})
	// A home's opaque forge token that straddles the question's cut is
	// redacted before the cut, so no part of it reaches the brief.
	t.Run("a token at the cut", func(t *testing.T) {
		e := coordinatorEnv(t)
		const token = "zq9opaquevalue7k3m2x8w"
		provisionTestForge(t, e.home, "forge.example.test", token)
		e.host.openEsc = []fakeEsc{{ID: "esc-1", Question: strings.Repeat("a", maxEscalationLine-10) + token,
			CreatedAt: e.clock}}
		e.tick(t)
		p := lastPrompt(e)
		if strings.Contains(p, token[:4]) || !strings.Contains(briefPart(t, promptBrief(t, p), "Your open escalations"),
			redacted[:4]) {
			t.Fatalf("the brief:\n%s", p)
		}
	})
}

// A tick whose stuck set waits reads the open escalations once, and the
// brief carries that read's first page.
func TestBriefEscalationsReuseTheTicksRead(t *testing.T) {
	e := stuckEnv(t)
	e.tick(t)
	e.give(actionMsg("m2", TaskRef{HubID: "hub-1", ProjectID: "project-1", TaskID: "task-2"}))
	reads := len(e.callsOf("escalations"))
	e.tick(t)
	if n := len(e.callsOf("escalations")) - reads; n != 1 || len(e.specs) != 2 {
		t.Fatalf("%d reads, %d turns", n, len(e.specs))
	}
	got := briefPart(t, promptBrief(t, lastPrompt(e)), "Your open escalations")
	if !strings.Contains(got, "- Escalation ") || !strings.Contains(got, stuckPrefix) {
		t.Fatalf("the part:\n%s", got)
	}
}

// writeLines writes vs as JSON lines at rel in home.
func writeLines(t *testing.T, home, rel string, vs ...any) {
	t.Helper()
	var b strings.Builder
	for _, v := range vs {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(append(raw, '\n'))
	}
	p := filepath.Join(home, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func handledOf(home string) string {
	l := &TurnLoop{Home: home, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	var b strings.Builder
	l.briefHandled(&b)
	return b.String()
}

// What the launcher handled since the last turn started, one line per
// action from the mechanics log: older actions are left out, and one that
// has a start and no completion is named as not completed.
func TestBriefHandled(t *testing.T) {
	home := t.TempDir()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	writeLines(t, home, TurnLogFile, TurnRecord{ID: "r1", StartedAt: t0.Add(-time.Hour)}, TurnRecord{ID: "r2", StartedAt: t0})
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	set := stuckIdentity("agent-1", t0)
	writeLines(t, home, MechanicsLogFile,
		mechanicsEntry{At: at(-5), Phase: mechanicsStarted, ID: "old", Action: "acknowledge", Acknowledgement: ackDelivery,
			Messages: messagesOf([]string{"m0"}), Attempt: "att-0"},
		mechanicsEntry{At: at(-5), Phase: mechanicsCompleted, ID: "old", Action: "acknowledge", Acknowledgement: ackDelivery,
			Messages: messagesOf([]string{"m0"}), Attempt: "att-0", Result: "done"},
		mechanicsEntry{At: at(1), Phase: mechanicsStarted, ID: "d", Action: "acknowledge", Acknowledgement: ackDelivery,
			Messages: messagesOf([]string{"m1", "m2"}), Attempt: "att-1"},
		mechanicsEntry{At: at(1), Phase: mechanicsCompleted, ID: "d", Action: "acknowledge", Acknowledgement: ackDelivery,
			Messages: messagesOf([]string{"m1", "m2"}), Attempt: "att-1", Result: "done"},
		mechanicsEntry{At: at(2), Phase: mechanicsStarted, ID: "e", Action: "escalate", Messages: messagesOf([]string{"m3"}),
			Set: set},
		mechanicsEntry{At: at(2), Phase: mechanicsCompleted, ID: "e", Action: "escalate", Messages: messagesOf([]string{"m3"}),
			Set: set, Escalation: "esc-1", Result: "done"},
		mechanicsEntry{At: at(3), Phase: mechanicsStarted, ID: "a", Action: "acknowledge", Acknowledgement: ackStuckSet,
			Messages: messagesOf([]string{"m3"}), Set: set, Escalation: "esc-1"},
	)
	got := handledOf(home)
	inOrder(t, got,
		"Since the last turn started (2026-12-01T09:00:00Z)",
		"- 2026-12-01T09:01:00Z, done: acknowledged a confirmed delivery of attempt att-1; messages m1, m2.\n",
		"- 2026-12-01T09:02:00Z, done: raised the escalation of stuck set \""+set+"\" (escalation esc-1); messages m3.\n",
		"- 2026-12-01T09:03:00Z, not completed, the launcher stopped before its answer: acknowledged stuck set \""+set+
			"\", whose messages wait for its escalation (escalation esc-1); messages m3.\n")
	if strings.Contains(got, "m0") || strings.Contains(got, "left out") || strings.Contains(got, "not read") {
		t.Fatalf("the part:\n%s", got)
	}

	t.Run("nothing since", func(t *testing.T) {
		home := t.TempDir()
		writeLines(t, home, TurnLogFile, TurnRecord{ID: "r1", StartedAt: t0})
		if got := handledOf(home); !strings.Contains(got, "Nothing since the last turn started.") {
			t.Fatalf("the part:\n%s", got)
		}
	})
	// Without a turn record the part says it lists the log's tail, not
	// what happened since a turn.
	t.Run("start unknown", func(t *testing.T) {
		home := t.TempDir()
		writeLines(t, home, MechanicsLogFile, mechanicsEntry{At: at(1), Phase: mechanicsCompleted, ID: "x",
			Action: "escalate", Set: set, Result: "refused: invalid_request"},
			mechanicsEntry{Phase: mechanicsCompleted, ID: "y", Action: "acknowledge", Acknowledgement: ackDelivery})
		got := handledOf(home)
		if !strings.Contains(got, "The start of the last turn is not known") || strings.Contains(got, "Since the last") ||
			!strings.Contains(got, ", refused: invalid_request: raised the escalation") ||
			!strings.Contains(got, "- at an unknown time, unknown: acknowledged a confirmed delivery of attempt unknown; "+
				"no message.") {
			t.Fatalf("the part:\n%s", got)
		}
	})
	// The newest are kept at the bound, the whole part within it, and a line
	// counts the rest.
	t.Run("at its bound", func(t *testing.T) {
		home := t.TempDir()
		writeLines(t, home, TurnLogFile, TurnRecord{ID: "r1", StartedAt: t0})
		var es []any
		for i := range 100 {
			es = append(es, mechanicsEntry{At: at(i + 1), Phase: mechanicsCompleted, ID: fmt.Sprintf("e%d", i),
				Action: "escalate", Messages: messagesOf([]string{fmt.Sprintf("m%d", i)}), Set: strings.Repeat("s", 300),
				Result: "done"})
		}
		writeLines(t, home, MechanicsLogFile, es...)
		got := handledOf(home)
		kept := strings.Count(got, "\n- ")
		if kept == 0 || kept == 100 || !strings.Contains(got, fmt.Sprintf("(%d older action(s) were left out at the "+
			"brief's bound: `%s` has them.)", 100-kept, MechanicsLogFile)) || !strings.Contains(got, "; messages m99.") ||
			strings.Contains(got, "; messages m0.") || len(got) > maxBriefTeam {
			t.Fatalf("%d bytes:\n%s", len(got), got)
		}
	})
	// Lines that fill the part exactly are all kept, with no notice; one
	// byte more and the notice counts what it left out.
	for _, over := range []int{0, 1} {
		t.Run(fmt.Sprintf("%d bytes past the room", over), func(t *testing.T) {
			home := t.TempDir()
			writeLines(t, home, TurnLogFile, TurnRecord{ID: "r1", StartedAt: t0})
			room := maxBriefTeam - len("\n## Handled by the launcher without a turn\n\n") -
				len("Since the last turn started (2026-12-01T09:00:00Z), oldest first:\n\n")
			var es []mechanicsEntry
			size := 0
			for i := 0; size < room-200; i++ {
				e := mechanicsEntry{At: at(i + 1), Phase: mechanicsCompleted, ID: fmt.Sprintf("e%d", i),
					Action: "escalate", Messages: messagesOf([]string{fmt.Sprintf("m%d", i)}), Set: "s", Result: "done"}
				es = append(es, e)
				size += len(handledLine(e)) + 1
			}
			es[0].Set = strings.Repeat("s", 1+room-size+over)
			var vs []any
			for _, e := range es {
				vs = append(vs, e)
			}
			writeLines(t, home, MechanicsLogFile, vs...)
			got := handledOf(home)
			left := strings.Contains(got, "left out")
			if over == 0 && (len(got) != maxBriefTeam || left || !strings.Contains(got, "; messages m0.")) ||
				over == 1 && (len(got) > maxBriefTeam || !left || strings.Contains(got, "; messages m0.")) {
				t.Fatalf("%d bytes:\n%s", len(got), got)
			}
		})
	}
	// A log longer than the tail read: the actions before it are named as
	// not read, never counted.
	t.Run("past the tail", func(t *testing.T) {
		home := t.TempDir()
		writeLines(t, home, TurnLogFile, TurnRecord{ID: "r1", StartedAt: t0})
		var es []any
		for i := range 300 {
			es = append(es, mechanicsEntry{At: at(i + 1), Phase: mechanicsCompleted, ID: fmt.Sprintf("e%d", i),
				Action: "escalate", Set: strings.Repeat("s", 300), Result: "done"})
		}
		writeLines(t, home, MechanicsLogFile, es...)
		got := handledOf(home)
		if !strings.Contains(got, "older action(s) were left out at the brief's bound, and any actions before the last "+
			"64 KiB of `logs/mechanics.jsonl` were not read.)") || len(got) > maxBriefTeam {
			t.Fatalf("%d bytes:\n%s", len(got), got)
		}
	})
}

// The held messages are dropped before the brief's ten are counted, so a
// turn started for a message behind ten held ones carries it (task comment
// 872, from the external review of #298).
func TestBriefCarriesTheTurnsOwnMessage(t *testing.T) {
	e := newLoopEnv(t)
	e.host.role, e.host.paged = "coordinator", true
	held := heldMessages{}
	for i := range 10 {
		id := fmt.Sprintf("h%d", i)
		e.give(lifecycleMsg(id, nil, "Held."))
		held[id] = true
	}
	e.give(lifecycleMsg("own", nil, "The turn's own."))
	in := briefInput{trigger: "a message", pending: []PendingMessage{{ID: "own", Kind: "lifecycle"}}, held: held}
	in.status.Session.Role = "coordinator"
	out := e.loop.brief(t.Context(), in)
	if !slices.Equal(out.ids, []string{"own"}) || !strings.Contains(out.text, "The turn's own.") {
		t.Fatalf("carried %v:\n%s", out.ids, out.text)
	}
}

// With every part at its bound, the brief stays within its own and keeps
// its last part.
func TestBriefCoordinatorPartsAtTheBound(t *testing.T) {
	e := coordinatorEnv(t)
	for i := range 20 {
		e.host.openEsc = append(e.host.openEsc, fakeEsc{ID: fmt.Sprintf("esc-%02d", i),
			Question: strings.Repeat("q", maxBriefText), Category: strings.Repeat("c", 600), CreatedAt: e.clock})
	}
	writeLines(t, e.home, TurnLogFile, TurnRecord{ID: "r0", StartedAt: e.clock.Add(-time.Hour)})
	var es []any
	for i := range 100 {
		es = append(es, mechanicsEntry{At: e.clock.Add(-time.Duration(100-i) * time.Second), Phase: mechanicsCompleted,
			ID: fmt.Sprintf("e%d", i), Action: "escalate", Set: strings.Repeat("s", 300), Result: "done"})
	}
	writeLines(t, e.home, MechanicsLogFile, es...)
	for i := range 10 {
		e.give(lifecycleMsg(fmt.Sprintf("n%d", i+2), nil, strings.Repeat("n", 4*maxBriefText)))
	}
	e.next = func(TurnSpec, *fakeHost) TurnResult { return TurnResult{Outcome: TurnFinished} }
	e.tick(t)
	p := promptBrief(t, lastPrompt(e))
	if len(p) > maxBriefBytes || !strings.HasSuffix(p, briefFetch("coordinator", kindCoordinator)) ||
		!strings.Contains(p, "The brief was cut at its bound") {
		t.Fatalf("the brief is %d bytes:\n%s", len(p), p)
	}
}
