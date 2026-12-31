package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/store"
)

const (
	lostKey  = "step-000000000000000000000000000000b1"
	otherKey = "step-000000000000000000000000000000b2"
)

// endingCrew is the crew client with chosen refusals of a begin and a
// settle, and a chosen answer about a step's end; nil leaves aicrewd's own.
// It counts the questions and the settles.
type endingCrew struct {
	StepAPI
	begin, settle *Refusal
	end           func() (StepEnd, error)
	asked         int
	settles       int
}

func (c *endingCrew) BeginStep(ctx context.Context, key, token, path string, body []byte) (Step, string, error) {
	if c.begin != nil {
		return Step{}, "", c.begin
	}
	return c.StepAPI.BeginStep(ctx, key, token, path, body)
}

func (c *endingCrew) SettleStep(ctx context.Context, token, attemptID, requestKey string, r StepReport) (Settlement, error) {
	c.settles++
	if c.settle != nil {
		return Settlement{}, c.settle
	}
	return c.StepAPI.SettleStep(ctx, token, attemptID, requestKey, r)
}

func (c *endingCrew) EndStep(ctx context.Context, token, key string) (StepEnd, error) {
	c.asked++
	if c.end != nil {
		return c.end()
	}
	return c.StepAPI.EndStep(ctx, token, key)
}

func (s *stepEnv) ending() *endingCrew {
	c := &endingCrew{StepAPI: s.d.Crew}
	s.d.Crew = c
	return c
}

var refusedForGood = &Refusal{Status: 409, Code: "attempt_state", Message: "The attempt's state does not allow this step now."}

// recorded saves the record of a claim of task-1 whose begin got no answer.
func (s *stepEnv) recorded(t *testing.T, key string) *pendingStep {
	t.Helper()
	p := &pendingStep{BeginKey: key, Request: s.request(t, attemptsPath+"/claim", s.claimBody()), Phase: PhaseBegin}
	if err := s.d.save(p); err != nil {
		t.Fatal(err)
	}
	return p
}

// lost begins p's step, whose answer never reaches the record.
func (s *stepEnv) lost(t *testing.T, p *pendingStep) (Step, string) {
	t.Helper()
	st, id, err := s.d.Crew.BeginStep(context.Background(), p.BeginKey, s.e.token, p.Request.Path, p.Request.Body)
	if err != nil {
		t.Fatal(err)
	}
	return st, id
}

// sent makes aimem commit the claim that the lost answer allowed.
func (s *stepEnv) sent(t *testing.T, st Step) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"expected_revision": st.ExpectedRevision, "holder": st.Holder, "coordination_proof": st.CoordinationProof})
	if code, out, err := s.d.Aimem.Reservation(context.Background(), s.e.aimemFile, body, "claim", "--task", "task-1", "--key", st.RequestKey); err != nil || code != 0 {
		t.Fatalf("the claim: %d %s %v", code, out, err)
	}
}

func (s *stepEnv) reconciled(t *testing.T, id string) {
	t.Helper()
	if _, set, err := s.store.ReconcileStep(context.Background(), fileReader{root: s.root}, id); err != nil || !set.Settled {
		t.Fatalf("reconcile: %+v %v", set, err)
	}
}

var recoveredLine = regexp.MustCompile(`(?m)msg="a recorded step (?:ended|is kept)" (route=\S+ task=\S+) (?:outcome|code|error|state)=\S`)

// watched runs one recovery, which returns its answer, and checks what it
// shows: one log line for each record it met, and no begin key in the log
// or in the answer. Every recovery of the tests goes through it.
func (s *stepEnv) watched(t *testing.T, recovery func() StepAnswer) StepAnswer {
	t.Helper()
	files, err := os.ReadDir(stepsDir(s.d.Home))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	want, got := map[string]int{}, map[string]int{}
	records, _ := s.d.Pending() // none is met when one cannot be read
	for _, p := range records {
		task := p.Request.TaskID
		if task == "" {
			task = `""`
		}
		want["route="+p.Request.Path+" task="+task]++
	}
	before := len(s.logs.String())
	ans := recovery()
	log := s.logs.String()
	for _, m := range recoveredLine.FindAllStringSubmatch(log[before:], -1) {
		got[m[1]]++
	}
	if !maps.Equal(got, want) {
		t.Fatalf("the recovery's log lines by step: %v, want one for each record: %v\n%s", got, want, log[before:])
	}
	raw, _ := json.Marshal(ans)
	for _, f := range files {
		if key := strings.TrimSuffix(f.Name(), ".json"); beginKeyShape.MatchString(key) && (strings.Contains(string(raw), key) || strings.Contains(log, key)) {
			t.Fatalf("a begin's key is shown: %s\n%s", raw, log)
		}
	}
	return ans
}

