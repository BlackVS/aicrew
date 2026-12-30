package agent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/store"
)

// frozenClock is the store's clock in these tests: it moves only by advance.
type frozenClock struct{ at atomic.Int64 }

func freeze(s *stepEnv) *frozenClock {
	c := &frozenClock{}
	c.at.Store(time.Now().UnixNano())
	s.store.SetClock(c.now)
	return c
}

func (c *frozenClock) now() time.Time          { return time.Unix(0, c.at.Load()).UTC() }
func (c *frozenClock) advance(d time.Duration) { c.at.Add(int64(d)) }

// newSession is a launcher that starts again after a person ended its
// session: it enters the team anew.
func (s *stepEnv) newSession(t *testing.T) (before, after string) {
	t.Helper()
	ctx := context.Background()
	before = s.e.SessionID()
	if _, err := s.store.StopSession(ctx, s.operator, "stop-"+before, before); err != nil {
		t.Fatal(err)
	}
	e := s.engine(t)
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	s.e, s.d.Session = e, e
	if after = e.SessionID(); after == "" || after == before {
		t.Fatalf("the launcher did not enter anew: %q, then %q", before, after)
	}
	return before, after
}

// creatingCase is a step that creates its attempt, and the member's role.
type creatingCase struct {
	name, path, op string
	role           store.Role
	body           func(s *stepEnv, t *testing.T, task string, expires time.Time) any
}

func creatingCases() []creatingCase {
	taskOf := func(id string) map[string]any {
		return map[string]any{"hub_id": "hub-test", "project_id": "project-t", "task_id": id}
	}
	return []creatingCase{
		{"offer", attemptsPath, "attempt.offer", store.RoleCoordinator, func(s *stepEnv, t *testing.T, task string, expires time.Time) any {
			return s.offerBody(t, map[string]any{"task": taskOf(task), "expires_at": expires.Format(time.RFC3339Nano)})
		}},
		{"claim", attemptsPath + "/claim", "attempt.claim", store.RoleIndependent, func(s *stepEnv, t *testing.T, task string, _ time.Time) any {
			b := s.claimBody()
			b["task"] = taskOf(task)
			return b
		}},
	}
}

// attemptIDs are the attempts of task-1, oldest first.
func (s *stepEnv) attemptIDs(t *testing.T) []string {
	t.Helper()
	return s.strings(t, `SELECT id FROM attempts WHERE task_id = 'task-1' ORDER BY id`)
}

