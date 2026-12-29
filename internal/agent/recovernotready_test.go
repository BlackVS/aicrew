package agent

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/store"
)

// endProofs moves the proofs of every step into the past, so that aicrewd's
// next settle finds "none" final.
func (s *stepEnv) endProofs(t *testing.T) {
	t.Helper()
	db, err := sql.Open("sqlite", storeDSN(s.storePath))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE coordination_proofs SET expires_at = '2026-01-01T00:00:00.000000000Z'`); err != nil {
		t.Fatal(err)
	}
}

const (
	offerNotReady = "aimem refused the step: the task task-1 is not READY. Triage it to READY with aimem's triage_task, then offer it again."
	claimNotReady = "aimem refused the step: the task task-1 is not READY. Only the coordinator may triage it; aicrewd tells the " +
		"coordinator. Claim it again once it is READY."
)

// aimem's task_not_ready that `step recover` answers carries the direct
// answer's triage, for an offer and for a claim: when the refusal was saved
// before the launcher stopped, and when the recovery's own send meets it
// first; while the step is pending, with the recover instruction, and once
// it settled as not committed.
func TestARecoveredNotReadyKeepsItsTriage(t *testing.T) {
	for _, c := range []struct {
		op   string
		role store.Role
		note string
	}{{"offer", store.RoleCoordinator, offerNotReady}, {"claim", store.RoleIndependent, claimNotReady}} {
		setup := func(t *testing.T) (*stepEnv, StepCall) {
			s := setupStepsWith(t, crewOptions{role: c.role, steps: true, shortHome: true})
			s.serve(t)
			body, _ := json.Marshal(s.claimBody())
			if c.op == "offer" {
				body = s.offerBody(t, nil)
			}
			return s, StepCall{Op: c.op, Body: body}
		}
		pendingAnswer := func(t *testing.T, when string, ans StepAnswer) {
			t.Helper()
			if !ans.OK || ans.Status != StepPending || !strings.HasPrefix(ans.NextAction, c.note+" ") ||
				!strings.Contains(ans.NextAction, "run `aicrew-agent step recover`") {
				t.Fatalf("%s: %+v", when, ans)
			}
		}
		t.Run(c.op+", directly", func(t *testing.T) {
			var answers []byte
			s, call := setup(t)
			s.setFault(t, "claim", "3:task_not_ready")
			pendingAnswer(t, "the direct answer", s.call(t, &answers, call))
		})
		for _, stopped := range []string{"sent", "begun"} {
			t.Run(c.op+", stopped when "+stopped, func(t *testing.T) {
				var answers []byte
				s, call := setup(t)
				s.setFault(t, "claim", "3:task_not_ready")
				s.d.crash = func(p string) bool { return p == stopped }
				if ans := s.call(t, &answers, call); ans.Status != StepFailed || !strings.Contains(ans.Error.Message, errCrashed.Error()) {
					t.Fatalf("the stop: %+v", ans)
				}
				s.d.crash = nil
				if n := len(s.mutations(t)); (stopped == "begun") != (n == 0) {
					t.Fatalf("aimem was sent %d mutations before the stop", n)
				}
				pendingAnswer(t, "the first recovery", s.call(t, &answers, StepCall{Op: "recover"}))
				pendingAnswer(t, "the second recovery", s.call(t, &answers, StepCall{Op: "recover"}))
				s.endProofs(t)
				ans := s.call(t, &answers, StepCall{Op: "recover"})
				if ans.OK || ans.Status != StepRefused || ans.NextAction != c.note {
					t.Fatalf("the settled recovery: %+v", ans)
				}
				if p, err := s.d.Pending(); err != nil || len(p) != 0 {
					t.Fatalf("the settled step's record: %v %v", p, err)
				}
			})
		}
	}
}

// A recovery of several steps says what each of them needs, whatever the
// others came to.
func TestARecoveryOfSeveralSaysEach(t *testing.T) {
	notReady := StepReport{Outcome: "refused", Code: taskNotReady}
	refusedOffer := StepResult{TaskID: "task-1", op: "offer", Report: notReady, Settled: true, Outcome: "not_committed"}
	pendingClaim := StepResult{TaskID: "task-2", op: "claim", Report: notReady}
	refused := StepResult{TaskID: "task-3", Report: StepReport{Outcome: "refused", Code: "stale_revision"}, Settled: true, Outcome: "not_committed"}
	pending := StepResult{TaskID: "task-4", Report: StepReport{Outcome: "unknown"}}
	paused := StepResult{AttemptID: "a-5", TaskID: "task-1", op: "offer", Settled: true, Outcome: "committed", WorkerPaused: pausedByMember}
	const again = "A recovered step did not commit. Begin it again, or reconcile the attempt."
	const later = "A recovered step is still pending: run `aicrew-agent step recover` later."
	claim2 := strings.Replace(claimNotReady, "task-1", "task-2", 1)
	for name, c := range map[string]struct {
		results []StepResult
		err     error
		status  string
		next    []string
	}{
		"nothing recorded":           {nil, nil, StepDone, nil},
		"not ready":                  {[]StepResult{refusedOffer}, nil, StepRefused, []string{offerNotReady}},
		"not ready, pending":         {[]StepResult{pendingClaim}, nil, StepPending, []string{claim2, later}},
		"two not ready":              {[]StepResult{refusedOffer, pendingClaim}, nil, StepRefused, []string{offerNotReady, claim2, later}},
		"beside a refused one":       {[]StepResult{refused, refusedOffer}, nil, StepRefused, []string{offerNotReady, again}},
		"beside a pending one":       {[]StepResult{pending, refusedOffer}, nil, StepRefused, []string{offerNotReady, later}},
		"beside a paused offer":      {[]StepResult{paused, refusedOffer}, nil, StepRefused, []string{offerNotReady, pausedText("member", "a-5")}},
		"beside one that failed":     {[]StepResult{pendingClaim}, errors.New("no answer"), StepFailed, []string{claim2, later}},
		"refused for another reason": {[]StepResult{refused}, nil, StepRefused, []string{again}},
		"committed after all": {[]StepResult{{TaskID: "task-1", op: "offer", Report: notReady, Settled: true, Outcome: "committed"}}, nil,
			StepDone, nil},
		"another step with that code": {[]StepResult{{TaskID: "task-1", Report: notReady, Settled: true, Outcome: "not_committed"}}, nil,
			StepRefused, []string{again}},
	} {
		ans := recovered(c.results, c.err)
		if ans.Status != c.status || ans.OK != (c.status == StepDone || c.status == StepPending) || (ans.Error != nil) != (c.err != nil) ||
			ans.NextAction != strings.Join(c.next, " ") {
			t.Errorf("%s: %+v", name, ans)
		}
	}
	for path, want := range map[string]string{attemptsPath: "offer", attemptsPath + "/claim": "claim", attemptsPath + "/a-1/accept": "",
		attemptsPath + "/claim/claim": "", "": ""} {
		if got := creatingOp(path); got != want {
			t.Errorf("the step of %q: %q, want %q", path, got, want)
		}
	}
}