// recovers is the driver's recovery, watched.
func (s *stepEnv) recovers(t *testing.T) (results []StepResult, err error) {
	t.Helper()
	s.watched(t, func() StepAnswer {
		results, err = s.d.Recover(context.Background())
		return recovered(results, err)
	})
	return results, err
}

// recovery is what `step recover` answers. The status is the command's exit
// code: done 0, failed 1, refused 3, pending 4.
func (s *stepEnv) recovery(t *testing.T, status string, records int, says ...string) StepAnswer {
	t.Helper()
	ans := recovered(s.recovers(t))
	raw, _ := json.Marshal(ans)
	if ans.Status != status || ans.OK != (status == StepDone || status == StepPending) || s.recordCount(t) != records {
		t.Fatalf("the recovery: %s, %d records; want %s and %d", raw, s.recordCount(t), status, records)
	}
	text := ans.NextAction
	if ans.Error != nil {
		text += " " + ans.Error.Code + ": " + ans.Error.Message + " " + ans.Error.NextAction
	}
	for _, w := range says {
		if !strings.Contains(text, w) {
			t.Fatalf("the recovery does not say %q: %s", w, text)
		}
	}
	return ans
}

func (s *stepEnv) logged(t *testing.T, words ...string) {
	t.Helper()
	for _, w := range append(words, "route=/v1/crew/attempts/claim", "task=task-1") {
		if !strings.Contains(s.logs.String(), w) {
			t.Fatalf("the log does not say %q:\n%s", w, s.logs)
		}
	}
}

// A recorded step whose begin is refused for good ends as aicrewd says
// that it ended, whatever became of the first begin's answer.
func TestRecoverEndsARecord(t *testing.T) {
	ctx := context.Background()
	t.Run("never begun: a record from before aicrewd refused a repeated field", func(t *testing.T) {
		s := setupSteps(t, store.RoleIndependent)
		body, _ := json.Marshal(s.claimBody())
		file := `{"version": 1, "begin_key": "` + lostKey + `", "request": {"path": "/v1/crew/attempts/claim", "body": {"expected_revision":null,` +
			string(body[1:]) + `, "task_id": "task-1"}, "phase": "begin", "updated_at": "2026-12-01T10:00:00Z"}`
		if err := os.MkdirAll(stepsDir(s.d.Home), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stepsDir(s.d.Home), lostKey+".json"), []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
		crew := s.ending()
		s.recovery(t, StepRefused, 0, "/v1/crew/attempts/claim of task task-1 never began", "invalid_request", "names a field twice", "Begin it again only if")
		s.logged(t, "outcome=not_begun")
		if crew.asked != 1 {
			t.Fatalf("asked %d times", crew.asked)
		}
		s.recovery(t, StepDone, 0)
		// The key is closed, and the member's next step goes through.
		p := s.recorded(t, lostKey)
		s.recovery(t, StepRefused, 0, "never began", "key_closed")
		if _, _, err := s.d.Crew.BeginStep(ctx, lostKey, s.e.token, p.Request.Path, p.Request.Body); err == nil || !strings.Contains(err.Error(), "key_closed") {
			t.Fatalf("a begin that arrives after the recovery: %v", err)
		}
		s.claimed(t)
	})
	t.Run("pending, then not committed", func(t *testing.T) {
		s := setupSteps(t, store.RoleIndependent)
		st, id := s.lost(t, s.recorded(t, lostKey))
		s.newSession(t) // the replay is refused: the task has an open attempt
		crew := s.ending()
		s.recovery(t, StepPending, 1, "still pending")
		p, err := s.d.Pending()
		if err != nil || p[0].AttemptID != id || p[0].Step == nil || p[0].Step.RequestKey != st.RequestKey || p[0].Phase != PhaseSent {
			t.Fatalf("the record: %+v %v", p[0], err)
		}
		s.recovery(t, StepPending, 1)
		if crew.asked != 1 {
			t.Fatalf("asked %d times", crew.asked)
		}
		s.endProofs(t)
		s.recovery(t, StepRefused, 0, "did not commit")
		s.logged(t, "outcome=not_committed")
	})
	t.Run("pending, and aimem committed it", func(t *testing.T) {
		s := setupSteps(t, store.RoleIndependent)
		st, id := s.lost(t, s.recorded(t, lostKey))
		s.sent(t, st)
		s.newSession(t)
		s.recovery(t, StepDone, 0)
		if a := s.attempt(t, id); a.State != store.AttemptRunning {
			t.Fatalf("the attempt: %+v", a)
		}
		s.logged(t, "outcome=committed")
	})
	t.Run("settled, committed", func(t *testing.T) {
		s := setupSteps(t, store.RoleIndependent)
		st, id := s.lost(t, s.recorded(t, lostKey))
		s.sent(t, st)
		s.reconciled(t, id)
		crew := s.ending()
		ans := s.recovery(t, StepDone, 0)
		if r := *new([]StepResult); json.Unmarshal(ans.Result, &r) != nil || len(r) != 1 || r[0].AttemptID != id || r[0].RequestKey != st.RequestKey || r[0].Outcome != "committed" {
			t.Fatalf("the result: %s", ans.Result)
		}
		if crew.asked != 1 {
			t.Fatalf("asked %d times", crew.asked)
		}
	})
	t.Run("settled, not committed", func(t *testing.T) {
		s := setupSteps(t, store.RoleIndependent)
		_, id := s.lost(t, s.recorded(t, lostKey))
		s.endProofs(t)
		s.reconciled(t, id)
		s.recovery(t, StepRefused, 0, "did not commit")
	})
}