func (s *stepEnv) strings(t *testing.T, query string, args ...any) []string {
	t.Helper()
	db, err := sql.Open("sqlite", storeDSN(s.storePath))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// refusedAs begins another step under a new key and says how it is refused.
func (s *stepEnv) refusedAs(t *testing.T, key string, req StepRequest) string {
	t.Helper()
	_, _, err := s.d.Crew.BeginStep(context.Background(), key, s.e.token, req.Path, req.Body)
	var ref *Refusal
	if !errors.As(err, &ref) {
		t.Fatalf("the begin %s was not refused: %v", key, err)
	}
	return ref.Code
}

// settlesAt lets the reconciler look one nanosecond before after has passed
// and once it has, and fails the test unless only the second look settles.
func (s *stepEnv) settlesAt(t *testing.T, c *frozenClock, id string, after time.Duration) {
	t.Helper()
	ctx := context.Background()
	c.advance(after - time.Nanosecond)
	if a, set, err := s.store.ReconcileStep(ctx, fileReader{root: s.root}, id); err != nil || set.Settled || a.State == store.AttemptClosed {
		t.Fatalf("attempt settled before %s: %+v %+v %v", after, a, set, err)
	}
	c.advance(time.Nanosecond)
	if a, set, err := s.store.ReconcileStep(ctx, fileReader{root: s.root}, id); err != nil || !set.Settled || a.State != store.AttemptClosed {
		t.Fatalf("attempt not settled after %s: %+v %+v %v", after, a, set, err)
	}
}

func (s *stepEnv) recordCount(t *testing.T) int {
	t.Helper()
	p, err := s.d.Pending()
	if err != nil {
		t.Fatal(err)
	}
	return len(p)
}

// A step that began in one session and is recovered in the member's next one
// (row A6). aicrewd keeps an offer's and a claim's receipt per session, so the
// replay does not find it.
func TestBegunStepInANewSession(t *testing.T) {
	const unsent = store.ProofLifetime + store.NoneFinalAfter
	for _, c := range creatingCases() {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			s := setupSteps(t, c.role)
			clock := freeze(s)
			start := clock.now()
			since := func() time.Duration { return clock.now().Sub(start) }
			f := loadFakeReservations(s.root)
			f.Tasks["task-2"] = &fakeTaskState{Project: "project-t", Revision: 3, Content: f.Tasks["task-1"].Content}
			f.save(s.root)
			expires := start.Add(6 * 24 * time.Hour)

			s.d.crash = func(p string) bool { return p == "begun" }
			if _, err := s.run(t, c.path, c.body(s, t, "task-1", expires)); !errors.Is(err, errCrashed) {
				t.Fatalf("the crash: %v", err)
			}
			s.d.crash = nil
			first := s.attemptIDs(t)[0]
			s.newSession(t)

			// Moment 1: the first attempt is open, so the replay is refused
			// (task_busy), and the settle says that the step is pending.
			results, err := s.d.Recover(ctx)
			if err != nil || len(results) != 1 || results[0].Settled || results[0].AttemptID != first || s.recordCount(t) != 1 || len(s.attemptIDs(t)) != 1 {
				t.Fatalf("moment 1: %+v %v, %d records, attempts %v", results, err, s.recordCount(t), s.attemptIDs(t))
			}
			t.Logf("moment 1, at %s: pending; records 1, attempts 1", since())

			// The first attempt ends NoneFinalAfter after the session did.
			s.settlesAt(t, clock, first, store.NoneFinalAfter)
			t.Logf("the reconciler closes the first attempt %s after the old session's end: %q", store.NoneFinalAfter, s.attempt(t, first).CloseReason)

			// Moment 2: the replay begins a second attempt, never sent.
			sends := len(s.mutations(t))
			_, err = s.d.Recover(ctx)
			ids := s.attemptIDs(t)
			if err == nil || !strings.Contains(err.Error(), "the step's begin answered request key") || len(ids) != 2 || s.recordCount(t) != 1 {
				t.Fatalf("moment 2: %v, attempts %v, %d records", err, ids, s.recordCount(t))
			}
			second := s.attempt(t, ids[1])
			if len(s.mutations(t)) != sends {
				t.Fatal("moment 2 sent something to aimem")
			}
			hold, err := fileReader{root: s.root}.HoldStatus(ctx, second.Task)
			if err != nil || hold.State != store.ScopeNone || second.ReservationID != "" {
				t.Fatalf("moment 2: a hold: %+v %v, reservation %q", hold, err, second.ReservationID)
			}
			task := s.refusedAs(t, "other-1", s.request(t, c.path, c.body(s, t, "task-1", expires)))
			place := s.refusedAs(t, "other-2", s.request(t, c.path, c.body(s, t, "task-2", expires)))
			if task != "task_busy" || place != "agent_busy" {
				t.Fatalf("moment 2: another step on the task %s, another task for the worker %s", task, place)
			}
			var out *WorkOutstanding
			if err := s.e.Leave(ctx); !errors.As(err, &out) {
				t.Fatalf("moment 2: leave with the second attempt open: %v", err)
			}
			t.Logf("moment 2, at %s: a second attempt, state %s; sent to aimem: nothing; aimem's hold: %s; the task: %s; the worker's place: %s; leaving: work_outstanding",
				since(), second.State, hold.State, task, place)

			// Moment 3: a recovery in the same session starts the second
			// attempt's time again.
			clock.advance(10 * time.Minute)
			if _, err := s.d.Recover(ctx); err == nil || !strings.Contains(err.Error(), "the step's begin answered request key") || len(s.attemptIDs(t)) != 2 {
				t.Fatalf("moment 3: %v, attempts %v", err, s.attemptIDs(t))
			}
			s.settlesAt(t, clock, second.ID, unsent)
			t.Logf("moment 3: a recovery 10m0s later starts the time again; with no other recovery the reconciler closes the second attempt %s after it (proof %s + %s): %q",
				unsent, store.ProofLifetime, store.NoneFinalAfter, s.attempt(t, second.ID).CloseReason)

			results, err = s.d.Recover(ctx)
			if err != nil || len(results) != 1 || !results[0].Settled || results[0].AttemptID != first || s.recordCount(t) != 0 || len(s.attemptIDs(t)) != 2 {
				t.Fatalf("the recovery after it: %+v %v, %d records, attempts %v", results, err, s.recordCount(t), s.attemptIDs(t))
			}
			t.Logf("the next recovery, at %s: settled %s for the first attempt; records 0, attempts 2", since(), results[0].Outcome)
		})
	}
}

