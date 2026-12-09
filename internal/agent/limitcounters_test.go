package agent

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Criterion 4 of task 01a25b11-dd8f: a turn ended by the provider's limit
// does not count toward the member's failure budget, the counts that lead
// to a stall or a hold (NoProgress, Unchanged, Unacked.Turns). Backoff is a
// delay, not such a count: its test states what the code does.

// limitedTurns are the provider-limited turns the counts are tried with:
// one whose reset the rejecting event gives, and one read from a stream in
// which a 429 follows only a warning event, which takes no reset from it.
func limitedTurns(reset time.Time) map[string]TurnResult {
	warned := ReadTurnStream(strings.NewReader(stream(rateLimitEvent("allowed_warning", "seven_day", reset.Unix()),
		`{"type":"result","subtype":"success","is_error":true,"api_error_status":429}`)), func() {})
	return map[string]TurnResult{
		"with its reset":                   {Outcome: TurnLimitReached, LimitKind: "provider", ResetAt: reset},
		"a 429 after only a warning event": warned,
	}
}

// A worker's turn that made no step counts toward its stall; a provider-
// limited turn after it leaves the count where it was.
func TestProviderLimitKeepsNoProgress(t *testing.T) {
	for name, limited := range limitedTurns(time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)) {
		e := newLoopEnv(t)
		e.host.attempt = &memberAttempt{ID: "att-1", State: "running", Phase: "working", Task: TaskRef{TaskID: "task-1"}}
		e.host.pending = []PendingMessage{msg("offer", "lifecycle")}
		e.head = "c1"
		e.next = func(TurnSpec, *fakeHost) TurnResult {
			e.host.pending = nil
			return TurnResult{Outcome: TurnFinished}
		}
		e.tick(t)
		if a := readTurnState(e.home).Attempts["att-1"]; a == nil || a.NoProgress != 1 {
			t.Fatalf("%s: the count after a turn with no step: %+v", name, a)
		}
		e.next = func(TurnSpec, *fakeHost) TurnResult { return limited }
		e.tick(t)
		st := readTurnState(e.home)
		if len(e.specs) != 2 {
			t.Fatalf("%s: %d turns, want the limited one second", name, len(e.specs))
		}
		if a := st.Attempts["att-1"]; a == nil || a.NoProgress != 1 || a.Stalled || len(e.host.calls) != 0 {
			t.Errorf("%s: a provider-limited turn moved the stall count: %+v, %d steps", name, a, len(e.host.calls))
		}
	}
}

// A worker's turn that left its handoff's CURRENT ATTEMPT section
// unchanged counts toward the handoff stall; a provider-limited turn after
// it leaves the count where it was.
func TestProviderLimitKeepsUnchanged(t *testing.T) {
	for name, limited := range limitedTurns(time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)) {
		e := newLoopEnv(t)
		e.host.attempt = &memberAttempt{ID: "att-1", State: "running", Phase: "working", Task: TaskRef{TaskID: "task-1"}}
		e.host.pending = []PendingMessage{msg("offer", "lifecycle")}
		e.staleHandoff = true
		commit := 0
		e.next = func(_ TurnSpec, h *fakeHost) TurnResult {
			h.pending = nil
			commit++
			e.head = fmt.Sprintf("c%d", commit)
			return TurnResult{Outcome: TurnFinished}
		}
		e.tick(t)
		if a := readTurnState(e.home).Attempts["att-1"]; a == nil || a.Unchanged != 1 {
			t.Fatalf("%s: the count after a turn that kept the section: %+v", name, a)
		}
		e.next = func(TurnSpec, *fakeHost) TurnResult { return limited }
		e.tick(t)
		if len(e.specs) != 2 {
			t.Fatalf("%s: %d turns, want the limited one second", name, len(e.specs))
		}
		if a := readTurnState(e.home).Attempts["att-1"]; a == nil || a.Unchanged != 1 || a.Stalled || len(e.host.calls) != 0 {
			t.Errorf("%s: a provider-limited turn moved the handoff count: %+v, %d steps", name, a, len(e.host.calls))
		}
	}
}