// A settled answer does what a settle's own answer does: a committed offer
// says that its worker is paused, and a committed submit leaves its link.
func TestRecoverFollowsASettledAnswer(t *testing.T) {
	t.Run("a paused worker", func(t *testing.T) {
		s := setupSteps(t, store.RoleCoordinator)
		client := s.d.Crew.(*Crew).client
		client.Transport = canned{next: client.Transport,
			body: `{"state":"settled","attempt_id":"a-1","request_key":"k-1","operation":"claim","outcome":"committed","worker_paused":"member"}`}
		s.ending().begin = refusedForGood
		s.recorded(t, lostKey)
		s.recovery(t, StepDone, 0, pausedText("member", "a-1"))
	})
	t.Run("a submit's link", func(t *testing.T) {
		s := setupSteps(t, store.RoleIndependent)
		id := s.claimed(t)
		p := &pendingStep{BeginKey: lostKey, Phase: PhaseBegin, Request: s.request(t, attemptsPath+"/"+id+"/work",
			map[string]string{"intent": "submit", "detail": "https://forge.example/pull/7"})}
		if err := s.d.save(p); err != nil {
			t.Fatal(err)
		}
		crew := s.ending()
		crew.begin = refusedForGood
		crew.end = func() (StepEnd, error) {
			return StepEnd{State: stepHasSettled, AttemptID: id, RequestKey: "k-1", Operation: "update", Outcome: "committed"}, nil
		}
		s.recovery(t, StepDone, 0)
		if ref := s.d.submittedRef(id); ref != "https://forge.example/pull/7" {
			t.Fatalf("the submitted link: %q", ref)
		}
	})
}

// canned answers every request about a step's end with body, and passes the
// others on.
type canned struct {
	next http.RoundTripper
	body string
	path string // when set, the question goes to this path instead
}

func (c canned) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path != "/v1/crew/steps/end" {
		return c.next.RoundTrip(r)
	}
	if c.path != "" {
		r = r.Clone(r.Context())
		r.URL.Path = c.path
		return c.next.RoundTrip(r)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(c.body)), Request: r}, nil
}

