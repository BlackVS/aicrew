package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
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
	name, path string
	role       store.Role
	body       func(s *stepEnv, t *testing.T, task string, expires time.Time) any
}

func creatingCases() []creatingCase {
	taskOf := func(id string) map[string]any {
		return map[string]any{"hub_id": "hub-test", "project_id": "project-t", "task_id": id}
	}
	return []creatingCase{
		{"offer", attemptsPath, store.RoleCoordinator, func(s *stepEnv, t *testing.T, task string, expires time.Time) any {
			return s.offerBody(t, map[string]any{"task": taskOf(task), "expires_at": expires.Format(time.RFC3339Nano)})
		}},
		{"claim", attemptsPath + "/claim", store.RoleIndependent, func(s *stepEnv, t *testing.T, task string, _ time.Time) any {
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
// (row A6) ends with its own outcome, at whatever moment the recovery comes.
// Its key begins no second attempt: the task and the worker's place are free
// as soon as the first attempt has closed.
func TestBegunStepInANewSession(t *testing.T) {
	for _, c := range creatingCases() {
		for _, early := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/recovered while it is pending %v", c.name, early), func(t *testing.T) {
				ctx := context.Background()
				s := setupSteps(t, c.role)
				clock := freeze(s)
				expires := clock.now().Add(6 * 24 * time.Hour)
				s.d.crash = func(p string) bool { return p == "begun" }
				if _, err := s.run(t, c.path, c.body(s, t, "task-1", expires)); !errors.Is(err, errCrashed) {
					t.Fatalf("the crash: %v", err)
				}
				s.d.crash = nil
				first := s.attemptIDs(t)[0]
				s.newSession(t)
				if early {
					results, err := s.d.Recover(ctx)
					if err != nil || len(results) != 1 || results[0].Settled || results[0].AttemptID != first || s.recordCount(t) != 1 || len(s.attemptIDs(t)) != 1 {
						t.Fatalf("while it is pending: %+v %v, %d records, attempts %v", results, err, s.recordCount(t), s.attemptIDs(t))
					}
				}
				// The first attempt ends NoneFinalAfter after its session did.
				s.settlesAt(t, clock, first, store.NoneFinalAfter)
				results, err := s.d.Recover(ctx)
				if err != nil || len(results) != 1 || !results[0].Settled || results[0].Outcome != "not_committed" || results[0].AttemptID != first ||
					s.recordCount(t) != 0 || len(s.attemptIDs(t)) != 1 {
					t.Fatalf("after it settled: %+v %v, %d records, attempts %v", results, err, s.recordCount(t), s.attemptIDs(t))
				}
				if r, err := s.run(t, c.path, c.body(s, t, "task-1", expires)); err != nil || r.Outcome != "committed" {
					t.Fatalf("the step begun again: %+v %v", r, err)
				}
			})
		}
	}
}

// A begin whose reply was lost, or that was never sent, is recovered in the
// member's next session (row A12). A begin that never arrived is a new one
// there. A lost one keeps its key: the recovery learns its outcome and begins
// nothing.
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
					_, now := s.newSession(t)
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
					if lost || c.name == "offer" && clock.now().After(expires) {
						// aicrewd refuses the replay, for its key or for the
						// offer's expiry, and says what became of the begin.
						want := stepNotBegun
						if lost {
							want = "not_committed"
						}
						if err != nil || len(results) != 1 || !results[0].Settled || results[0].Outcome != want || s.recordCount(t) != 0 || len(s.attemptIDs(t)) != closed {
							t.Fatalf("a refused replay: %+v %v, attempts %v", results, err, s.attemptIDs(t))
						}
						return
					}
					if err != nil || len(results) != 1 || !results[0].Settled || results[0].Outcome != "committed" || s.recordCount(t) != 0 ||
						len(s.attemptIDs(t)) != 1 {
						t.Fatalf("recover: %+v %v, %d records, attempts %v", results, err, s.recordCount(t), s.attemptIDs(t))
					}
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

// An older launcher records the same file and never asks aicrewd. After a lost
// reply and then a new session its replay is refused for good, at every
// recovery, and begins nothing; it keeps the record, as it keeps every record
// whose replay is refused. The launcher of this release then ends it.
func TestAnOlderLaunchersLostBeginInANewSession(t *testing.T) {
	ctx := context.Background()
	for _, c := range creatingCases() {
		t.Run(c.name, func(t *testing.T) {
			s := setupSteps(t, c.role)
			clock := freeze(s)
			body, err := json.Marshal(c.body(s, t, "task-1", clock.now().Add(6*24*time.Hour)))
			if err != nil {
				t.Fatal(err)
			}
			const key = "step-000000000000000000000000000000a1"
			file := fmt.Sprintf("{\n  \"version\": 1,\n  \"begin_key\": %q,\n  \"request\": {\n    \"path\": %q,\n    \"body\": %s,\n    \"task_id\": \"task-1\"\n  },\n"+
				"  \"phase\": \"begin\",\n  \"updated_at\": \"2026-12-01T10:00:00Z\"\n}\n", key, c.path, body)
			if err := os.MkdirAll(stepsDir(s.d.Home), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(s.d.recordPath(key), []byte(file), 0o600); err != nil {
				t.Fatal(err)
			}
			replay := func() error {
				_, _, err := s.d.Crew.BeginStep(ctx, key, s.e.token, c.path, body)
				return err
			}
			if err := replay(); err != nil { // the begin whose reply is lost
				t.Fatal(err)
			}
			s.newSession(t)
			for _, when := range []string{"while the step is pending", "after it settled"} {
				var ref *Refusal
				if err := replay(); !errors.As(err, &ref) || ref.Code != "attempt_state" || ref.Retryable || len(s.attemptIDs(t)) != 1 {
					t.Fatalf("the replay %s: %v, attempts %v", when, err, s.attemptIDs(t))
				}
				if when == "while the step is pending" {
					s.settlesAt(t, clock, s.attemptIDs(t)[0], store.NoneFinalAfter)
				}
			}
			results, err := s.d.Recover(ctx)
			if err != nil || len(results) != 1 || results[0].Outcome != "not_committed" || s.recordCount(t) != 0 || len(s.attemptIDs(t)) != 1 {
				t.Fatalf("this release's recovery: %+v %v, attempts %v", results, err, s.attemptIDs(t))
			}
		})
	}
}
