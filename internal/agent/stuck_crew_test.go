package agent

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/store"
)

// lossyHost is the launcher's step server with the reply to its first raise
// lost: aicrewd commits the escalation, and the launcher stops before it
// records the stage raised.
type lossyHost struct {
	turnHost
	lose bool
	// raises are aicrewd's answers to the raises.
	raises []StepAnswer
}

func (h *lossyHost) Do(ctx context.Context, call StepCall) StepAnswer {
	ans := h.turnHost.Do(ctx, call)
	if call.Op == "escalate" {
		h.raises = append(h.raises, ans)
	}
	if call.Op == "escalate" && h.lose {
		h.lose = false
		return StepAnswer{Status: StepFailed, Error: &StepError{Code: "unavailable", Retryable: true}}
	}
	return ans
}

var briefMessageID = regexp.MustCompile(`(?m)^- Message (\S+) \(`)

// A real launcher restart between the raise and its record, against aicrewd:
// the restarted launcher resumes its session with a new generation, so its
// second raise under the set's key is refused idempotency_conflict, which it
// reads as raised; nothing is raised twice; the record reaches waiting under
// the set's identity before any answer; more than 100 older messages are
// pending while the escalation is answered during the downtime, and the
// launcher learns of the answer from the open escalations, not from the
// brief's read.
func TestStuckRestartAgainstAicrewd(t *testing.T) {
	ctx := context.Background()
	s := setupStepsWith(t, crewOptions{role: store.RoleCoordinator, steps: true, shortHome: true})
	defer swapAccess(fakeAccess{})()
	task := &store.TaskRef{HubID: "hub-test", ProjectID: "project-t", TaskID: "task-1"}
	send := func(key, text string, task *store.TaskRef) {
		t.Helper()
		if _, err := s.store.SendMessage(ctx, s.coord, key, store.NewMessage{SessionID: s.coordSess.ID,
			Generation: s.coordSess.Generation, To: s.agentID, Task: task, Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	send("stuck-1", "Please merge the pull request of task-1.", task)

	clock := time.Now()
	turns := 0
	var prompts []string
	run := func(acks func() turnHost) func(context.Context, TurnSpec) TurnResult {
		return func(ctx context.Context, spec TurnSpec) TurnResult {
			turns++
			prompts = append(prompts, spec.Prompt)
			if turns == 1 {
				return TurnResult{Outcome: TurnFinished, Denials: []string{"Bash"}, Summary: "The check was denied."}
			}
			// Later turns handle what their brief carried.
			var ids []string
			for _, m := range briefMessageID.FindAllStringSubmatch(spec.Prompt, -1) {
				ids = append(ids, m[1])
			}
			if len(ids) > 0 {
				body := fmt.Sprintf(`{"ids":["%s"]}`, strings.Join(ids, `","`))
				if ans := acks().Do(ctx, StepCall{Version: 1, Op: "ack", Body: []byte(body)}); !ans.OK {
					t.Errorf("the turn's acknowledgement: %s", stepRefusal(ans))
				}
			}
			return TurnResult{Outcome: TurnFinished}
		}
	}
	loopOn := func(host turnHost) *TurnLoop {
		l := &TurnLoop{Home: s.cfg.Home, Client: "claude", Host: host, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Now: func() time.Time { return clock }, Head: func(context.Context, string) string { return "" },
			Clean: func(context.Context, string) bool { return true }}
		l.Run = run(func() turnHost { return l.Host })
		return l
	}
	tick := func(l *TurnLoop) {
		clock = clock.Add(turnGap + time.Second)
		l.Tick(ctx)
	}

	first := serveSteps(s.d.Session.(*Engine))
	if first == nil {
		t.Fatal("the step channel is not served")
	}
	l := loopOn(&lossyHost{turnHost: first, lose: true})
	tick(l)
	st := readTurnState(s.cfg.Home)
	if turns != 1 || len(st.Stuck) != 1 || st.Stuck[0].Stage != stuckRecorded {
		t.Fatalf("%d turns; stuck %+v", turns, st.Stuck)
	}
	id := st.Stuck[0].ID
	open, err := s.store.ListEscalations(ctx, s.operator, s.teamID, true)
	if err != nil || len(open) != 1 || firstLine(open[0].Question) != id || open[0].Category != "retry" {
		t.Fatalf("the escalation committed before the stop: %+v %v", open, err)
	}
	_ = first.Close()

	// The downtime: more than 100 older messages, then the answer.
	for i := range 105 {
		send(fmt.Sprintf("older-%d", i), fmt.Sprintf("An older note %d.", i), nil)
	}
	if _, err := s.store.AnswerEscalation(ctx, s.operator, "answer-1", open[0].ID, store.EscalationAnswer{
		Decision: "they need nothing", Rationale: "the launcher checks the delivery"}); err != nil {
		t.Fatal(err)
	}

	// The restart resumes the session with a new generation.
	e2 := s.engine(t)
	if err := e2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	second := serveSteps(e2)
	if second == nil {
		t.Fatal("the step channel is not served after the restart")
	}
	defer func() { _ = second.Close() }()
	host := &lossyHost{turnHost: second}
	l = loopOn(host)
	tick(l)
	if len(host.raises) != 1 || host.raises[0].Error == nil || host.raises[0].Error.Code != "idempotency_conflict" {
		t.Fatalf("the restarted launcher's raise: %+v", host.raises)
	}
	// The open escalations no longer list the set's: answered, and the
	// tick's turn, on the older messages, carries the set from the record
	// before them.
	st = readTurnState(s.cfg.Home)
	if len(st.Stuck) != 1 || st.Stuck[0].ID != id || st.Stuck[0].Stage != stuckAnswered || st.Stuck[0].Answer != "" ||
		!st.Stuck[0].Carried {
		t.Fatalf("after the restart's first tick: %+v", st.Stuck)
	}
	p := prompts[len(prompts)-1]
	sec := strings.Index(p, "## Escalations of stuck messages, answered")
	if sec < 0 || !strings.Contains(p[sec:], "Please merge the pull request of task-1.") ||
		sec > strings.Index(p, "An older note 0.") || !strings.Contains(p, "`docs/HANDOFF.md`") {
		t.Fatalf("the brief after the restart:\n%s", p)
	}
	all, err := s.store.ListEscalations(ctx, s.operator, s.teamID, false)
	if err != nil || len(all) != 1 {
		t.Fatalf("raised %d escalations: %v", len(all), err)
	}

	// The record goes at the next tick; the older messages and the answer
	// get their turns, ten at a time.
	tick(l)
	if st := readTurnState(s.cfg.Home); len(st.Stuck) != 0 {
		t.Fatalf("the carried set was not removed: %+v", st.Stuck)
	}
	for range 30 {
		if p, err := s.store.PendingInboxWithToken(ctx, e2.stepToken()); err != nil || len(p) == 0 {
			break
		}
		tick(l)
	}
	if st := readTurnState(s.cfg.Home); len(st.Stuck) != 0 {
		t.Fatalf("the set was not released: %+v", st.Stuck)
	}
	pending, err := s.store.PendingInboxWithToken(ctx, e2.stepToken())
	if err != nil || len(pending) != 0 {
		t.Fatalf("still pending: %d %v", len(pending), err)
	}
	if all, _ := s.store.ListEscalations(ctx, s.operator, s.teamID, false); len(all) != 1 {
		t.Fatalf("raised %d escalations in all", len(all))
	}
}