// A coordinator's turn that left its message unacknowledged counts; a
// provider-limited turn after the wait leaves the count where it was.
func TestProviderLimitKeepsUnackedTurns(t *testing.T) {
	for name, limited := range limitedTurns(time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)) {
		e := unackedEnv(t)
		e.tick(t)
		first := readTurnState(e.home).Unacked
		if first == nil || first.Turns != 1 {
			t.Fatalf("%s: the count after one turn: %+v", name, first)
		}
		e.ticksTo(t, first.LastEnded.Add(defaultUnackedWait))
		e.next = func(TurnSpec, *fakeHost) TurnResult { return limited }
		e.tick(t)
		if len(e.specs) != 2 {
			t.Fatalf("%s: %d turns, want the limited one second", name, len(e.specs))
		}
		if u := readTurnState(e.home).Unacked; u == nil || u.Turns != 1 {
			t.Errorf("%s: a provider-limited turn moved the count: %+v", name, u)
		}
	}
}

// Backoff is the delay before the next turn, not a count. A provider limit
// with its reset holds until the reset and sets it to 0; one without a
// reset, a 429 after only a warning event among them, takes the hour
// ladder the limit, login and model outcomes share, so an ordinary failure
// right after it waits 30 minutes rather than one (a known behaviour,
// healed by the next finished turn).
func TestProviderLimitBackoff(t *testing.T) {
	e := newLoopEnv(t)
	e.host.pending = []PendingMessage{msg("m1", "message")}
	e.next = func(TurnSpec, *fakeHost) TurnResult { return TurnResult{Outcome: TurnFailed, Error: "exit 1"} }
	e.tick(t)
	if st := readTurnState(e.home); st.Backoff != time.Minute {
		t.Fatalf("a failed turn's backoff: %s", st.Backoff)
	}
	reset := e.clock.Add(3 * time.Hour)
	e.clock = e.clock.Add(time.Minute)
	e.next = func(TurnSpec, *fakeHost) TurnResult { return limitedTurns(reset)["with its reset"] }
	e.tick(t)
	if st := readTurnState(e.home); st.Backoff != 0 || !st.HoldUntil.Equal(reset) {
		t.Fatalf("a limit with its reset: backoff %s, held until %s, want 0 and %s", st.Backoff, st.HoldUntil, reset)
	}

	e = newLoopEnv(t)
	e.host.pending = []PendingMessage{msg("m1", "message")}
	e.next = func(TurnSpec, *fakeHost) TurnResult {
		return limitedTurns(e.clock.Add(3 * time.Hour))["a 429 after only a warning event"]
	}
	e.tick(t)
	st := readTurnState(e.home)
	if st.Backoff != time.Hour || !st.HoldUntil.Equal(e.clock.Add(time.Hour)) {
		t.Fatalf("a 429 after only a warning: backoff %s, held until %s, want the hour ladder", st.Backoff, st.HoldUntil)
	}
	e.clock = st.HoldUntil
	e.next = func(TurnSpec, *fakeHost) TurnResult { return TurnResult{Outcome: TurnFailed, Error: "exit 1"} }
	e.tick(t)
	if st := readTurnState(e.home); st.Backoff != 30*time.Minute {
		t.Fatalf("a failure after a limit with no reset: backoff %s, want 30m", st.Backoff)
	}
	e.clock = readTurnState(e.home).HoldUntil
	e.next = func(TurnSpec, *fakeHost) TurnResult { return TurnResult{Outcome: TurnFinished} }
	e.tick(t)
	if st := readTurnState(e.home); st.Backoff != 0 {
		t.Fatalf("a finished turn leaves backoff %s", st.Backoff)
	}
}