// A begin whose reply was lost, or that was never sent, is recovered in the
// member's next session (row A12): the replay is a new begin there.
func TestUnansweredBeginInANewSession(t *testing.T) {
	ctx := context.Background()
	for _, c := range creatingCases() {
		for _, lost := range []bool{true, false} {
			for _, age := range []time.Duration{time.Minute, 5 * 24 * time.Hour, 60 * 24 * time.Hour} {
				t.Run(fmt.Sprintf("%s/reply lost %v/age %s", c.name, lost, age), func(t *testing.T) {
					s := setupSteps(t, c.role)
					clock := freeze(s)
					expires := clock.now().Add(6 * 24 * time.Hour)
					p := &pendingStep{BeginKey: "step-000000000000000000000000000000a1",
						Request: s.request(t, c.path, c.body(s, t, "task-1", expires)), Phase: PhaseBegin}
					if err := s.d.save(p); err != nil {
						t.Fatal(err)
					}
					closed := 0
					if lost {
						if _, _, err := s.d.Crew.BeginStep(ctx, p.BeginKey, s.e.token, p.Request.Path, p.Request.Body); err != nil {
							t.Fatal(err)
						}
					}
					old, now := s.newSession(t)
					if lost {
						s.settlesAt(t, clock, s.attemptIDs(t)[0], store.NoneFinalAfter)
						closed = 1
					}
					if age > time.Hour {
						// Past a token's life the launcher proves itself
						// again; it is the same session.
						clock.advance(age)
						e := s.engine(t)
						if err := e.Start(ctx); err != nil {
							t.Fatal(err)
						}
						if e.SessionID() != now {
							t.Fatalf("the session changed: %s, then %s", now, e.SessionID())
						}
						s.e, s.d.Session = e, e
					}
					results, err := s.d.Recover(ctx)
					if c.name == "offer" && clock.now().After(expires) {
						// aicrewd refuses the replay (invalid_request) and
						// says what became of the first begin.
						want := stepNotBegun
						if lost {
							want = "not_committed"
						}
						if err != nil || len(results) != 1 || !results[0].Settled || results[0].Outcome != want || s.recordCount(t) != 0 || len(s.attemptIDs(t)) != closed {
							t.Fatalf("an offer past its own expiry: %+v %v, attempts %v", results, err, s.attemptIDs(t))
						}
						return
					}
					if err != nil || len(results) != 1 || !results[0].Settled || results[0].Outcome != "committed" || s.recordCount(t) != 0 ||
						len(s.attemptIDs(t)) != closed+1 {
						t.Fatalf("recover: %+v %v, %d records, attempts %v", results, err, s.recordCount(t), s.attemptIDs(t))
					}
					scopes := s.strings(t, `SELECT CASE scope WHEN ? THEN 'the old session' WHEN ? THEN 'the new session' ELSE scope END
						FROM receipts WHERE key = ? AND caller_id = ? ORDER BY created_at`, old, now, p.BeginKey, s.agentID)
					want := "the new session"
					if lost {
						want = "the old session, the new session"
					}
					if got := strings.Join(scopes, ", "); got != want {
						t.Fatalf("the receipts under the begin's key are scoped to %q, want %q", got, want)
					}
					t.Logf("accepted and %s, records 0; receipts of this agent under the one begin key, by scope: %s", results[0].Outcome, strings.Join(scopes, ", "))
				})
			}
		}
	}
}

// The control of TestUnansweredBeginInANewSession: the same begin recovered in
// the session that sent it finds its receipt, and begins nothing. aicrewd
// answers attempt_state for a step that settled as not committed, and says
// so when the recovery asks.
func TestUnansweredBeginInItsOwnSession(t *testing.T) {
	ctx := context.Background()
	for _, c := range creatingCases() {
		t.Run(c.name, func(t *testing.T) {
			s := setupSteps(t, c.role)
			clock := freeze(s)
			p := &pendingStep{BeginKey: "step-000000000000000000000000000000a1",
				Request: s.request(t, c.path, c.body(s, t, "task-1", clock.now().Add(time.Hour))), Phase: PhaseBegin}
			if err := s.d.save(p); err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.d.Crew.BeginStep(ctx, p.BeginKey, s.e.token, p.Request.Path, p.Request.Body); err != nil {
				t.Fatal(err)
			}
			s.restart(t) // resumes: a new generation of the same session
			s.settlesAt(t, clock, s.attemptIDs(t)[0], store.NoneFinalAfter)
			results, err := s.d.Recover(ctx)
			if err != nil || len(results) != 1 || !results[0].Settled || results[0].Outcome != "not_committed" || s.recordCount(t) != 0 || len(s.attemptIDs(t)) != 1 {
				t.Fatalf("recover: %+v %v, %d records, attempts %v", results, err, s.recordCount(t), s.attemptIDs(t))
			}
		})
	}
}