// An answer that does not say how the step ended keeps the record and says
// why, and the next recovery asks again.
func TestRecoverKeepsARecord(t *testing.T) {
	refusal := func(status int, code string) func() (StepEnd, error) {
		return func() (StepEnd, error) { return StepEnd{}, &Refusal{Status: status, Code: code, Message: "No."} }
	}
	answer := func(e StepEnd) func() (StepEnd, error) { return func() (StepEnd, error) { return e, nil } }
	const again = "`aicrew-agent step recover` asks again"
	for name, c := range map[string]struct {
		step bool // the record has a step, and its settle is refused
		end  func() (StepEnd, error)
		http *canned
		says string
	}{
		"not begun, and the record has a step": {step: true, end: answer(StepEnd{State: stepNotBegun}), says: "Tell the operator"},
		"another attempt":                      {step: true, end: answer(StepEnd{State: stepStillPending, AttemptID: "a-2", RequestKey: "k-1", Operation: "claim"}), says: "Tell the operator"},
		"another request": {step: true, end: answer(StepEnd{State: stepHasSettled, AttemptID: "a-1", RequestKey: "k-2", Operation: "claim",
			Outcome: "committed"}), says: "Tell the operator"},
		"no such route":             {http: &canned{path: "/v1/crew/steps/unknown"}, says: "Upgrade aicrewd"},
		"no such route, a step":     {step: true, http: &canned{path: "/v1/crew/steps/unknown"}, says: "Upgrade aicrewd"},
		"no recorded outcome":       {end: refusal(404, "step_unknown"), says: "Tell the operator"},
		"the store does not answer": {end: refusal(503, "identity_unavailable"), says: again},
		"a dead token":              {end: refusal(401, "invalid_token"), says: again},
		"no answer":                 {end: func() (StepEnd, error) { return StepEnd{}, &TransportError{Err: errors.New("no answer")} }, says: again},
		"an empty answer":           {http: &canned{body: ``}, says: again},
		"no state":                  {http: &canned{body: `{}`}, says: again},
		"an unknown state":          {http: &canned{body: `{"state":"lost"}`}, says: again},
		"not begun, with a step":    {http: &canned{body: `{"state":"not_begun","attempt_id":"a-1"}`}, says: again},
		"pending, no attempt":       {http: &canned{body: `{"state":"pending","request_key":"k-1","operation":"claim"}`}, says: again},
		"pending, no request":       {http: &canned{body: `{"state":"pending","attempt_id":"a-1","operation":"claim"}`}, says: again},
		"pending, no operation":     {http: &canned{body: `{"state":"pending","attempt_id":"a-1","request_key":"k-1"}`}, says: again},
		"pending, with an outcome": {http: &canned{body: `{"state":"pending","attempt_id":"a-1","request_key":"k-1","operation":"claim","outcome":"committed"}`},
			says: again},
		"pending, an attempt that is a path": {http: &canned{body: `{"state":"pending","attempt_id":"a/../b","request_key":"k-1","operation":"claim"}`},
			says: again},
		"settled, no outcome": {http: &canned{body: `{"state":"settled","attempt_id":"a-1","request_key":"k-1","operation":"claim"}`}, says: again},
		"settled, an unknown outcome": {http: &canned{body: `{"state":"settled","attempt_id":"a-1","request_key":"k-1","operation":"claim","outcome":"maybe"}`},
			says: again},
	} {
		t.Run(name, func(t *testing.T) {
			s := setupSteps(t, store.RoleIndependent)
			if c.http != nil {
				client := s.d.Crew.(*Crew).client
				c.http.next = client.Transport
				client.Transport = *c.http
			}
			crew := s.ending()
			crew.begin, crew.end = refusedForGood, c.end
			p := s.recorded(t, lostKey)
			if c.step {
				crew.settle = &Refusal{Status: 404, Code: "not_found", Message: "No such attempt."}
				p.AttemptID, p.Step, p.Phase = "a-1", &Step{Operation: "claim", RequestKey: "k-1"}, PhaseBegun
				if err := s.d.save(p); err != nil {
					t.Fatal(err)
				}
			}
			code := crew.begin.Code
			if c.step {
				code = crew.settle.Code
			}
			for n := 1; n <= 2; n++ {
				ans := s.recovery(t, StepFailed, 1, "/v1/crew/attempts/claim of task task-1 is kept", c.says)
				if ans.Error.Code != code || crew.asked != n {
					t.Fatalf("recovery %d: %+v, asked %d times", n, ans.Error, crew.asked)
				}
			}
			s.logged(t, "code="+code)
		})
	}
	t.Run("a begin that may be repeated is not asked about", func(t *testing.T) {
		s := setupSteps(t, store.RoleIndependent)
		crew := s.ending()
		crew.begin = &Refusal{Status: 503, Code: "hub_unavailable", Retryable: true}
		s.recorded(t, lostKey)
		s.recovery(t, StepFailed, 1)
		crew.begin = &Refusal{Status: 401, Code: "invalid_token"}
		s.recovery(t, StepFailed, 1)
		if crew.asked != 0 {
			t.Fatalf("asked %d times", crew.asked)
		}
	})
	for state, end := range map[string]StepEnd{"not begun": {State: stepNotBegun},
		"settled": {State: stepHasSettled, AttemptID: "a-1", RequestKey: "k-1", Operation: "claim", Outcome: "committed"}} {
		t.Run(state+", and the record cannot be removed", func(t *testing.T) {
			s := setupSteps(t, store.RoleIndependent)
			crew := s.ending()
			crew.begin = refusedForGood
			path := s.d.recordPath(s.recorded(t, lostKey).BeginKey)
			crew.end = func() (StepEnd, error) {
				return end, barred(path)
			}
			ans := recovered(s.recovers(t))
			if ans.OK || ans.Status != StepFailed || !strings.Contains(ans.Error.Message, "record") || strings.Contains(ans.NextAction, "never began") ||
				strings.Contains(s.logs.String(), "a recorded step ended") {
				t.Fatalf("the recovery: %+v\n%s", ans, s.logs)
			}
		})
	}
}

