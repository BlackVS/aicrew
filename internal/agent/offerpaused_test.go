package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func (s *stepEnv) setPause(t *testing.T, key, agent string, paused bool) {
	t.Helper()
	if res, err := s.store.SetPause(context.Background(), s.operator, key, s.teamID, agent, paused, ""); err != nil || !res.Changed {
		t.Fatalf("pause %s: %+v %v", key, res, err)
	}
}

func pausedText(whose, attempt string) string {
	withdraw := "`aicrew-agent step withdraw --attempt " + attempt + " --task task-1`"
	switch whose {
	case "member":
		return "The worker is paused by the operator: it starts no new turn until the resume, so this offer waits unless a turn " +
			"that still runs accepts it. To give the task to another worker, withdraw it with " + withdraw + ", then offer the task again."
	case "team":
		return "The team is paused by the operator: no member starts a new turn until the resume, so this offer waits unless a " +
			"turn that still runs accepts it, and so would an offer to any other worker. To take it back, use " + withdraw + "."
	}
	return ""
}

// The launcher's answer to an offer says whose pause holds the worker, with
// the command that withdraws it, and that command's step releases the
// offer. Without a pause the answer is as before.
func TestAnOffersAnswerNamesThePause(t *testing.T) {
	for _, whose := range []string{"", "member", "team"} {
		t.Run("paused by "+whose, func(t *testing.T) {
			s := setupOfferSteps(t)
			switch whose {
			case "member":
				s.setPause(t, "p-1", s.coordSess.AgentID, true)
			case "team":
				s.setPause(t, "p-1", "", true)
			}
			var answers []byte
			ans := s.call(t, &answers, StepCall{Op: "offer", Body: s.offerBody(t, nil)})
			r := stepResult(t, ans)
			if !ans.OK || ans.Status != StepDone || r.Outcome != "committed" || r.WorkerPaused != whose ||
				ans.NextAction != pausedText(whose, r.AttemptID) {
				t.Fatalf("the offer: %+v %s", ans, ans.Result)
			}
			if whose == "" && strings.Contains(string(ans.Result), "paused") {
				t.Fatalf("no pause, and the result names one: %s", ans.Result)
			}
			ans = s.call(t, &answers, StepCall{Op: "withdraw", AttemptID: r.AttemptID, TaskID: "task-1"})
			if !ans.OK || ans.Status != StepDone || ans.NextAction != "" {
				t.Fatalf("the withdrawal: %+v", ans)
			}
			if a := s.attempt(t, r.AttemptID); a.State != "closed" || a.CloseReason != "withdrawn" {
				t.Fatalf("after the withdrawal: %+v", a)
			}
		})
	}
}

// An offer whose launcher stopped before the settle is told of the pause by
// `aicrew-agent step recover`.
func TestARecoveredOfferNamesThePause(t *testing.T) {
	s := setupOfferSteps(t)
	s.setPause(t, "p-1", s.coordSess.AgentID, true)
	s.d.crash = func(p string) bool { return p == "sent" }
	if _, err := s.d.Run(context.Background(), StepRequest{Path: attemptsPath, Body: s.offerBody(t, nil), TaskID: "task-1"}); !errors.Is(err, errCrashed) {
		t.Fatalf("the crash: %v", err)
	}
	s.d.crash = nil
	var answers []byte
	ans := s.call(t, &answers, StepCall{Op: "recover"})
	if ans.Status != StepDone || ans.NextAction != pausedText("member", s.attemptOfTask(t)) {
		t.Fatalf("recover: %+v", ans)
	}
}

// A recovery whose other step is worse keeps that step's status and next
// action, and says the pause after it.
func TestARecoveryWithAWorseStepStillNamesThePause(t *testing.T) {
	offer := StepResult{AttemptID: "a-1", TaskID: "task-1", Settled: true, Outcome: "committed", WorkerPaused: pausedByMember}
	pending := StepResult{AttemptID: "a-2"}
	ans := recovered([]StepResult{offer, pending}, nil)
	if ans.Status != StepPending || !strings.HasPrefix(ans.NextAction, "A recovered step is still pending") ||
		!strings.HasSuffix(ans.NextAction, " "+pausedText("member", "a-1")) {
		t.Fatalf("with a pending step: %+v", ans)
	}
	if ans := recovered([]StepResult{offer}, errors.New("no answer")); ans.Status != StepFailed || ans.Error == nil ||
		ans.NextAction != pausedText("member", "a-1") {
		t.Fatalf("with a failed step: %+v", ans)
	}
}

// rewriteSettle answers as another aicrewd would: edit changes the settle's
// reply on its way to the launcher.
type rewriteSettle struct {
	next http.RoundTripper
	edit func(map[string]any)
	seen *int
}

func (r rewriteSettle) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := r.next.RoundTrip(req)
	if err != nil || !strings.HasSuffix(req.URL.Path, "/settle") {
		return resp, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	if body["worker_paused"] == "member" {
		*r.seen++
	}
	r.edit(body)
	raw, _ = json.Marshal(body)
	resp.Body, resp.ContentLength = io.NopCloser(bytes.NewReader(raw)), int64(len(raw))
	return resp, nil
}

// The launcher against an aicrewd that does not say the pause, or says a
// value this launcher does not know: the offer is answered as before.
func TestAnOfferAgainstAnotherAicrewd(t *testing.T) {
	for name, edit := range map[string]func(map[string]any){
		"an older aicrewd":  func(b map[string]any) { delete(b, "worker_paused") },
		"a value not known": func(b map[string]any) { b["worker_paused"] = "hub" },
	} {
		t.Run(name, func(t *testing.T) {
			s := setupOfferSteps(t)
			s.setPause(t, "p-1", s.coordSess.AgentID, true)
			seen := 0
			c := s.d.Crew.(*Crew)
			c.client.Transport = rewriteSettle{c.client.Transport, edit, &seen}
			var answers []byte
			ans := s.call(t, &answers, StepCall{Op: "offer", Body: s.offerBody(t, nil)})
			if !ans.OK || ans.Status != StepDone || ans.NextAction != "" || strings.Contains(string(ans.Result), "paused") {
				t.Fatalf("the offer: %+v %s", ans, ans.Result)
			}
			if seen != 1 {
				t.Fatalf("the pause was in %d settle answers before the change, want 1", seen)
			}
		})
	}
}
