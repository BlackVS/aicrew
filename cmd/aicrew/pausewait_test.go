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
