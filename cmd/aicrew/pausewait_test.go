package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

// pause --wait over a scripted team state (aicrew task 01a28a37-d681): idle
// only from the member's report of the pause in force, unknown at the
// bound, never idle by default. No case depends on the runner's speed: the
// reads are counted, and the bound that ends a case is zero.
func TestWaitStates(t *testing.T) {
	old := pauseWaitEvery
	pauseWaitEvery = 0
	t.Cleanup(func() { pauseWaitEvery = old })
	pausedAt := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	obeyedAt := pausedAt.Add(4 * time.Second)
	seen := pausedAt.Add(-time.Minute)
	member := func(id string, obeyed time.Time) opapi.MemberState {
		return opapi.MemberState{AgentID: id, Label: "l-" + id, PauseObeyedAt: obeyed,
			Session: &opapi.MemberSession{ID: "s-" + id, LastSeenAt: seen}}
	}
	paused := &opapi.Pause{TeamID: "t", PausedAt: pausedAt}
	script := func(states ...func() (opapi.TeamState, error)) (func(context.Context) (opapi.TeamState, error), *int) {
		n := 0
		return func(context.Context) (opapi.TeamState, error) {
			i := min(n, len(states)-1)
			n++
			return states[i]()
		}, &n
	}
	state := func(team *opapi.Pause, ms ...opapi.MemberState) func() (opapi.TeamState, error) {
		return func() (opapi.TeamState, error) { return opapi.TeamState{TeamID: "t", Paused: team, Members: ms}, nil }
	}
	for _, c := range []struct {
		name    string
		states  []func() (opapi.TeamState, error)
		agent   string
		timeout time.Duration
		code    int
		reads   int
		want    []string
		absent  []string
	}{
		{name: "row 1: idle at the first read", states: []func() (opapi.TeamState, error){state(paused, member("a", obeyedAt))},
			timeout: time.Hour, reads: 1, want: []string{"l-a (a): idle since 2026-12-19T10:00:04Z: its launcher obeys the pause"},
			absent: []string{"waiting"}},
		{name: "row 2: waiting, then idle", states: []func() (opapi.TeamState, error){state(paused, member("a", time.Time{})),
			state(paused, member("a", time.Time{})), state(paused, member("a", obeyedAt))},
			timeout: time.Hour, reads: 3, want: []string{"l-a (a): waiting, a turn may be running (last seen 2026-12-19T09:59:00Z)",
				"l-a (a): idle since"}},
		{name: "rows 5, 6, 17 and 20: unknown at the bound", states: []func() (opapi.TeamState, error){state(paused, member("a", time.Time{}))},
			code: 3, reads: 1, want: []string{"l-a (a): unknown: its launcher has not reported that it obeys the pause (last seen",
				"Run the command again to wait longer."}, absent: []string{"idle"}},
		{name: "row 17: no session", states: []func() (opapi.TeamState, error){state(paused, opapi.MemberState{AgentID: "a"})},
			code: 3, reads: 1, want: []string{"a: unknown:", "(never seen)"}},
		{name: "row 9: resumed while waiting", states: []func() (opapi.TeamState, error){state(paused, member("a", time.Time{})),
			state(nil, member("a", time.Time{}))},
			timeout: time.Hour, code: 3, reads: 2, want: []string{"l-a (a): not paused: the pause was lifted while waiting"}},
		{name: "row 14: a read that fails is retried", states: []func() (opapi.TeamState, error){
			func() (opapi.TeamState, error) { return opapi.TeamState{}, errors.New("connection refused") },
			func() (opapi.TeamState, error) { return opapi.TeamState{}, errors.New("connection refused") },
			state(paused, member("a", obeyedAt))},
			timeout: time.Hour, reads: 3, want: []string{"could not be read, reading again: connection refused", "l-a (a): idle since"}},
		{name: "row 14: a read failing to the bound", states: []func() (opapi.TeamState, error){
			func() (opapi.TeamState, error) { return opapi.TeamState{}, errors.New("connection refused") }},
			code: 3, reads: 1, want: []string{"the team state named no such member before the bound"}},
		{name: "row 16: a team, idle only when all are", states: []func() (opapi.TeamState, error){
			state(paused, member("a", obeyedAt), member("b", time.Time{}))},
			code: 3, reads: 1, want: []string{"l-a (a): idle since", "l-b (b): unknown:"}},
		{name: "one member of a team", states: []func() (opapi.TeamState, error){
			state(paused, member("a", obeyedAt), member("b", time.Time{}))},
			agent: "a", timeout: time.Hour, reads: 1, want: []string{"l-a (a): idle since"}, absent: []string{"l-b"}},
		{name: "a member's own pause", states: []func() (opapi.TeamState, error){func() (opapi.TeamState, error) {
			m := member("a", obeyedAt)
			m.Paused = &opapi.Pause{TeamID: "t", AgentID: "a", PausedAt: pausedAt}
			return opapi.TeamState{TeamID: "t", Members: []opapi.MemberState{m}}, nil
		}}, timeout: time.Hour, reads: 1, want: []string{"l-a (a): idle since"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			read, n := script(c.states...)
			var stderr bytes.Buffer
			code := waitStates(context.Background(), read, c.agent, c.timeout, &stderr)
			out := stderr.String()
			if code != c.code || *n != c.reads {
				t.Fatalf("exit %d after %d reads, want %d after %d:\n%s", code, *n, c.code, c.reads, out)
			}
			for _, w := range c.want {
				if !strings.Contains(out, w) {
					t.Fatalf("no %q in:\n%s", w, out)
				}
			}
			for _, a := range c.absent {
				if strings.Contains(out, a) {
					t.Fatalf("%q in:\n%s", a, out)
				}
			}
		})
	}
}

