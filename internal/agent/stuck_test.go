package agent

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// The stop of a repeated coordinator turn (stuck.go; docs/
// DESIGN-COORDINATOR-TURNS.md, sections 5 and 6, increment 1a).

var stuckTask = TaskRef{HubID: "hub-1", ProjectID: "project-1", TaskID: "task-1"}

// stuckEnv is a coordinator with one action.needed message on task-1 that
// its turns never acknowledge and take no step on, the shell denied once:
// the first team's loop of 2026-11-20.
func stuckEnv(t *testing.T) *loopEnv {
	t.Helper()
	e := newLoopEnv(t)
	e.host.role = "coordinator"
	e.host.paged = true
	e.give(actionMsg("m1", stuckTask))
	e.next = func(TurnSpec, *fakeHost) TurnResult {
		return TurnResult{Outcome: TurnFinished, CostUSD: 0.41, Summary: "verify-delivery was denied.",
			Denials: []string{"Bash"}}
	}
	return e
}

// give delivers a message to the member: pending, and in its inbox.
func (e *loopEnv) give(m inboxMessage) {
	e.host.mu.Lock()
	defer e.host.mu.Unlock()
	if m.Seq == 0 {
		m.Seq = msgSeq.Add(1)
	}
	if e.host.inbox == nil {
		e.host.inbox = []inboxMessage{}
	}
	e.host.inbox = append(e.host.inbox, m)
	e.host.pending = append(e.host.pending, PendingMessage{ID: m.ID, Seq: m.Seq, Kind: m.Kind})
}

// actionMsg is an action.needed message whose pull subject needs merged.
func actionMsg(id string, task TaskRef) inboxMessage {
	m := inboxMessage{ID: id, Kind: "action.needed", Text: "Action needed on " + task.TaskID + "."}
	m.Action = &struct {
		Subjects []actionSubject `json:"subjects"`
	}{Subjects: []actionSubject{{Kind: "pull", Task: &task, Needs: []string{"merged"},
		Pull: &briefPull{Pull: 8, URL: "https://git.example.test/crew/p/pulls/8", State: "merged"}}}}
	return m
}

// lifecycleMsg is a lifecycle notice whose envelope names task.
func lifecycleMsg(id string, task *TaskRef, text string) inboxMessage {
	return inboxMessage{ID: id, Kind: "lifecycle", Task: task, Text: text}
}

// answerMsg is the answer to the escalation of the set id.
func answerMsg(id, escalation, set string) inboxMessage {
	m := inboxMessage{ID: id, Kind: "lifecycle", Text: "Escalation " + escalation + " is answered."}
	m.Escalation = &struct {
		ID        string `json:"id"`
		Category  string `json:"category"`
		Question  string `json:"question"`
		Decision  string `json:"decision"`
		Rationale string `json:"rationale"`
	}{ID: escalation, Category: stuckCategory, Question: set + "\nThe coordinator's turn acknowledged none of them.",
		Decision: "they need nothing", Rationale: "the launcher checks the delivery"}
	return m
}

func (e *loopEnv) callsOf(op string) []StepCall {
	e.host.mu.Lock()
	defer e.host.mu.Unlock()
	var out []StepCall
	for _, c := range e.host.calls {
		if c.Op == op {
			out = append(out, c)
		}
	}
	return out
}

func (e *loopEnv) pendingNow() []string {
	e.host.mu.Lock()
	defer e.host.mu.Unlock()
	return pendingIDs(e.host.pending)
}

func ackedIDs(c StepCall) string {
	var in struct {
		IDs []string `json:"ids"`
	}
	_ = json.Unmarshal(c.Body, &in)
	return strings.Join(in.IDs, ",")
}

func raisedBody(t *testing.T, c StepCall) map[string]any {
	t.Helper()
	var b map[string]any
	if err := json.Unmarshal(c.Body, &b); err != nil {
		t.Fatal(err)
	}
	return b
}