// A settle that aicrewd refuses for good, as after the member left the
// attempt's team, does not hold the record for ever: aicrewd settles the
// step by itself once its proof is over, and the next recovery ends the
// record.
func TestRecoverAfterARefusedSettle(t *testing.T) {
	s := setupSteps(t, store.RoleIndependent)
	clock := freeze(s)
	s.d.crash = func(p string) bool { return p == "begun" }
	if _, err := s.run(t, attemptsPath+"/claim", s.claimBody()); !errors.Is(err, errCrashed) {
		t.Fatalf("the crash: %v", err)
	}
	s.d.crash = nil
	crew := s.ending()
	crew.begin = &Refusal{Status: 404, Code: "not_found", Message: "No such attempt."}
	crew.settle = crew.begin
	s.recovery(t, StepPending, 1, "aicrewd settles it by itself")
	if crew.settles != 1 {
		t.Fatalf("settled %d times after the refusal", crew.settles)
	}
	s.settlesAt(t, clock, s.attemptIDs(t)[0], store.ProofLifetime+store.NoneFinalAfter)
	s.recovery(t, StepRefused, 0, "did not commit")
	if crew.asked != 2 {
		t.Fatalf("asked %d times in two recoveries", crew.asked)
	}
}

// The lost begin's settle is refused too: the step is pending all the same,
// and aicrewd is not asked a second time.
func TestRecoverOfALostBeginWithARefusedSettle(t *testing.T) {
	s := setupSteps(t, store.RoleIndependent)
	_, id := s.lost(t, s.recorded(t, lostKey))
	crew := s.ending()
	crew.begin, crew.settle = refusedForGood, refusedForGood
	s.recovery(t, StepPending, 1, "aicrewd settles it by itself")
	if p, err := s.d.Pending(); err != nil || p[0].AttemptID != id || crew.asked != 1 {
		t.Fatalf("the record: %+v %v, asked %d times", p[0], err, crew.asked)
	}
}