// The answer when the check cannot be made at the end (return 1 of the
// external review): an idle read followed by reads that fail to the bound
// leaves no member idle, and a bound shorter than the time between two
// reads ends at the bound without a read after it.
func TestWaitStatesAtTheBound(t *testing.T) {
	old := pauseWaitEvery
	t.Cleanup(func() { pauseWaitEvery = old })
	pausedAt := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	member := func(id string, obeyed time.Time) opapi.MemberState {
		return opapi.MemberState{AgentID: id, Label: "l-" + id, PauseObeyedAt: obeyed,
			Session: &opapi.MemberSession{ID: "s-" + id, LastSeenAt: pausedAt}}
	}
	team := opapi.TeamState{TeamID: "t", Paused: &opapi.Pause{TeamID: "t", PausedAt: pausedAt},
		Members: []opapi.MemberState{member("a", pausedAt.Add(time.Second)), member("b", time.Time{})}}

	// Rows 9 and 14: a is idle and b waiting; then aicrewd stops answering
	// (a resume may come meanwhile) until the bound, here the context's end
	// after the third read.
	pauseWaitEvery = 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n := 0
	read := func(context.Context) (opapi.TeamState, error) {
		n++
		if n == 1 {
			return team, nil
		}
		if n == 3 {
			cancel()
		}
		return opapi.TeamState{}, errors.New("connection refused")
	}
	var stderr bytes.Buffer
	code := waitStates(ctx, read, "", time.Hour, &stderr)
	out := stderr.String()
	if code != 3 || n < 3 || strings.Contains(out, "idle since") || strings.Contains(out, "no turn runs") ||
		!strings.Contains(out, "l-a (a): unknown: the team state could not be read at the bound") ||
		!strings.Contains(out, "l-b (b): unknown: the team state could not be read at the bound") {
		t.Fatalf("exit %d after %d reads:\n%s", code, n, out)
	}
	// The same reads ending in one that succeeds answer from that read.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	n = 0
	read = func(context.Context) (opapi.TeamState, error) {
		n++
		switch {
		case n == 2:
			return opapi.TeamState{}, errors.New("connection refused")
		case n >= 3:
			cancel2()
		}
		return team, nil
	}
	stderr.Reset()
	if code := waitStates(ctx2, read, "", time.Hour, &stderr); code != 3 || n < 3 ||
		!strings.Contains(stderr.String(), "l-a (a): idle since") || !strings.Contains(stderr.String(), "l-b (b): unknown: its launcher") {
		t.Fatalf("exit %d after %d reads:\n%s", code, n, stderr.String())
	}

	// Row 20: the bound is shorter than the time between two reads. The
	// wait ends at the bound after one read, waiting; the report that the
	// next read would see is not accepted.
	pauseWaitEvery = time.Hour
	n = 0
	read = func(context.Context) (opapi.TeamState, error) {
		n++
		if n == 1 {
			return opapi.TeamState{TeamID: "t", Paused: team.Paused, Members: []opapi.MemberState{member("a", time.Time{})}}, nil
		}
		return opapi.TeamState{TeamID: "t", Paused: team.Paused, Members: []opapi.MemberState{member("a", pausedAt)}}, nil
	}
	stderr.Reset()
	if code := waitStates(context.Background(), read, "", 10*time.Millisecond, &stderr); code != 3 || n != 1 ||
		!strings.Contains(stderr.String(), "l-a (a): unknown: its launcher has not reported") {
		t.Fatalf("exit %d after %d reads:\n%s", code, n, stderr.String())
	}
}