// The loop of 2026-11-20 (section 5.5): the first turn takes no step and
// acknowledges nothing, so no second turn starts. The launcher raises one
// escalation, category retry, on the pull subject's task, with the set's
// identity on its question's first line and the denial in its sentence, under
// the key derived from the identity, then acknowledges the message and keeps
// it. Eleven minutes on, the 41 turns of that day are one.
func TestStuckLoopOf20261120(t *testing.T) {
	e := stuckEnv(t)
	e.tick(t)
	e.ticksTo(t, e.clock.Add(11*time.Minute))
	if len(e.specs) != 1 {
		t.Fatalf("%d turns, want the first only", len(e.specs))
	}
	raised, acked := e.callsOf("escalate"), e.callsOf("ack")
	if len(raised) != 1 || len(acked) != 1 || ackedIDs(acked[0]) != "m1" {
		t.Fatalf("raised %d, acknowledged %v", len(raised), acked)
	}
	st := readTurnState(e.home)
	if len(st.Stuck) != 1 || st.Unacked != nil {
		t.Fatalf("the state: stuck %+v, count %+v", st.Stuck, st.Unacked)
	}
	s := st.Stuck[0]
	since := e.records(t)[0].EndedAt
	if s.ID != stuckIdentity("agent-1", since) || s.Stage != stuckWaiting || s.Escalation != "esc-1" ||
		len(s.Messages) != 1 || s.Messages[0].ID != "m1" || !strings.Contains(s.Messages[0].Text, "Action needed on task-1.") {
		t.Fatalf("the set: %+v", s)
	}
	if raised[0].Key != stuckKey(s.ID) || len(raised[0].Key) > 128 {
		t.Fatalf("the raise's key: %q", raised[0].Key)
	}
	b := raisedBody(t, raised[0])
	q, _ := b["question"].(string)
	task, _ := b["task"].(map[string]any)
	if b["category"] != "retry" || b["urgency"] != "today" || task["task_id"] != "task-1" ||
		firstLine(q) != s.ID || !strings.Contains(q, "acknowledged none of them and took no step") ||
		!strings.Contains(q, "denied 1 time(s): Bash") || len(q) > maxStuckQuestion {
		t.Fatalf("the escalation: %s", raised[0].Body)
	}
	if ctx, _ := b["context"].(string); !strings.Contains(ctx, "Messages: m1.") || !strings.Contains(ctx, "verify-delivery was denied.") {
		t.Fatalf("the context: %q", ctx)
	}
	if h := lastHold(e); h.Kind == holdUnacknowledged {
		t.Fatalf("an unacknowledged hold for an escalated set: %+v", h)
	}
	if p := e.pendingNow(); len(p) != 0 {
		t.Fatalf("still pending: %v", p)
	}
}

// Another message still gets its turn, whose brief names the waiting set in
// one line; the answer then gives the set one turn, whose brief carries the
// set's messages from the record, and the record goes once the answer is
// acknowledged.
func TestStuckReleasedByAnswer(t *testing.T) {
	e := stuckEnv(t)
	e.tick(t)
	id := readTurnState(e.home).Stuck[0].ID
	e.give(lifecycleMsg("m2", nil, "The operator's note."))
	e.next = func(_ TurnSpec, h *fakeHost) TurnResult { h.ack("m2"); return TurnResult{Outcome: TurnFinished} }
	e.tick(t)
	if len(e.specs) != 2 || !strings.Contains(e.specs[1].Prompt, "Message(s) m1 wait for the escalation of "+id) ||
		strings.Contains(e.specs[1].Prompt, "Action needed on task-1.") {
		t.Fatalf("%d turns; the other message's brief:\n%s", len(e.specs), lastPrompt(e))
	}

	e.give(answerMsg("a1", "esc-1", id))
	e.next = func(_ TurnSpec, h *fakeHost) TurnResult { h.ack("a1"); return TurnResult{Outcome: TurnFinished} }
	e.tick(t)
	if len(e.specs) != 3 || !strings.Contains(e.specs[2].Prompt, "Message a1 answers the escalation of "+id) ||
		!strings.Contains(e.specs[2].Prompt, "Action needed on task-1.") {
		t.Fatalf("%d turns; the answer's brief:\n%s", len(e.specs), lastPrompt(e))
	}
	st := readTurnState(e.home)
	if len(st.Stuck) != 1 || st.Stuck[0].Stage != stuckAnswered || st.Stuck[0].Answer != "a1" {
		t.Fatalf("after the answer's turn: %+v", st.Stuck)
	}
	e.tick(t)
	if st := readTurnState(e.home); len(st.Stuck) != 0 || len(e.specs) != 3 {
		t.Fatalf("the answered set was not removed: %+v (%d turns)", st.Stuck, len(e.specs))
	}
	if n := len(e.callsOf("escalate")); n != 1 {
		t.Fatalf("%d escalations", n)
	}
}

