package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A batched message's subjects each get their row, and each lifecycle
// message its own by its fields; a message past the brief's ten has its
// kind alone. The members are read once.
func TestTurnCausesByRow(t *testing.T) {
	e := newLoopEnv(t)
	e.host.members = json.RawMessage(`{"members":[{"agent_id":"coord-2","role":"coordinator"},` +
		`{"agent_id":"worker-1","role":"worker"}]}`)
	accepted := func(id, pull string) OpenAttempt {
		return OpenAttempt{ID: id, State: "running", Phase: "accepted",
			LatestResult: &LatestResult{ResultSeq: 1, Kind: resultPullRequest, Ref: pull}}
	}
	open := &OpenAttempts{Attempts: []OpenAttempt{accepted("att-1", "https://f.test/p/1"),
		accepted("att-2", "https://f.test/p/2"), {ID: "att-3", State: "running", Phase: "working"},
		accepted("att-4", "https://f.test/p/4")}}
	deliveries := map[string]*deliveryCheck{"att-4": {Pull: "https://f.test/p/4", Handed: true}}
	task := TaskRef{HubID: "h", ProjectID: "p", TaskID: "t1"}
	pull := func(att, url string, needs ...string) actionSubject {
		return actionSubject{Kind: "pull", AttemptID: att, Task: &task, Needs: needs, Pull: &briefPull{URL: url}}
	}
	batched := inboxMessage{ID: "b1", Kind: "action.needed"}
	batched.Action = &struct {
		Subjects []actionSubject `json:"subjects"`
	}{Subjects: []actionSubject{
		pull("att-1", "https://f.test/p/1", "merged"),
		pull("att-4", "https://f.test/p/4", "merged"),
		pull("att-2", "https://f.test/p/9", "merged"),
		pull("att-3", "https://f.test/p/3", "merged"),
		pull("att-9", "https://f.test/p/5", "merged"),
		pull("att-1", "https://f.test/p/1", "ci", "gates"),
		pull("att-1", "https://f.test/p/1", "pre_push"),
		pull("att-1", "https://f.test/p/1", "closed"),
		{Kind: "board", Task: &task, Board: &briefBoard{From: "BACKLOG", To: "READY"}},
		{Kind: "blocked", Task: &task},
		{Kind: "automation", Task: &task},
		{Kind: "review_pickup", Task: &task},
	}}
	escalated := inboxMessage{ID: "l3", Kind: "lifecycle"}
	escalated.Escalation = &struct {
		ID        string `json:"id"`
		Category  string `json:"category"`
		Question  string `json:"question"`
		Decision  string `json:"decision"`
		Rationale string `json:"rationale"`
	}{ID: "esc-1"}
	noted := inboxMessage{ID: "l6", Kind: "lifecycle"}
	noted.Operator = &struct {
		Note string `json:"note"`
		By   string `json:"by"`
	}{Note: "Hold."}
	msgs := []inboxMessage{batched, escalated, noted,
		{ID: "l10", Kind: "lifecycle", SenderAgentID: "coord-2"},
		{ID: "l4", Kind: "lifecycle", SenderAgentID: "worker-1"},
		{ID: "mm", Kind: "message", SenderAgentID: "worker-1"},
		{ID: "lx", Kind: "lifecycle", SenderAgentID: "gone-1"}}
	var pending []PendingMessage
	for _, m := range msgs {
		pending = append(pending, PendingMessage{ID: m.ID, Kind: m.Kind})
	}
	pending = append(pending, PendingMessage{ID: "far", Kind: "lifecycle"})
	causes := e.loop.causesOf(context.Background(), pending, msgs, open, deliveries)
	var rows []string
	for _, s := range causes[0].Subjects {
		rows = append(rows, s.Row)
	}
	want := []string{"A1", "A2", "A13", "A12", rowMergedOther, "A3 and A4", rowPrePush, "A5", rowBoard, "A9", "A10", "A11"}
	if !slices.Equal(rows, want) {
		t.Fatalf("the batched message's rows: %q", rows)
	}
	if b := causes[0].Subjects[8].Board; b == nil || b.From != "BACKLOG" || b.To != "READY" || b.CountsRead {
		t.Fatalf("the board cause: %+v", b)
	}
	raw, _ := json.Marshal(causes[0].Subjects[8])
	if !strings.Contains(string(raw), `"counts_read":false`) {
		t.Fatalf("the board cause does not say its counts were not read: %s", raw)
	}
	for i, w := range []struct{ row, role string }{{"L3", ""}, {"L6", ""}, {"L10", "coordinator"},
		{rowLifecycle, "worker"}, {"message", ""}, {rowLifecycle, senderNotMember}} {
		if c := causes[i+1]; c.Row != w.row || c.SenderRole != w.role || c.Unread {
			t.Errorf("cause %d: %+v, want %s", i+1, c, w.row)
		}
	}
	if c := causes[7]; c.Message != "far" || !c.Unread || c.Row != "" || c.Kind != "lifecycle" {
		t.Errorf("the unread cause: %+v", c)
	}
	if n := len(e.host.opCalls("members")); n != 1 {
		t.Errorf("%d members reads", n)
	}
	// Without the attempts or the members, the rows say what they cannot
	// tell apart.
	// An escalation's sender may be a coordinator, so its row names L10
	// too; one with no sender is L3 alone.
	e.host.members = nil
	senderEscalated := escalated
	senderEscalated.ID, senderEscalated.SenderAgentID = "l3s", "coord-2"
	msgs = append(msgs, senderEscalated)
	pending = append(pending, PendingMessage{ID: "l3s", Kind: "lifecycle"})
	causes = e.loop.causesOf(context.Background(), pending, msgs, nil, nil)
	last := causes[len(causes)-1]
	if causes[0].Subjects[0].Row != rowMergedUnread || causes[3].Row != "L10 or "+rowLifecycle ||
		causes[3].SenderRole != senderNotRead || causes[1].Row != "L3" ||
		last.Row != "L10 or L3" || last.SenderRole != senderNotRead {
		t.Fatalf("unread attempts and members: %+v %+v %+v", causes[0].Subjects[0], causes[3], last)
	}
}