// One key that began a step in each of two sessions, which only a store from
// before begin keys held in every session can have, and a settle of the first
// that is refused: the answer is about the second step, and the record of the
// first is kept.
func TestRecoverMeetsTheOtherSessionsStep(t *testing.T) {
	s := setupSteps(t, store.RoleIndependent)
	clock := freeze(s)
	p := s.recorded(t, lostKey)
	st, first := s.lost(t, p)
	p.AttemptID, p.Step, p.Phase, p.Report = first, &st, PhaseSent, &StepReport{Outcome: "unknown"}
	st.CoordinationProof = ""
	if err := s.d.save(p); err != nil {
		t.Fatal(err)
	}
	s.newSession(t)
	s.settlesAt(t, clock, first, store.NoneFinalAfter)
	_, second := s.lost(t, &pendingStep{BeginKey: otherKey, Request: p.Request})
	if second == first {
		t.Fatal("the new session began no second attempt")
	}
	s.strings(t, `UPDATE receipts SET key = ? WHERE key = ? RETURNING key`, lostKey, otherKey)
	s.ending().settle = refusedForGood
	s.recovery(t, StepFailed, 1, "is kept", "Tell the operator")
	if got, err := s.d.Pending(); err != nil || got[0].AttemptID != first {
		t.Fatalf("the record: %+v %v", got[0], err)
	}
}

// A kept record does not hold up the next one, and the recovery is answered
// by the worst.
func TestRecoverGoesOnAfterAKeptRecord(t *testing.T) {
	s := setupSteps(t, store.RoleIndependent)
	s.recorded(t, lostKey)
	s.recorded(t, otherKey)
	crew := s.ending()
	crew.begin = refusedForGood
	crew.end = func() (StepEnd, error) {
		if crew.asked == 1 {
			return StepEnd{}, &TransportError{Err: errors.New("no answer")}
		}
		return StepEnd{State: stepNotBegun}, nil
	}
	s.recovery(t, StepFailed, 1, "is kept", "never began")
	s.recovery(t, StepRefused, 0, "never began")
}

// The recovery's answers wait for nothing: a begin whose answer is lost and
// that arrives after the recovery asked begins nothing.
func TestALateBeginAfterTheRecovery(t *testing.T) {
	ctx := context.Background()
	s := setupSteps(t, store.RoleIndependent)
	p := s.recorded(t, lostKey)
	real := s.d.Crew
	s.ending().begin = refusedForGood
	s.recovery(t, StepRefused, 0, "never began")
	_, _, err := real.BeginStep(ctx, p.BeginKey, s.e.token, p.Request.Path, p.Request.Body)
	var ref *Refusal
	if !errors.As(err, &ref) || ref.Code != "key_closed" || ref.Retryable || len(s.attemptIDs(t)) != 0 {
		t.Fatalf("the late begin: %v, attempts %v", err, s.attemptIDs(t))
	}
}

// The step that aicrewd named is recorded before its settle, so a settle
// without a final answer leaves the next recovery only the settle to do.
func TestRecoverRecordsTheNamedStepBeforeItsSettle(t *testing.T) {
	s := setupSteps(t, store.RoleIndependent)
	st, id := s.lost(t, s.recorded(t, lostKey))
	crew := s.ending()
	crew.begin = refusedForGood
	crew.settle = &Refusal{Status: 503, Code: "outcome_unknown", Message: "The read scope did not answer.", Retryable: true}
	s.recovery(t, StepFailed, 1, "outcome_unknown")
	if p, err := s.d.Pending(); err != nil || p[0].AttemptID != id || p[0].Step == nil || p[0].Step.RequestKey != st.RequestKey {
		t.Fatalf("the record: %+v %v", p[0], err)
	}
	crew.settle = nil
	s.recovery(t, StepPending, 1)
	if crew.asked != 1 {
		t.Fatalf("asked %d times", crew.asked)
	}
}

// heldCrew holds the first begin back until release is closed.
type heldCrew struct {
	*endingCrew
	held, release chan struct{}
}

func (c heldCrew) BeginStep(ctx context.Context, key, token, path string, body []byte) (Step, string, error) {
	close(c.held)
	<-c.release
	return c.StepAPI.BeginStep(ctx, key, token, path, body)
}