// The flags through the real aicrewd: --wait on a pause, its bound, and
// the refusals. The members have no session, so the wait ends unknown at
// the bound (rows 15 and 17): an already paused member keeps its pause.
func TestPauseWaitFlags(t *testing.T) {
	old := pauseWaitEvery
	pauseWaitEvery = 0
	t.Cleanup(func() { pauseWaitEvery = old })
	s := serve(t)
	ctx := context.Background()
	tm := decodeTeam(t, teamCLI(t, 0, "create", "-name", "crew"))
	op := operator(t)
	a, err := s.store.CreateAgent(ctx, op, "agent-builder", store.NewAgent{Label: "builder"})
	if err == nil {
		_, err = s.store.AddMember(ctx, op, "member-builder", tm.ID, a.ID, store.RoleWorker)
	}
	if err != nil {
		t.Fatal(err)
	}
	r := memberCLI(t, 3, "pause", "-team", tm.ID, "-agent", "builder", "-wait", "-wait-timeout", "1s")
	if !strings.Contains(r.stdout, `"changed": true`) || !strings.Contains(r.stderr, "builder ("+a.ID+"): unknown:") ||
		!strings.Contains(r.stderr, "(never seen)") {
		t.Fatalf("stdout %s\nstderr %s", r.stdout, r.stderr)
	}
	r = memberCLI(t, 3, "pause", "-team", tm.ID, "-agent", "builder", "-wait", "-wait-timeout", "1s")
	if !strings.Contains(r.stderr, "the member was already paused; nothing changed") || !strings.Contains(r.stderr, "unknown:") {
		t.Fatalf("an already paused member: %s", r.stderr)
	}
	memberCLI(t, 0, "resume", "-team", tm.ID, "-agent", "builder")
	r = teamCLI(t, 3, "pause", "-team", tm.ID, "-wait", "-wait-timeout", "1s")
	if !strings.Contains(r.stderr, "builder ("+a.ID+"): unknown:") {
		t.Fatalf("the team's wait: %s", r.stderr)
	}
	teamCLI(t, 0, "resume", "-team", tm.ID)
	// A bound without --wait, out of its range, or on a resume is a usage
	// error.
	memberCLI(t, 2, "pause", "-team", tm.ID, "-agent", "builder", "-wait-timeout", "1m")
	memberCLI(t, 2, "pause", "-team", tm.ID, "-agent", "builder", "-wait", "-wait-timeout", "500ms")
	memberCLI(t, 2, "pause", "-team", tm.ID, "-agent", "builder", "-wait", "-wait-timeout", "7h")
	memberCLI(t, 2, "resume", "-team", tm.ID, "-agent", "builder", "-wait")
	teamCLI(t, 2, "resume", "-team", tm.ID, "-wait")
	teamCLI(t, 2, "pause", "-team", tm.ID, "-wait-timeout", "1m")
}