// A coordinator's turn records what it acknowledged and section 5.1's
// result: a first turn with no step changed nothing; a turn that
// acknowledges changed something; a first turn with a step did not change
// nothing, and the second on the same messages did, with both step counts.
// A worker's turn records none of these fields.
func TestTurnRecordChangedNothing(t *testing.T) {
	t.Run("no step", func(t *testing.T) {
		e := stuckEnv(t)
		e.tick(t)
		r := e.records(t)[0]
		if len(r.Causes) != 1 || r.Causes[0].Message != "m1" || r.Causes[0].Subjects[0].Row == "" ||
			r.Acknowledged == nil || len(*r.Acknowledged) != 0 || r.ChangedNothing == nil ||
			!r.ChangedNothing.Result || r.ChangedNothing.Why != whyNoStep || r.ChangedNothing.StepsBefore != nil ||
			r.ChangedNothing.Steps == nil || *r.ChangedNothing.Steps != 0 {
			t.Fatalf("%+v %+v %+v", r.Causes, r.Acknowledged, r.ChangedNothing)
		}
	})
	t.Run("acknowledged", func(t *testing.T) {
		e := stuckEnv(t)
		e.next = func(_ TurnSpec, h *fakeHost) TurnResult { h.ack("m1"); return TurnResult{Outcome: TurnFinished} }
		e.tick(t)
		r := e.records(t)[0]
		if r.Acknowledged == nil || !slices.Equal(*r.Acknowledged, []string{"m1"}) || r.ChangedNothing.Result ||
			r.ChangedNothing.Why != whyAcked {
			t.Fatalf("%+v %+v", r.Acknowledged, r.ChangedNothing)
		}
	})
	t.Run("a step, then a second turn", func(t *testing.T) {
		e := stuckEnv(t)
		e.next = func(_ TurnSpec, h *fakeHost) TurnResult {
			h.mu.Lock()
			h.steps += 2
			h.mu.Unlock()
			return TurnResult{Outcome: TurnFinished}
		}
		e.ticksTo(t, e.clock.Add(time.Hour))
		recs := e.records(t)
		if len(recs) != 2 {
			t.Fatalf("%d turns", len(recs))
		}
		first, second := recs[0].ChangedNothing, recs[1].ChangedNothing
		if first.Result || first.Why != whyFirstStep || first.Steps == nil || *first.Steps != 2 {
			t.Fatalf("the first: %+v", first)
		}
		if !second.Result || second.Why != whySecond || second.Steps == nil || *second.Steps != 2 || second.StepsBefore == nil ||
			*second.StepsBefore != 2 {
			t.Fatalf("the second: %+v", second)
		}
	})
	t.Run("the pending read fails", func(t *testing.T) {
		e := stuckEnv(t)
		e.next = func(_ TurnSpec, h *fakeHost) TurnResult {
			h.mu.Lock()
			h.pendingErr = errors.New("aicrewd did not answer")
			h.mu.Unlock()
			return TurnResult{Outcome: TurnFinished}
		}
		e.tick(t)
		r := e.records(t)[0]
		if r.Acknowledged != nil || r.ChangedNothing.Result || r.ChangedNothing.Why != whyNotRead {
			t.Fatalf("%+v %+v", r.Acknowledged, r.ChangedNothing)
		}
	})
	// A step on A, then B arrives and the next turn takes a step on A and
	// B: B has had one turn, so that turn is no repeat and nothing is
	// escalated (hands review of #299; the rule before counted any earlier
	// turn).
	t.Run("a new message gets its own first turn", func(t *testing.T) {
		e := stuckEnv(t)
		e.next = func(_ TurnSpec, h *fakeHost) TurnResult {
			h.mu.Lock()
			h.steps++
			h.mu.Unlock()
			return TurnResult{Outcome: TurnFinished}
		}
		e.tick(t)
		e.give(actionMsg("m2", TaskRef{HubID: "hub-1", ProjectID: "project-1", TaskID: "task-2"}))
		for i := 0; i < 100 && len(e.specs) < 2; i++ {
			e.tick(t)
		}
		recs := e.records(t)
		if len(recs) != 2 {
			t.Fatalf("%d turns", len(recs))
		}
		second := recs[1].ChangedNothing
		if second.Result || second.Why != whyFirstStep || second.StepsBefore != nil ||
			len(e.callsOf("escalate")) != 0 || len(readTurnState(e.home).Stuck) != 0 {
			t.Fatalf("the second turn: %+v; %d escalations", second, len(e.callsOf("escalate")))
		}
	})
	// B arrives after the turn was admitted on A and before the brief reads
	// the inbox: the brief carries both, so both are causes (hands review
	// of #299).
	t.Run("a message that arrived before the brief", func(t *testing.T) {
		e := stuckEnv(t)
		b := actionMsg("m2", TaskRef{HubID: "hub-1", ProjectID: "project-1", TaskID: "task-2"})
		b.Seq = msgSeq.Add(1)
		e.host.mu.Lock()
		e.host.inbox = append(e.host.inbox, b)
		e.host.mu.Unlock()
		e.next = func(_ TurnSpec, h *fakeHost) TurnResult {
			h.pending = append(h.pending, PendingMessage{ID: b.ID, Seq: b.Seq, Kind: b.Kind})
			return TurnResult{Outcome: TurnFinished}
		}
		e.tick(t)
		r := e.records(t)[0]
		if !slices.Equal(r.BriefMessages, []string{"m1", "m2"}) || len(r.Causes) != 2 ||
			r.Causes[1].Message != "m2" || r.Causes[1].Unread || r.Causes[1].Subjects[0].Row == "" ||
			r.Acknowledged == nil || len(*r.Acknowledged) != 0 {
			t.Fatalf("%v %+v %v", r.BriefMessages, r.Causes, r.Acknowledged)
		}
		// Section 5.1 decides on the admitted message; the set then takes
		// every message the brief carried whole that is still pending, as
		// since #298, so B, which the turn saw, is in it with its rows.
		if c := r.ChangedNothing; c == nil || !c.Result || c.Why != whyNoStep {
			t.Fatalf("%+v", c)
		}
		if st := readTurnState(e.home); len(st.Stuck) != 1 || len(st.Stuck[0].Messages) != 2 ||
			st.Stuck[0].Messages[1].ID != "m2" || len(st.Stuck[0].Messages[1].Rows) == 0 {
			t.Fatalf("the stuck sets: %+v", st.Stuck)
		}
	})
	t.Run("a step, then an acknowledgement", func(t *testing.T) {
		e := stuckEnv(t)
		turns := 0
		e.next = func(_ TurnSpec, h *fakeHost) TurnResult {
			h.mu.Lock()
			turns++
			if turns == 1 {
				h.steps += 2
			}
			h.mu.Unlock()
			if turns == 2 {
				h.ack("m1")
			}
			return TurnResult{Outcome: TurnFinished}
		}
		for i := 0; i < 100 && len(e.specs) < 2; i++ {
			e.tick(t)
		}
		recs := e.records(t)
		if len(recs) != 2 {
			t.Fatalf("%d turns", len(recs))
		}
		second := recs[1].ChangedNothing
		if second.Result || second.Why != whyAcked || second.StepsBefore == nil || *second.StepsBefore != 2 {
			t.Fatalf("the second turn: %+v", second)
		}
	})
	t.Run("a step, then no step", func(t *testing.T) {
		e := stuckEnv(t)
		steps := []int64{2, 0}
		e.next = func(_ TurnSpec, h *fakeHost) TurnResult {
			h.mu.Lock()
			h.steps += steps[0]
			steps = steps[1:]
			h.mu.Unlock()
			return TurnResult{Outcome: TurnFinished}
		}
		e.ticksTo(t, e.clock.Add(time.Hour))
		recs := e.records(t)
		if len(recs) != 2 {
			t.Fatalf("%d turns", len(recs))
		}
		second := recs[1].ChangedNothing
		if !second.Result || second.Why != whyNoStep || second.StepsBefore == nil || *second.StepsBefore != 2 {
			t.Fatalf("the second turn: %+v", second)
		}
	})
	t.Run("interrupted by a restart", func(t *testing.T) {
		e := newLoopEnv(t)
		st := readTurnState(e.home)
		three := 3
		st.Unacked = &unackedState{Stuck: []string{"m1"}, Messages: []string{"m1"}, Turns: 1,
			Outcomes: []unackedTurn{{Turn: "turn-0", Outcome: TurnFinished, Steps: &three}}}
		st.Running = &TurnRecord{ID: "turn-r", Role: "coordinator", Trigger: "message(s) action.needed m1",
			Causes: []turnCause{{Message: "m1", Kind: "action.needed"}}, Denials: []string{}}
		if err := writeTurnState(e.home, st); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := e.loop.Loop(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		r := e.records(t)[0]
		if r.Outcome != TurnInterrupted || r.ChangedNothing == nil || r.ChangedNothing.Result ||
			r.ChangedNothing.Why != whyNotEnded || len(r.Causes) != 1 || r.ChangedNothing.Steps != nil ||
			r.ChangedNothing.StepsBefore == nil || *r.ChangedNothing.StepsBefore != 3 {
			t.Fatalf("%+v %+v", r, r.ChangedNothing)
		}
		if raw, _ := json.Marshal(r.ChangedNothing); strings.Contains(string(raw), `"steps":`) {
			t.Fatalf("an unknown count is written: %s", raw)
		}
	})
	t.Run("a worker", func(t *testing.T) {
		e := newLoopEnv(t)
		e.give(lifecycleMsg("n1", nil, "A note."))
		e.next = func(_ TurnSpec, h *fakeHost) TurnResult { h.ack("n1"); return TurnResult{Outcome: TurnFinished} }
		e.tick(t)
		r := e.records(t)[0]
		if r.Causes != nil || r.Acknowledged != nil || r.ChangedNothing != nil {
			t.Fatalf("%+v", r)
		}
	})
}

func readMechanics(t *testing.T, home string) []mechanicsEntry {
	t.Helper()
	f, err := os.Open(filepath.Join(home, filepath.FromSlash(MechanicsLogFile)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []mechanicsEntry
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e mechanicsEntry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

// The stuck set's raise and acknowledgement are each logged started, then
// completed, with the set, the escalation and the messages' rows.
func TestMechanicsLogStuckSet(t *testing.T) {
	e := stuckEnv(t)
	e.tick(t)
	got := readMechanics(t, e.home)
	if len(got) != 4 {
		t.Fatalf("%d lines: %+v", len(got), got)
	}
	set := readTurnState(e.home).Stuck[0]
	for i, w := range []struct{ action, phase string }{{"escalate", mechanicsStarted},
		{"escalate", mechanicsCompleted}, {"acknowledge", mechanicsStarted}, {"acknowledge", mechanicsCompleted}} {
		g := got[i]
		if g.Action != w.action || g.Phase != w.phase || g.Set != set.ID || len(g.Messages) != 1 ||
			g.Messages[0].ID != "m1" || len(g.Messages[0].Rows) != 1 {
			t.Errorf("line %d: %+v", i, g)
		}
	}
	if got[0].ID != got[1].ID || got[1].Result != "done" || got[1].Escalation != set.Escalation || set.Escalation == "" ||
		got[1].Key != stuckKey(set.ID) {
		t.Errorf("the raise: %+v", got[1])
	}
	if got[2].ID != got[3].ID || got[3].Acknowledgement != ackStuckSet || got[3].Result != "done" || got[3].Key != "" {
		t.Errorf("the acknowledgement: %+v", got[3])
	}
}

// A confirmed delivery's confirm and acknowledgement are logged as A1.
func TestMechanicsLogDelivery(t *testing.T) {
	e := deliveryEnv(t)
	setScript(t, e, fakeVerify{Exit: 0, Stdout: verdictConfirmed})
	e.tick(t)
	got := readMechanics(t, e.home)
	if len(got) != 4 || got[1].Action != "confirm-delivery" || got[1].Result != "done" ||
		got[1].Key != "aicrew-agent-delivery-"+testAttempt+"-2" || got[1].Attempt != testAttempt ||
		got[3].Action != "acknowledge" || got[3].Acknowledgement != ackDelivery || got[3].Result != "done" || got[3].Key != "" ||
		len(got[3].Messages) != 1 || got[3].Messages[0].ID != "m1" || !slices.Equal(got[3].Messages[0].Rows, []string{"A1"}) {
		t.Fatalf("%+v", got)
	}
}

// A call that was not answered may have committed: it is not a refusal
// (hands review of #299).
func TestAnswerResult(t *testing.T) {
	for _, c := range []struct {
		ans  StepAnswer
		want string
	}{
		{StepAnswer{OK: true, Status: StepDone}, "done"},
		{answerErr(errors.New("connection reset")), "not answered"},
		{answerErr(&Refusal{Code: "not_found"}), "refused: not_found"},
		{StepAnswer{Status: StepRefused, Error: &StepError{Code: "idempotency_conflict"}}, "done already"},
		{StepAnswer{}, "not answered"},
	} {
		if got := answerResult(c.ans); got != c.want {
			t.Errorf("%+v: %q, want %q", c.ans, got, c.want)
		}
	}
}

// A counted turn from a release that did not record its steps gives no
// steps_before, never 0.
func TestNoChangeStepsUnknown(t *testing.T) {
	admitted := []PendingMessage{{ID: "m1"}}
	u := &unackedState{Stuck: []string{"m1"}, Messages: []string{"m1"}, Turns: 1,
		Outcomes: []unackedTurn{{Turn: "old", Outcome: TurnFinished}}}
	r := noChange(u, TurnRecord{Outcome: TurnFinished, Steps: 1}, admitted, admitted, true, true, false)
	if !r.Result || r.Why != whySecond || r.StepsBefore != nil {
		t.Fatalf("%+v", r)
	}
}