// The launcher's own submit takes no step lock (automation.go), so a
// recovery can meet the record of a begin that is still on its way. If
// aicrewd refuses the recovery's replay, the recovery ends the record, and
// the begin that arrives afterwards begins nothing and leaves no record.
func TestRecoverMeetsABeginOnItsWay(t *testing.T) {
	s := setupSteps(t, store.RoleIndependent)
	crew := s.ending()
	own := *s.d
	held := heldCrew{endingCrew: &endingCrew{StepAPI: crew.StepAPI}, held: make(chan struct{}), release: make(chan struct{})}
	own.Crew = held
	req := s.request(t, attemptsPath+"/claim", s.claimBody())
	done := make(chan error, 1)
	go func() {
		_, err := own.Run(context.Background(), req)
		done <- err
	}()
	<-held.held
	crew.begin = refusedForGood
	s.recovery(t, StepRefused, 0, "never began")
	close(held.release)
	err := <-done
	var ref *Refusal
	if !errors.As(err, &ref) || ref.Code != "key_closed" || s.recordCount(t) != 0 || len(s.attemptIDs(t)) != 0 {
		t.Fatalf("the begin that was on its way: %v, %d records, attempts %v", err, s.recordCount(t), s.attemptIDs(t))
	}
}

// barred puts a directory that is not empty in the place of a record's file:
// the file can then not be removed, replaced or read, on every system.
func barred(path string) error {
	return errors.Join(os.Remove(path), os.MkdirAll(filepath.Join(path, "held"), 0o700))
}

// A record's file is named by its begin key. An operation on it that fails is
// told by what failed and the system's reason, without the key (the shared
// check, watched), wherever its error comes out.
func TestAFailedRecordFileShowsNoKey(t *testing.T) {
	t.Run("a recovery that cannot replace the record", func(t *testing.T) {
		s := setupSteps(t, store.RoleIndependent)
		crew := s.ending()
		crew.begin = refusedForGood
		path := s.d.recordPath(s.recorded(t, lostKey).BeginKey)
		crew.end = func() (StepEnd, error) {
			return StepEnd{State: stepStillPending, AttemptID: "a-1", RequestKey: "k-1", Operation: "claim"}, barred(path)
		}
		ans := recovered(s.recovers(t))
		if ans.Status != StepFailed || !strings.Contains(ans.Error.Message, "record the step: replace the record: ") {
			t.Fatalf("the recovery: %+v", ans.Error)
		}
		s.logged(t, "replace the record: ")
	})
	for name, begin := range map[string]*Refusal{"its begin answered": nil, "its begin refused": refusedForGood} {
		t.Run("a first run, "+name, func(t *testing.T) {
			s := setupSteps(t, store.RoleIndependent)
			crew := &barringCrew{StepAPI: s.d.Crew, begin: begin, path: s.d.recordPath}
			s.d.Crew = crew
			_, err := s.run(t, attemptsPath+"/claim", s.claimBody())
			if err == nil || crew.key == "" {
				t.Fatalf("the first run: %v, key %q", err, crew.key)
			}
			raw, _ := json.Marshal(answerErr(err))
			want := "record the step: replace the record: "
			if begin != nil {
				want = "remove the record: "
			}
			if text := string(raw) + err.Error() + s.logs.String(); strings.Contains(text, crew.key) || !strings.Contains(err.Error(), want) {
				t.Fatalf("the first run: %s", text)
			}
		})
	}
	for name, c := range map[string]struct {
		spoil func(path string) error
		says  string
	}{
		"a record that cannot be read": {barred, "read a step record in the home's state/steps: "},
		"a file that is no step record": {func(path string) error { return os.WriteFile(path, []byte("{"), 0o600) },
			"a file in the home's state/steps is not a step record"},
		"a record under another key": {func(path string) error {
			return os.Rename(path, filepath.Join(filepath.Dir(path), otherKey+".json"))
		}, "a file in the home's state/steps is not a step record"},
	} {
		t.Run(name, func(t *testing.T) {
			s := setupStepsWith(t, crewOptions{role: store.RoleIndependent, steps: true, shortHome: true})
			if err := c.spoil(s.d.recordPath(s.recorded(t, lostKey).BeginKey)); err != nil {
				t.Fatal(err)
			}
			ans := recovered(s.recovers(t))
			if ans.Status != StepFailed || !strings.Contains(ans.Error.Message, c.says) {
				t.Fatalf("the recovery: %+v", ans.Error)
			}
			s.starts(t, "a recorded step is not finished")
			// The checks above look for the key in the file's name; under
			// another name, the key inside the file is not shown either.
			if raw, _ := json.Marshal(ans); strings.Contains(string(raw)+s.logs.String(), lostKey) {
				t.Fatalf("the key inside the file is shown: %s\n%s", raw, s.logs)
			}
			if !strings.Contains(s.logs.String(), c.says) {
				t.Fatalf("the launcher's start does not say %q:\n%s", c.says, s.logs)
			}
		})
	}
}