// A turn that acknowledges its message to wait is not counted, and raises
// nothing.
func TestStuckWaitByAck(t *testing.T) {
	e := stuckEnv(t)
	e.next = func(_ TurnSpec, h *fakeHost) TurnResult { h.ack("m1"); return TurnResult{Outcome: TurnFinished} }
	e.tick(t)
	st := readTurnState(e.home)
	if len(e.callsOf("escalate")) != 0 || len(st.Stuck) != 0 || st.Unacked != nil {
		t.Fatalf("a turn that acknowledged: stuck %+v, count %+v", st.Stuck, st.Unacked)
	}
}

// Two turns that take steps but acknowledge nothing stop after the second:
// the first keeps today's wait.
func TestStuckTwoTurnsWithSteps(t *testing.T) {
	e := stuckEnv(t)
	e.next = func(_ TurnSpec, h *fakeHost) TurnResult {
		h.steps++
		return TurnResult{Outcome: TurnFinished, Summary: "Read the board."}
	}
	e.tick(t)
	if st := readTurnState(e.home); len(st.Stuck) != 0 || st.Unacked == nil || st.Unacked.Turns != 1 {
		t.Fatalf("after one turn with a step: stuck %+v, count %+v", st.Stuck, st.Unacked)
	}
	e.ticksTo(t, e.clock.Add(defaultUnackedWait+2*turnGap))
	e.ticksTo(t, e.clock.Add(time.Hour))
	if len(e.specs) != 2 {
		t.Fatalf("%d turns, want two", len(e.specs))
	}
	raised := e.callsOf("escalate")
	recs := e.records(t)
	if len(raised) != 1 {
		t.Fatalf("%d escalations", len(raised))
	}
	q, _ := raisedBody(t, raised[0])["question"].(string)
	if !strings.Contains(q, fmt.Sprintf("Two turns in a row, %s and %s, acknowledged none of these messages; the last "+
		"took 1 step(s).", recs[0].ID, recs[1].ID)) {
		t.Fatalf("the question: %q", q)
	}
}