// The error of a file operation loses its paths and keeps its cause.
func TestRecordErrKeepsTheCause(t *testing.T) {
	path := filepath.Join("home", lostKey+".json")
	for name, err := range map[string]error{
		"one path":            &fs.PathError{Op: "remove", Path: path, Err: fs.ErrPermission},
		"two paths":           &os.LinkError{Op: "rename", Old: "home", New: path, Err: fs.ErrPermission},
		"a write and a close": errors.Join(&fs.PathError{Op: "write", Path: path, Err: fs.ErrPermission}, &fs.PathError{Op: "close", Path: path, Err: fs.ErrClosed}),
	} {
		got := recordErr("replace the record", err)
		if !errors.Is(got, fs.ErrPermission) || got.Error() != "replace the record: "+fs.ErrPermission.Error() {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// barringCrew bars a step's record while its begin is on its way, and
// refuses the begin when it has a refusal.
type barringCrew struct {
	StepAPI
	begin *Refusal
	path  func(key string) string
	key   string
}

func (c *barringCrew) BeginStep(ctx context.Context, key, token, path string, body []byte) (Step, string, error) {
	c.key = key
	if err := barred(c.path(key)); err != nil {
		return Step{}, "", err
	}
	if c.begin != nil {
		return Step{}, "", c.begin
	}
	return c.StepAPI.BeginStep(ctx, key, token, path, body)
}

// starts serves the step channel and recovers, as a launcher's own start
// does, and waits until the log says so.
func (s *stepEnv) starts(t *testing.T, says string) {
	t.Helper()
	srv := s.serve(t)
	s.watchedStart(t, says, func() *StepServer {
		srv.RecoverPending()
		return srv
	})
}

// watchedStart watches the recovery that start begins, until the log says
// so. That recovery answers nobody: the log is its only trace.
func (s *stepEnv) watchedStart(t *testing.T, says string, start func() *StepServer) {
	t.Helper()
	s.watched(t, func() StepAnswer {
		before := len(s.logs.String())
		srv := start()
		waitFor(t, "the launcher's own recovery", func() bool { return strings.Contains(s.logs.String()[before:], says) })
		srv.mu.Lock() // the recovery holds it to its end
		defer srv.mu.Unlock()
		return StepAnswer{}
	})
}

// A record that stays because its step is pending has its line too, at a
// recovery on request and at the launcher's start: row A7, whose settle
// aicrewd refuses, and row A9, whose settle has no final answer yet.
func TestAPendingRecordIsLogged(t *testing.T) {
	line := func(t *testing.T, s *stepEnv, path string) {
		t.Helper()
		want := `level=INFO msg="a recorded step is kept" route=` + path + ` task=task-1 state=pending`
		if n := strings.Count(s.logs.String(), want); n != 2 {
			t.Fatalf("%d lines %q, want one for each of two recoveries:\n%s", n, want, s.logs)
		}
	}
	t.Run("A7", func(t *testing.T) {
		s := setupStepsWith(t, crewOptions{role: store.RoleIndependent, steps: true, shortHome: true})
		s.lost(t, s.recorded(t, lostKey))
		crew := s.ending()
		crew.begin, crew.settle = refusedForGood, refusedForGood
		s.recovery(t, StepPending, 1)
		s.starts(t, "a recorded step is kept")
		line(t, s, attemptsPath+"/claim")
	})
	t.Run("A9", func(t *testing.T) {
		s := setupStepsWith(t, crewOptions{role: store.RoleIndependent, steps: true, shortHome: true})
		id := s.claimed(t)
		s.setFault(t, "update", "3:task_conflict")
		path := attemptsPath + "/" + id + "/work"
		if r, err := s.run(t, path, map[string]string{"intent": "block", "detail": "waiting"}); err != nil || r.Settled {
			t.Fatalf("a refused update: %+v %v", r, err)
		}
		s.recovery(t, StepPending, 1)
		s.starts(t, "a recorded step is kept")
		line(t, s, path)
	})
}