// A raise that fails is tried again at a later tick under the same key, and
// the set's messages start no turn meanwhile; idempotency_conflict alone
// means raised already.
func TestStuckRaiseRetried(t *testing.T) {
	e := stuckEnv(t)
	e.host.refuse = map[string]*StepError{"escalate": {Code: "unavailable", Retryable: true}}
	e.tick(t)
	e.ticksTo(t, e.clock.Add(time.Hour))
	st := readTurnState(e.home)
	if len(e.specs) != 1 || len(st.Stuck) != 1 || st.Stuck[0].Stage != stuckRecorded || len(e.callsOf("ack")) != 0 {
		t.Fatalf("%d turns; stuck %+v", len(e.specs), st.Stuck)
	}
	for _, refusal := range []string{"request_in_progress", "project_not_granted", "invalid_request"} {
		e.host.mu.Lock()
		e.host.refuse = map[string]*StepError{"escalate": {Code: refusal}}
		e.host.mu.Unlock()
		e.tick(t)
		if st := readTurnState(e.home); st.Stuck[0].Stage != stuckRecorded {
			t.Fatalf("%s was read as raised", refusal)
		}
	}
	e.host.mu.Lock()
	e.host.refuse = map[string]*StepError{"escalate": {Code: "idempotency_conflict"}}
	e.host.mu.Unlock()
	e.tick(t)
	st = readTurnState(e.home)
	raised := e.callsOf("escalate")
	for _, c := range raised {
		if c.Key != raised[0].Key || string(c.Body) != string(raised[0].Body) {
			t.Fatal("a later raise sent another key or body")
		}
	}
	if st.Stuck[0].Stage != stuckWaiting || st.Stuck[0].Escalation != "" || len(e.callsOf("ack")) != 1 ||
		len(e.specs) != 1 {
		t.Fatalf("after idempotency_conflict: %+v, %d turns", st.Stuck, len(e.specs))
	}
}

// An acknowledgement that fails is tried again; the escalation is not
// raised twice.
func TestStuckAckRetried(t *testing.T) {
	e := stuckEnv(t)
	e.host.refuse = map[string]*StepError{"ack": {Code: "unavailable", Retryable: true}}
	e.tick(t)
	if st := readTurnState(e.home); st.Stuck[0].Stage != stuckRaised || st.Stuck[0].Escalation != "esc-1" {
		t.Fatalf("after a failed acknowledgement: %+v", st.Stuck)
	}
	e.host.mu.Lock()
	e.host.refuse = nil
	e.host.mu.Unlock()
	e.tick(t)
	if st := readTurnState(e.home); st.Stuck[0].Stage != stuckWaiting || len(e.callsOf("escalate")) != 1 ||
		len(e.specs) != 1 {
		t.Fatalf("after the retry: %+v, %d turns", st.Stuck, len(e.specs))
	}
}

// The boundary table of section 5.4, row by row: a launcher stopped there
// leaves its turn state as written, and the next start (a fresh loop on the
// same home) reads only that state and aicrewd.
func TestStuckBoundaryRows(t *testing.T) {
	recorded := func(t *testing.T) (*loopEnv, stuckSet) {
		t.Helper()
		e := stuckEnv(t)
		e.host.refuse = map[string]*StepError{"escalate": {Code: "unavailable", Retryable: true}}
		e.tick(t)
		e.host.refuse = nil
		s := *readTurnState(e.home).Stuck[0]
		if s.Stage != stuckRecorded {
			t.Fatalf("the set: %+v", s)
		}
		return e, s
	}
	restart := func(e *loopEnv) {
		e.loop = &TurnLoop{Home: e.home, Client: e.loop.Client, Host: e.host, Log: e.loop.Log, Now: e.loop.Now, Head: e.loop.Head, Clean: e.loop.Clean, Run: e.loop.Run}
	}
	setStage := func(t *testing.T, e *loopEnv, f func(s *stuckSet)) {
		t.Helper()
		st := readTurnState(e.home)
		f(st.Stuck[0])
		if err := writeTurnState(e.home, st); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("after the turn, before the count is saved", func(t *testing.T) {
		// No count and no record: the message gets a turn again, as today,
		// and that turn is the one the stop counts.
		e := stuckEnv(t)
		e.tick(t)
		if len(e.specs) != 1 || len(e.callsOf("escalate")) != 1 {
			t.Fatalf("%d turns, %d escalations", len(e.specs), len(e.callsOf("escalate")))
		}
	})
	t.Run("recorded, before or after the raise", func(t *testing.T) {
		e, s := recorded(t)
		restart(e)
		e.tick(t)
		raised := e.callsOf("escalate")
		st := readTurnState(e.home)
		if len(raised) != 2 || raised[1].Key != stuckKey(s.ID) || st.Stuck[0].Stage != stuckWaiting || len(e.specs) != 1 {
			t.Fatalf("raised %d; %+v", len(raised), st.Stuck)
		}
	})
	t.Run("raised, before the acknowledgement commits", func(t *testing.T) {
		e, _ := recorded(t)
		setStage(t, e, func(s *stuckSet) { s.Stage = stuckRaised })
		restart(e)
		e.tick(t)
		if st := readTurnState(e.home); len(e.callsOf("escalate")) != 1 || st.Stuck[0].Stage != stuckWaiting ||
			len(e.callsOf("ack")) != 1 {
			t.Fatalf("%+v", st.Stuck)
		}
	})
	t.Run("acknowledged, before waiting is saved", func(t *testing.T) {
		e, s := recorded(t)
		setStage(t, e, func(s *stuckSet) { s.Stage = stuckRaised })
		e.host.mu.Lock()
		e.host.ack("m1")
		e.host.inbox = nil
		e.host.mu.Unlock()
		restart(e)
		e.tick(t)
		if st := readTurnState(e.home); st.Stuck[0].Stage != stuckWaiting || len(e.callsOf("ack")) != 1 {
			t.Fatalf("%+v", st.Stuck)
		}
		// The content comes from the record, not from aicrewd.
		e.give(answerMsg("a1", "esc-9", s.ID))
		e.next = func(_ TurnSpec, h *fakeHost) TurnResult { h.ack("a1"); return TurnResult{Outcome: TurnFinished} }
		e.tick(t)
		if len(e.specs) != 2 || !strings.Contains(lastPrompt(e), "Action needed on task-1.") {
			t.Fatalf("%d turns; %s", len(e.specs), lastPrompt(e))
		}
		if st := readTurnState(e.home); st.Stuck[0].Escalation != "esc-9" {
			t.Fatalf("the answer did not name the escalation: %+v", st.Stuck[0])
		}
	})
	t.Run("waiting, before the answer", func(t *testing.T) {
		e := stuckEnv(t)
		e.tick(t)
		restart(e)
		e.ticksTo(t, e.clock.Add(time.Hour))
		if len(e.specs) != 1 || len(e.callsOf("escalate")) != 1 || len(e.callsOf("ack")) != 1 {
			t.Fatalf("%d turns", len(e.specs))
		}
	})
	t.Run("the answer arrived, before answered is saved", func(t *testing.T) {
		e := stuckEnv(t)
		e.tick(t)
		id := readTurnState(e.home).Stuck[0].ID
		for i := range 12 {
			e.give(lifecycleMsg(fmt.Sprintf("old%d", i), nil, "An older notice."))
		}
		e.give(answerMsg("a1", "esc-1", id))
		restart(e)
		// The older notices are handled first; the answer is matched when
		// the brief reads it.
		e.next = func(_ TurnSpec, h *fakeHost) TurnResult {
			n := min(len(h.pending), maxBriefMessages)
			h.ack(pendingIDs(h.pending[:n])...)
			h.inbox = slices.DeleteFunc(h.inbox, func(m inboxMessage) bool { return !slices.Contains(pendingIDs(h.pending), m.ID) })
			return TurnResult{Outcome: TurnFinished}
		}
		e.ticksTo(t, e.clock.Add(10*time.Minute))
		st := readTurnState(e.home)
		if len(st.Stuck) != 0 || !strings.Contains(lastPrompt(e), "Message a1 answers the escalation of "+id) {
			t.Fatalf("%+v; %s", st.Stuck, lastPrompt(e))
		}
	})
	t.Run("answered, before or during the answer's turn", func(t *testing.T) {
		e := stuckEnv(t)
		e.tick(t)
		id := readTurnState(e.home).Stuck[0].ID
		e.give(answerMsg("a1", "esc-1", id))
		setStage(t, e, func(s *stuckSet) { s.Stage, s.Answer = stuckAnswered, "a1" })
		restart(e)
		e.next = func(_ TurnSpec, h *fakeHost) TurnResult { h.ack("a1"); return TurnResult{Outcome: TurnFinished} }
		e.tick(t)
		if len(e.specs) != 2 || !strings.Contains(lastPrompt(e), "Action needed on task-1.") {
			t.Fatalf("%d turns; %s", len(e.specs), lastPrompt(e))
		}
	})
	t.Run("the answer left pending, before the removal", func(t *testing.T) {
		e := stuckEnv(t)
		e.tick(t)
		setStage(t, e, func(s *stuckSet) { s.Stage, s.Answer = stuckAnswered, "a1" })
		restart(e)
		e.tick(t)
		if st := readTurnState(e.home); len(st.Stuck) != 0 {
			t.Fatalf("%+v", st.Stuck)
		}
	})
	t.Run("after the removal", func(t *testing.T) {
		e := stuckEnv(t)
		e.tick(t)
		setStage(t, e, func(s *stuckSet) { s.Stage, s.Answer = stuckAnswered, "a1" })
		e.tick(t)
		restart(e)
		e.ticksTo(t, e.clock.Add(time.Hour))
		if len(e.specs) != 1 || len(e.callsOf("escalate")) != 1 {
			t.Fatalf("%d turns", len(e.specs))
		}
	})
}

// Eleven fresh, short lifecycle notices: the ten the brief carried form the
// set and are acknowledged; the eleventh stays pending and gets its own turn.
func TestStuckElevenNotices(t *testing.T) {
	e := newLoopEnv(t)
	e.host.role, e.host.paged = "coordinator", true
	for i := range maxBriefMessages + 1 {
		e.give(lifecycleMsg(fmt.Sprintf("n%d", i), &stuckTask, "Attempt submitted."))
	}
	e.tick(t)
	st := readTurnState(e.home)
	acked := e.callsOf("ack")
	if len(st.Stuck) != 1 || len(st.Stuck[0].Messages) != maxBriefMessages || len(acked) != 1 ||
		strings.Count(ackedIDs(acked[0]), ",") != maxBriefMessages-1 || slices.Contains(strings.Split(ackedIDs(acked[0]), ","), "n10") {
		t.Fatalf("the set: %+v; acknowledged %v", st.Stuck, acked)
	}
	if p := e.pendingNow(); len(p) != 1 || p[0] != "n10" {
		t.Fatalf("pending: %v", p)
	}
	e.tick(t)
	if len(e.specs) != 2 || !strings.Contains(lastPrompt(e), "n10") {
		t.Fatalf("%d turns; the eleventh's turn:\n%s", len(e.specs), lastPrompt(e))
	}
}

// A batch cut by the brief's byte bound: an entry the cut reached is not in
// the set and stays pending.
func TestStuckBriefCut(t *testing.T) {
	e := newLoopEnv(t)
	e.host.role, e.host.paged = "coordinator", true
	long := strings.Repeat("x", maxBriefText)
	for i := range maxBriefMessages {
		m := actionMsg(fmt.Sprintf("b%d", i), stuckTask)
		for j := range 3 {
			m.Action.Subjects[0].Failed = append(m.Action.Subjects[0].Failed,
				briefCheck{Name: fmt.Sprintf("check-%d", j), Conclusion: "failure", Excerpt: long})
		}
		e.give(m)
	}
	e.tick(t)
	if !strings.Contains(lastPrompt(e), "The brief was cut at its bound") {
		t.Fatal("the brief was not cut")
	}
	st := readTurnState(e.home)
	if len(st.Stuck) != 1 {
		t.Fatalf("stuck: %+v", st.Stuck)
	}
	var in []string
	for _, m := range st.Stuck[0].Messages {
		in = append(in, m.ID)
	}
	if len(in) == 0 || len(in) == maxBriefMessages {
		t.Fatalf("the set holds %d of %d entries", len(in), maxBriefMessages)
	}
	for i := range maxBriefMessages {
		id := fmt.Sprintf("b%d", i)
		whole := strings.Contains(lastPrompt(e), fmt.Sprintf("- Message %s ", id)) &&
			(i+1 == maxBriefMessages || strings.Contains(lastPrompt(e), fmt.Sprintf("- Message b%d ", i+1)))
		if slices.Contains(in, id) != whole {
			t.Errorf("%s: in the set %v, whole in the brief %v", id, slices.Contains(in, id), whole)
		}
		if slices.Contains(in, id) == slices.Contains(e.pendingNow(), id) {
			t.Errorf("%s: in the set %v, pending %v", id, slices.Contains(in, id), slices.Contains(e.pendingNow(), id))
		}
	}
}

// A message that names no task falls back to today's waits and hold: no
// escalation can carry it.
func TestStuckNoTaskFallsBack(t *testing.T) {
	e := newLoopEnv(t)
	e.host.role, e.host.paged = "coordinator", true
	e.give(lifecycleMsg("n1", nil, "The operator's note."))
	e.tick(t)
	st := readTurnState(e.home)
	if len(e.callsOf("escalate")) != 0 || len(st.Stuck) != 0 || st.Unacked == nil || st.Unacked.Turns != 1 {
		t.Fatalf("stuck %+v, count %+v", st.Stuck, st.Unacked)
	}
}

// A turn that changes nothing on the answer to a stuck set's escalation
// falls back too: no second escalation, so the stop cannot loop; the record
// stays, and the brief keeps carrying the set.
func TestStuckAnswerFallsBack(t *testing.T) {
	e := stuckEnv(t)
	e.tick(t)
	id := readTurnState(e.home).Stuck[0].ID
	e.give(answerMsg("a1", "esc-1", id))
	e.tick(t)
	e.tick(t)
	st := readTurnState(e.home)
	if len(e.callsOf("escalate")) != 1 || st.Unacked == nil || len(st.Stuck) != 1 || st.Stuck[0].Stage != stuckAnswered {
		t.Fatalf("%d escalations; count %+v; stuck %+v", len(e.callsOf("escalate")), st.Unacked, st.Stuck)
	}
	if len(e.specs) != 2 || !strings.Contains(lastPrompt(e), "Action needed on task-1.") {
		t.Fatalf("%d turns; %s", len(e.specs), lastPrompt(e))
	}
}

// A stuck lifecycle message (a submitted result, row L1) is escalated on
// its envelope's task.
func TestStuckLifecycleEnvelopeTask(t *testing.T) {
	e := newLoopEnv(t)
	e.host.role, e.host.paged = "coordinator", true
	other := TaskRef{HubID: "hub-1", ProjectID: "project-1", TaskID: "task-9"}
	e.give(lifecycleMsg("l1", &other, "Attempt a-1 submitted result 1."))
	e.tick(t)
	raised := e.callsOf("escalate")
	if len(raised) != 1 {
		t.Fatalf("%d escalations", len(raised))
	}
	if task, _ := raisedBody(t, raised[0])["task"].(map[string]any); task["task_id"] != "task-9" {
		t.Fatalf("the escalation's task: %v", task)
	}
}

// The operator's pause and resume clear the sets.
func TestStuckClearedByPause(t *testing.T) {
	e := stuckEnv(t)
	e.tick(t)
	e.host.mu.Lock()
	e.host.paused = &PauseNote{}
	e.host.mu.Unlock()
	e.tick(t)
	if st := readTurnState(e.home); len(st.Stuck) != 0 {
		t.Fatalf("after the pause: %+v", st.Stuck)
	}
}

// A worker keeps today's waits: only a coordinator's launcher may raise.
func TestStuckOnlyCoordinators(t *testing.T) {
	e := stuckEnv(t)
	e.host.role = "worker"
	e.tick(t)
	if st := readTurnState(e.home); len(e.callsOf("escalate")) != 0 || len(st.Stuck) != 0 || st.Unacked == nil {
		t.Fatalf("a worker's turn: stuck %+v", st.Stuck)
	}
}
