package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/store"
	"github.com/BlackVS/aicrew/internal/toolchain"
)

// fakeHost is the launcher's session as the loop sees it.
type fakeHost struct {
	mu      sync.Mutex
	pending []PendingMessage
	paused  *PauseNote
	// pendingErr is the pending read's error, pendingReads how often it
	// was read.
	pendingErr   error
	pendingReads int
	attempt      *memberAttempt
	role         string
	steps        int64
	calls        []StepCall
	polls        int
	// The brief's sources: the inbox as the member would read it, the
	// board's tasks, and the forge watch's last observations.
	inbox      []inboxMessage
	inboxErr   error
	inboxReads int
	tasks      map[string]TaskDoc
	taskReads  int
	observed   []PullObservation
	// greenHead is the head at which GatesGreenWait answers that the
	// worker waits on the launcher's gates-green, "" for none; onPoll is
	// what a read of the watched pull requests changes.
	greenHead string
	onPoll    func(h *fakeHost)
	// The attempts' handoffs as aicrewd keeps them, the pushes made, and
	// the refusal a push gets.
	handoffs map[string]string
	pushes   int
	pushErr  error
	readErr  error
	// The turns' costs: the reports aicrewd recorded, the error a report
	// gets, the totals it answers and how often it was asked.
	reports     []turnReport
	reportErr   error
	totals      turnTotals
	totalsErr   error
	totalsReads int
	// escalations counts the escalations raised; openEsc are the open
	// ones, which an answer given to the member closes, read a page of
	// escPage at a time (0: one page).
	escalations int
	openEsc     []fakeEsc
	escPage     int
	// paged makes the inbox read return at most its limit, as aicrewd's.
	paged bool
	// The team's open attempts a coordinator's brief reads.
	open    OpenAttempts
	openErr error
	// openHook runs at each read of the open attempts, with its count.
	openReads int
	openHook  func(n int)
	// escKeys are the escalations raised, by key, for aicrewd's replay.
	escKeys map[string]string
	// The holds reported to aicrewd, and the error a report gets.
	holds   []holdReport
	holdErr error
	// refuse is the refusal a step op gets, and members the members op's
	// answer.
	refuse  map[string]*StepError
	members json.RawMessage
	// The team's projects the merge step reads, and the read's error.
	projects    []TeamProject
	projectsErr error
}

func (h *fakeHost) ReportHold(_ context.Context, r holdReport) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.holdErr != nil {
		return h.holdErr
	}
	h.holds = append(h.holds, r)
	return nil
}

func (h *fakeHost) OpenAttempts(context.Context) (OpenAttempts, error) {
	h.mu.Lock()
	h.openReads++
	n, hook := h.openReads, h.openHook
	h.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.open, h.openErr
}

func (h *fakeHost) Projects(context.Context) ([]TeamProject, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.projects, h.projectsErr
}

func (h *fakeHost) ReportTurn(_ context.Context, r turnReport) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.reportErr != nil {
		return h.reportErr
	}
	h.reports = append(h.reports, r)
	return nil
}

func (h *fakeHost) TurnTotals(_ context.Context, attemptID string) (turnTotals, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.totalsReads++
	t := h.totals
	if attemptID == "" {
		t.AttemptUSD = 0
	}
	return t, h.totalsErr
}

func (h *fakeHost) PushHandoff(_ context.Context, attemptID, doc string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pushes++
	if h.pushErr != nil {
		return h.pushErr
	}
	if h.handoffs == nil {
		h.handoffs = map[string]string{}
	}
	h.handoffs[attemptID] = doc
	return nil
}

func (h *fakeHost) ReadHandoff(_ context.Context, attemptID string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.handoffs[attemptID], h.readErr
}

func (h *fakeHost) Inbox(_ context.Context, limit int) ([]inboxMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.inboxReads++
	page := func(out []inboxMessage) []inboxMessage {
		if h.paged && len(out) > limit {
			return out[:limit]
		}
		return out
	}
	if h.inbox == nil && h.inboxErr == nil {
		// Without a given inbox, the pending messages as the read lists them.
		var out []inboxMessage
		for _, p := range h.pending {
			out = append(out, inboxMessage{ID: p.ID, Seq: p.Seq, Kind: p.Kind, AttemptID: p.AttemptID})
		}
		return page(out), nil
	}
	return page(append([]inboxMessage(nil), h.inbox...)), h.inboxErr
}

func (h *fakeHost) ReadTask(_ context.Context, id string) (TaskDoc, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.taskReads++
	if d, ok := h.tasks[id]; ok {
		return d, nil
	}
	return TaskDoc{}, errors.New("the task is not on the board")
}

func (h *fakeHost) Observed() []PullObservation {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]PullObservation(nil), h.observed...)
}

func (h *fakeHost) PendingNow(context.Context) ([]PendingMessage, *PauseNote, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pendingReads++
	if h.pendingErr != nil {
		return nil, nil, h.pendingErr
	}
	return append([]PendingMessage(nil), h.pending...), h.paused, nil
}

// ack is the member acknowledging messages: they leave the pending read.
// The caller holds h.mu or runs within a turn.
func (h *fakeHost) ack(ids ...string) {
	h.pending = slices.DeleteFunc(h.pending, func(m PendingMessage) bool { return slices.Contains(ids, m.ID) })
}

func (h *fakeHost) Status(context.Context) (memberStatus, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var st memberStatus
	st.Session.AgentID, st.Session.TeamID, st.Session.Role = "agent-1", "team-1", h.role
	if h.attempt != nil {
		a := *h.attempt
		st.Attempt = &a
	}
	return st, nil
}

func (h *fakeHost) StepsDone() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.steps
}

func (h *fakeHost) Do(_ context.Context, call StepCall) StepAnswer {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, call)
	if call.Op == "work" && h.attempt != nil {
		h.attempt.Phase = "blocked"
	}
	if e := h.refuse[call.Op]; e != nil {
		if e.Retryable {
			return StepAnswer{Status: StepFailed, Error: e}
		}
		return StepAnswer{Status: StepRefused, Error: e}
	}
	switch call.Op {
	case "ack":
		var in struct {
			IDs []string `json:"ids"`
		}
		_ = json.Unmarshal(call.Body, &in)
		h.ack(in.IDs...)
		h.inbox = slices.DeleteFunc(h.inbox, func(m inboxMessage) bool { return slices.Contains(in.IDs, m.ID) })
	case "members":
		return StepAnswer{OK: true, Status: StepDone, Result: h.members}
	case "escalate":
		// As aicrewd: a key already raised replays its escalation, answered
		// or not, and opens nothing.
		if id, ok := h.escKeys[call.Key]; ok && call.Key != "" {
			return StepAnswer{OK: true, Status: StepDone, Result: json.RawMessage(fmt.Sprintf(`{"id":%q}`, id))}
		}
		h.escalations++
		var in struct {
			Question string `json:"question"`
		}
		_ = json.Unmarshal(call.Body, &in)
		id := fmt.Sprintf("esc-%d", h.escalations)
		if h.escKeys == nil {
			h.escKeys = map[string]string{}
		}
		h.escKeys[call.Key] = id
		h.openEsc = append(h.openEsc, fakeEsc{ID: id, Question: in.Question})
		return StepAnswer{OK: true, Status: StepDone, Result: json.RawMessage(fmt.Sprintf(`{"id":%q}`, id))}
	case "escalations":
		return h.escalationsPage(call.Body)
	}
	return StepAnswer{OK: true, Status: StepDone}
}

// fakeEsc is an open escalation as the member's list shows it.
type fakeEsc struct {
	ID        string    `json:"id"`
	Question  string    `json:"question"`
	Category  string    `json:"category,omitempty"`
	Urgency   string    `json:"urgency,omitempty"`
	CreatedAt time.Time `json:"created_at,omitzero"`
	Task      *TaskRef  `json:"task,omitempty"`
}

// escalationsPage answers as aicrewd's list does: oldest first, a page at a
// time after the escalation the body names, with next only on a full page
// that has more after it.
func (h *fakeHost) escalationsPage(body json.RawMessage) StepAnswer {
	var in struct {
		After string `json:"after"`
	}
	_ = json.Unmarshal(body, &in)
	start := 0
	if in.After != "" {
		start = slices.IndexFunc(h.openEsc, func(e fakeEsc) bool { return e.ID == in.After }) + 1
	}
	page := slices.Clone(h.openEsc[start:])
	next := ""
	if h.escPage > 0 && len(page) > h.escPage {
		page = page[:h.escPage]
		next = page[len(page)-1].ID
	}
	out, _ := json.Marshal(map[string]any{"escalations": append([]fakeEsc{}, page...), "next": next})
	return StepAnswer{OK: true, Status: StepDone, Result: out}
}

func (h *fakeHost) PollPulls(context.Context) {
	h.mu.Lock()
	h.polls++
	onPoll := h.onPoll
	h.mu.Unlock()
	if onPoll != nil {
		onPoll(h)
	}
}

func (h *fakeHost) GatesGreenWait(_, head string, _ time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.greenHead != "" && h.greenHead == head
}

// loopEnv is a turn loop over a fake host, a fake client and a fake clock.
type loopEnv struct {
	home  string
	host  *fakeHost
	loop  *TurnLoop
	clock time.Time
	specs []TurnSpec
	// next is what the fake client's next turn does: its result, and a
	// change to the host (the member's work).
	next func(spec TurnSpec, h *fakeHost) TurnResult
	head string
	// staleHandoff makes the fake member leave its handoff's CURRENT
	// ATTEMPT section as it found it; by default each turn adds a line to
	// its Next, as the member is asked to.
	staleHandoff bool
	// dirty is an uncommitted change in the attempt's worktree.
	dirty bool
	// acks makes each turn acknowledge its messages and a new one arrive
	// in their place, so the count of turns that leave their messages
	// unacknowledged (unacked.go) never slows a test of another rule.
	acks bool
}

// touchHandoff is the member keeping its handoff: a line added to the
// CURRENT ATTEMPT section's Next.
func touchHandoff(home, line string) {
	d, _, ok := readHandoff(home)
	if !ok || !d.HasSection {
		return
	}
	d.Section = strings.Replace(d.Section, "### Next\n", "### Next\n\n- "+line+"\n", 1)
	os.WriteFile(handoffPath(home), []byte(d.render()), 0o600)
}

func newLoopEnv(t *testing.T) *loopEnv {
	t.Helper()
	e := &loopEnv{home: t.TempDir(), host: &fakeHost{role: "worker"}, clock: time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)}
	// A served home is joined: its agent.json is there (readJoinedDoc).
	writeAgentDoc(t, e.home, map[string]any{})
	e.next = func(TurnSpec, *fakeHost) TurnResult {
		return TurnResult{Outcome: TurnFinished, CostUSD: 0.5, Denials: []string{}}
	}
	e.loop = &TurnLoop{Home: e.home, Client: "claude", Host: e.host, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		// No test reaches a real forge: a test of the merge step sets its own.
		Forge: &forge.Client{HTTP: &http.Client{Transport: noForge{}}},
		Now:   func() time.Time { return e.clock },
		Head:  func(context.Context, string) string { return e.head },
		Clean: func(context.Context, string) bool { return !e.dirty },
		Run: func(_ context.Context, spec TurnSpec) TurnResult {
			e.specs = append(e.specs, spec)
			res := e.next(spec, e.host)
			if e.acks {
				e.host.mu.Lock()
				for i := range e.host.pending {
					e.host.pending[i].ID += "+"
					e.host.pending[i].Seq = msgSeq.Add(1)
				}
				e.host.mu.Unlock()
			}
			if !e.staleHandoff {
				touchHandoff(e.home, fmt.Sprintf("turn %d", len(e.specs)))
			}
			return res
		}}
	return e
}

// tick advances the clock past the turn gap and ticks once.
func (e *loopEnv) tick(t *testing.T) {
	t.Helper()
	e.clock = e.clock.Add(turnGap + time.Second)
	e.loop.Tick(context.Background())
}

func (e *loopEnv) records(t *testing.T) []TurnRecord {
	t.Helper()
	f, err := os.Open(filepath.Join(e.home, filepath.FromSlash(TurnLogFile)))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []TurnRecord
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r TurnRecord
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// msgSeq numbers the test messages in the order they are made, as aicrewd
// numbers a team's messages.
var msgSeq atomic.Int64

func msg(id, kind string) PendingMessage {
	return PendingMessage{ID: id, Kind: kind, Seq: msgSeq.Add(1)}
}

// A message gives one turn, a fresh conversation whose prompt is the
// brief; the record's trigger names the messages' kinds and ids, never
// their text. Messages that keep arriving within the turn gap coalesce, and
// nothing pending gives no turn. The next message's turn is another fresh
// conversation.
func TestTurnLoopMessages(t *testing.T) {
	e := newLoopEnv(t)
	e.host.role = "coordinator"
	e.tick(t)
	if len(e.specs) != 0 {
		t.Fatal("a turn with nothing pending")
	}
	e.host.pending = []PendingMessage{msg("m1", "lifecycle"), msg("m2", "message")}
	e.next = func(TurnSpec, *fakeHost) TurnResult {
		e.host.pending = nil // the turn read and acknowledged them
		return TurnResult{Outcome: TurnFinished, CostUSD: 0.5, Summary: "done; the token was ghp_0123456789abcdef"}
	}
	e.tick(t)
	if len(e.specs) != 1 || !strings.HasPrefix(promptBrief(t, e.specs[0].Prompt), "No open attempt.\n") ||
		!strings.Contains(e.specs[0].Prompt, "\n## Why this turn\n\n2 new message(s) in your inbox (1 lifecycle, 1 message; ids m1, m2).\n") {
		t.Fatalf("the first turn: %+v", e.specs)
	}
	first := e.specs[0].Conversation
	e.host.pending = []PendingMessage{msg("m3", "message")}
	e.clock = e.clock.Add(time.Second) // within the gap: coalesced
	e.loop.Tick(context.Background())
	if len(e.specs) != 1 {
		t.Fatal("a second turn within the turn gap")
	}
	e.tick(t)
	if len(e.specs) != 2 || e.specs[1].Conversation == first || e.specs[1].Conversation == "" {
		t.Fatalf("the second turn is not a fresh conversation: %+v", e.specs[1])
	}
	e.host.pending = []PendingMessage{msg("m4", "message")}
	e.clock = e.clock.Add(24 * time.Hour)
	e.tick(t)
	recs := e.records(t)
	if len(recs) != 3 || recs[0].Outcome != TurnFinished || recs[0].Conversation != first || recs[0].Resumed ||
		recs[0].Trigger != "2 new message(s) in your inbox (1 lifecycle, 1 message; ids m1, m2)" ||
		strings.Contains(recs[0].Summary, "ghp_0123456789abcdef") || !strings.Contains(recs[0].Summary, "[redacted]") {
		t.Fatalf("the records: %+v", recs)
	}
	if e.host.polls == 0 {
		t.Error("the loop never watched the pull requests")
	}
}

// No turn while the member or its team is paused.
func TestTurnLoopPaused(t *testing.T) {
	e := newLoopEnv(t)
	e.host.pending = []PendingMessage{msg("m1", "message")}
	e.host.paused = &PauseNote{Reason: "upgrade"}
	e.tick(t)
	if len(e.specs) != 0 {
		t.Fatal("a turn while paused")
	}
	e.host.paused = nil
	e.tick(t)
	if len(e.specs) != 1 {
		t.Fatal("no turn after the resume")
	}
}

// A worker whose attempt is still in work after its turn gets continuation
// turns, each a fresh conversation whose brief says so, up to the limit; a
// submitted attempt gets none.
func TestTurnLoopContinuation(t *testing.T) {
	e := newLoopEnv(t)
	writeAgentDoc(t, e.home, map[string]any{"turns": map[string]any{"max_continuations": 2}})
	e.host.attempt = &memberAttempt{ID: "att-1", State: "running", Phase: "working", Task: TaskRef{TaskID: "task-1"}}
	e.host.pending = []PendingMessage{msg("offer", "lifecycle")}
	commit := 0
	e.next = func(TurnSpec, *fakeHost) TurnResult {
		e.host.pending = nil
		commit++
		e.head = strings.Repeat("a", commit) // each turn commits
		return TurnResult{Outcome: TurnFinished, CostUSD: 0.1}
	}
	for range 5 {
		e.tick(t)
	}
	if len(e.specs) != 3 {
		t.Fatalf("%d turns, want the message's and two continuations", len(e.specs))
	}
	conv := e.specs[0].Conversation
	for i, s := range e.specs[1:] {
		if s.Conversation == conv || !strings.Contains(s.Prompt, "\n## Why this turn\n\na continuation of attempt att-1.\nNo new message: go on with the attempt's work") {
			t.Fatalf("continuation %d: %+v", i, s)
		}
	}
	// A message resets nothing of the limit, but gets its turn.
	e.host.pending = []PendingMessage{msg("review", "lifecycle")}
	e.tick(t)
	if len(e.specs) != 4 {
		t.Fatal("a message got no turn after the continuations were spent")
	}
	// The worker submits: no continuation.
	e.host.attempt = &memberAttempt{ID: "att-2", State: "running", Phase: "working", Task: TaskRef{TaskID: "task-2"}}
	e.host.pending = []PendingMessage{msg("offer-2", "lifecycle")}
	e.next = func(TurnSpec, *fakeHost) TurnResult {
		e.host.pending = nil
		e.host.attempt.Phase = "submitted"
		return TurnResult{Outcome: TurnFinished}
	}
	e.tick(t)
	e.tick(t)
	if len(e.specs) != 5 || e.specs[4].Conversation == conv {
		t.Fatalf("a new attempt's turn: %+v (%d turns)", e.specs[len(e.specs)-1], len(e.specs))
	}
}

// Three turns of an attempt in work with no step and no new commit stall
// it: the loop blocks it through the work step and gives it no more
// continuation turns; a message gives a turn again.
func TestTurnLoopStall(t *testing.T) {
	e := newLoopEnv(t)
	e.host.attempt = &memberAttempt{ID: "att-1", State: "running", Phase: "working", Task: TaskRef{TaskID: "task-1"}}
	e.host.pending = []PendingMessage{msg("offer", "lifecycle")}
	e.head = "c1"
	e.next = func(TurnSpec, *fakeHost) TurnResult {
		e.host.pending = nil
		return TurnResult{Outcome: TurnFinished}
	}
	for range 6 {
		e.tick(t)
	}
	if len(e.specs) != 3 || len(e.host.calls) != 1 {
		t.Fatalf("%d turns and %d steps, want 3 turns and one block", len(e.specs), len(e.host.calls))
	}
	var body struct{ Intent, Detail string }
	c := e.host.calls[0]
	if json.Unmarshal(c.Body, &body) != nil || c.Op != "work" || c.AttemptID != "att-1" || c.TaskID != "task-1" ||
		body.Intent != "block" || !strings.Contains(body.Detail, "stalled") {
		t.Fatalf("the stall's step: %+v %s", c, c.Body)
	}
	// A step in a turn is progress.
	e2 := newLoopEnv(t)
	e2.host.attempt = &memberAttempt{ID: "att-1", State: "running", Phase: "working", Task: TaskRef{TaskID: "task-1"}}
	e2.host.pending = []PendingMessage{msg("offer", "lifecycle")}
	e2.next = func(TurnSpec, *fakeHost) TurnResult {
		e2.host.pending = nil
		e2.host.steps++
		return TurnResult{Outcome: TurnFinished}
	}
	for range 5 {
		e2.tick(t)
	}
	if len(e2.host.calls) != 0 || len(e2.specs) != 5 {
		t.Fatalf("a worker that steps each turn stalled: %d turns, %d blocks", len(e2.specs), len(e2.host.calls))
	}
}

// A worker that pushed its head, opened the pull request and asked for the
// external review waits on the gates: no continuation turn and no stall
// while the review is requested or in progress or the checks are pending,
// however many ticks pass and however many messages without progress come
// (each still gets its turn at once). The continuation comes back once the
// gates moved. A worker with work left (an unpushed commit, a blocking
// review, a failed check) keeps its continuations and stalls as before.
func TestTurnLoopWaitsOnGates(t *testing.T) {
	waiting := PullObservation{Host: "git.example.test", Repository: "crew/p", Number: 4, State: forge.PullOpen,
		HeadCommit: "h1", Labels: []string{"review-this"}, Checks: forge.ChecksPending}
	open := func(e *loopEnv, o PullObservation) {
		e.host.attempt = &memberAttempt{ID: "att-1", State: "running", Phase: "working", Task: TaskRef{TaskID: "task-1"}}
		e.host.pending = []PendingMessage{msg("offer", "lifecycle")}
		e.next = func(TurnSpec, *fakeHost) TurnResult {
			// The turn commits, pushes, opens the pull request and labels it.
			e.host.pending, e.head, e.host.observed = nil, "h1", []PullObservation{o}
			return TurnResult{Outcome: TurnFinished}
		}
		e.tick(t)
		e.next = func(TurnSpec, *fakeHost) TurnResult {
			e.host.pending = nil
			return TurnResult{Outcome: TurnFinished}
		}
	}

	e := newLoopEnv(t)
	open(e, waiting)
	for range 8 {
		e.tick(t)
	}
	if len(e.specs) != 1 || len(e.host.calls) != 0 {
		t.Fatalf("a waiting worker got %d turns and %d blocks, want its one turn", len(e.specs), len(e.host.calls))
	}
	for i := range stallTurns + 1 {
		e.host.pending = []PendingMessage{msg(fmt.Sprintf("m%d", i), "message")}
		e.tick(t)
	}
	if len(e.specs) != stallTurns+2 || len(e.host.calls) != 0 {
		t.Fatalf("messages while waiting: %d turns and %d blocks", len(e.specs), len(e.host.calls))
	}
	st := readTurnState(e.home)
	if a := st.Attempts["att-1"]; a == nil || a.Continuations != 0 || a.NoProgress != 0 || a.Stalled {
		t.Fatalf("the waiting attempt's state: %+v", a)
	}
	// hands moves on: the review in progress, then READY with CI green.
	e.host.observed[0].Labels = []string{"hands-reviewing"}
	e.tick(t)
	if len(e.specs) != stallTurns+2 {
		t.Fatal("a continuation while the review is in progress")
	}
	e.host.observed[0].Labels, e.host.observed[0].Checks = []string{"hands-reviewed"}, forge.ChecksSuccess
	e.host.observed[0].Review = &ObservedReview{AtHead: true, Verdict: verdictReady}
	e.tick(t)
	if len(e.specs) != stallTurns+3 || !strings.Contains(e.specs[len(e.specs)-1].Prompt, "a continuation of attempt att-1") {
		t.Fatalf("no continuation once the gates moved: %d turns", len(e.specs))
	}

	for _, c := range []struct {
		name string
		o    func(PullObservation) PullObservation
		// dirty leaves an uncommitted change at the pull request's head.
		dirty bool
	}{
		{"an unpushed commit", func(o PullObservation) PullObservation { o.HeadCommit = "h0"; return o }, false},
		{"a blocking review", func(o PullObservation) PullObservation {
			o.Labels = []string{"hands-reviewed"}
			o.Review = &ObservedReview{AtHead: true, Verdict: "RETURN_TO_IMPLEMENTATION", Blocker: true}
			return o
		}, false},
		{"a failed check", func(o PullObservation) PullObservation { o.Checks = forge.ChecksFailure; return o }, false},
		{"a closed pull request", func(o PullObservation) PullObservation { o.State = forge.PullClosed; return o }, false},
		{"uncommitted work at the head", func(o PullObservation) PullObservation { return o }, true},
	} {
		e := newLoopEnv(t)
		e.dirty = c.dirty
		open(e, c.o(waiting))
		for range 6 {
			e.tick(t)
		}
		if len(e.specs) != 1+stallTurns || len(e.host.calls) != 1 {
			t.Errorf("%s: %d turns and %d blocks, want the continuations and the stall as before", c.name,
				len(e.specs), len(e.host.calls))
		}
	}
}

// worktreeClean sees every uncommitted change to a tracked file (an edit,
// a staged file, a deletion, a rename) and no untracked file, such as the
// pull request's text and the review the guidance has a worker post from
// files in its worktree (01a20b66-0f78); a worktree it cannot read is not
// clean.
func TestWorktreeClean(t *testing.T) {
	ctx := context.Background()
	wt := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(wt, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(t, wt, "init", "-q", "-b", "work")
	write("a.txt", "a\n")
	git(t, wt, "add", "a.txt")
	git(t, wt, "commit", "-q", "-m", "work")
	if !worktreeClean(ctx, wt) {
		t.Fatal("a committed worktree is not clean")
	}
	write("pr-body.md", "The change.\n")
	write("review.md", "VERDICT\nREADY_FOR_HUMAN_MERGE\n")
	if !worktreeClean(ctx, wt) {
		t.Fatal("untracked body files are a change")
	}
	for _, c := range []struct {
		name   string
		change func()
		undo   func()
	}{
		{"a tracked edit", func() { write("a.txt", "edited\n") }, func() { git(t, wt, "checkout", "--", "a.txt") }},
		{"a staged new file", func() { git(t, wt, "add", "review.md") }, func() { git(t, wt, "rm", "-q", "--cached", "review.md") }},
		{"a deleted tracked file", func() {
			if err := os.Remove(filepath.Join(wt, "a.txt")); err != nil {
				t.Fatal(err)
			}
		}, func() { git(t, wt, "checkout", "--", "a.txt") }},
		{"a staged rename", func() { git(t, wt, "mv", "a.txt", "c.txt") }, func() { git(t, wt, "mv", "c.txt", "a.txt") }},
	} {
		c.change()
		if worktreeClean(ctx, wt) {
			t.Errorf("%s is clean", c.name)
		}
		c.undo()
		if !worktreeClean(ctx, wt) {
			t.Fatalf("after %s was undone, the worktree is not clean", c.name)
		}
	}
	if worktreeClean(ctx, filepath.Join(wt, "missing")) {
		t.Fatal("a missing worktree is clean")
	}
}

// Through the turn loop with the launcher's own worktreeClean over a real
// worktree (01a20b66-0f78): a worker that wrote its pull request's text and
// its review into files in its worktree, as the guidance has it do, waits on
// the external review in progress and on the launcher's gates-green submit;
// one with a change to a tracked file keeps its continuations and stalls as
// before.
func TestTurnLoopWaitsWithTheGuidancesBodyFiles(t *testing.T) {
	waiting := PullObservation{Host: "git.example.test", Repository: "crew/p", Number: 4, State: forge.PullOpen,
		HeadCommit: "h1", Labels: []string{"review-this"}, Checks: forge.ChecksPending}
	reviewed := PullObservation{Host: "git.example.test", Repository: "crew/p", Number: 4, State: forge.PullOpen,
		HeadCommit: "h1", Labels: []string{"hands-reviewed"}, Checks: forge.ChecksSuccess,
		Review: &ObservedReview{AtHead: true, Verdict: verdictReady}}
	// start runs the worker's turn that committed, pushed and posted, with
	// change applied to the attempt's worktree after it.
	start := func(o PullObservation, green bool, change func(wt string)) *loopEnv {
		e := newLoopEnv(t)
		e.loop.Clean = worktreeClean
		wt := filepath.Join(e.home, "worktrees", "att-1")
		if err := os.MkdirAll(wt, 0o755); err != nil {
			t.Fatal(err)
		}
		git(t, wt, "init", "-q", "-b", "work")
		if err := os.WriteFile(filepath.Join(wt, "a.txt"), []byte("a\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		git(t, wt, "add", "a.txt")
		git(t, wt, "commit", "-q", "-m", "work")
		e.host.attempt = &memberAttempt{ID: "att-1", State: "running", Phase: "working", Task: TaskRef{TaskID: "task-1"}}
		e.host.pending = []PendingMessage{msg("offer", "lifecycle")}
		e.next = func(TurnSpec, *fakeHost) TurnResult {
			e.host.pending, e.head, e.host.observed = nil, "h1", []PullObservation{o}
			for _, f := range []string{"pr-body.md", "review.md"} {
				if err := os.WriteFile(filepath.Join(wt, f), []byte("text\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if change != nil {
				change(wt)
			}
			if green {
				e.host.mu.Lock()
				e.host.greenHead = "h1"
				e.host.mu.Unlock()
			}
			return TurnResult{Outcome: TurnFinished}
		}
		e.tick(t)
		e.next = func(TurnSpec, *fakeHost) TurnResult {
			e.host.pending = nil
			return TurnResult{Outcome: TurnFinished}
		}
		return e
	}
	edit := func(wt string) {
		if err := os.WriteFile(filepath.Join(wt, "a.txt"), []byte("edited\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name          string
		o             PullObservation
		green         bool
		change        func(wt string)
		turns, blocks int
	}{
		{"the body files, the external review in progress", waiting, false, nil, 1, 0},
		{"the body files, the launcher to submit", reviewed, true, nil, 1, 0},
		{"a tracked edit, the external review in progress", waiting, false, edit, 1 + stallTurns, 1},
		{"a tracked edit, the launcher to submit", reviewed, true, edit, 1 + stallTurns, 1},
	} {
		e := start(c.o, c.green, c.change)
		for range 8 {
			e.tick(t)
		}
		if len(e.specs) != c.turns || len(e.host.calls) != c.blocks {
			t.Errorf("%s: %d turns and %d blocks, want %d and %d", c.name, len(e.specs), len(e.host.calls), c.turns,
				c.blocks)
		}
	}
}

// Each outcome holds the member as 1.6 and 3.4 say: a provider limit until
// its reset, a login failure for an hour and then longer, a failure for a
// minute; a finished or stopped turn holds nothing.
func TestTurnLoopOutcomes(t *testing.T) {
	for _, c := range []struct {
		res  TurnResult
		hold time.Duration
	}{
		{TurnResult{Outcome: TurnFinished}, 0},
		{TurnResult{Outcome: TurnStopped}, 0},
		{TurnResult{Outcome: TurnLimitReached, LimitKind: "budget"}, 0},
		{TurnResult{Outcome: TurnLimitReached, LimitKind: "provider"}, time.Hour},
		{TurnResult{Outcome: TurnNeedsLogin}, time.Hour},
		{TurnResult{Outcome: TurnFailed}, time.Minute},
	} {
		e := newLoopEnv(t)
		e.host.pending = []PendingMessage{msg("m1", "message")}
		e.next = func(TurnSpec, *fakeHost) TurnResult { return c.res }
		e.tick(t)
		st := readTurnState(e.home)
		if got := st.HoldUntil.Sub(e.clock); (c.hold == 0 && !st.HoldUntil.IsZero()) || (c.hold != 0 && got != c.hold) {
			t.Errorf("%s/%s: held for %s, want %s", c.res.Outcome, c.res.LimitKind, got, c.hold)
		}
		if recs := e.records(t); len(recs) != 1 || recs[0].Outcome != c.res.Outcome {
			t.Errorf("%s: records %+v", c.res.Outcome, recs)
		}
	}
	// A provider limit with its reset time holds until then; a second login
	// failure doubles the hold.
	e := newLoopEnv(t)
	e.host.pending = []PendingMessage{msg("m1", "message")}
	reset := e.clock.Add(3 * time.Hour)
	e.next = func(TurnSpec, *fakeHost) TurnResult {
		return TurnResult{Outcome: TurnLimitReached, LimitKind: "provider", ResetAt: reset}
	}
	e.tick(t)
	if st := readTurnState(e.home); !st.HoldUntil.Equal(reset) {
		t.Fatalf("held until %s, want the reset %s", st.HoldUntil, reset)
	}
	e.tick(t)
	if len(e.specs) != 1 {
		t.Fatal("a turn before the reset")
	}
	e.clock = reset
	e.next = func(TurnSpec, *fakeHost) TurnResult { return TurnResult{Outcome: TurnNeedsLogin} }
	e.tick(t)
	e.clock = e.clock.Add(time.Hour)
	e.tick(t)
	if st := readTurnState(e.home); st.HoldUntil.Sub(e.clock) != 2*time.Hour || len(e.specs) != 3 {
		t.Fatalf("a second login failure: held until %s (%d turns)", st.HoldUntil, len(e.specs))
	}
}

// A spent daily budget gives no turn until the next day; a spent attempt
// budget none for that attempt.
func TestTurnLoopBudgets(t *testing.T) {
	e := newLoopEnv(t)
	e.acks = true
	writeAgentDoc(t, e.home, map[string]any{"turns": map[string]any{"daily_budget_usd": 1, "attempt_budget_usd": 100}})
	e.host.pending = []PendingMessage{msg("m1", "message")}
	e.next = func(TurnSpec, *fakeHost) TurnResult { return TurnResult{Outcome: TurnFinished, CostUSD: 0.6} }
	for range 4 {
		e.tick(t)
	}
	if len(e.specs) != 2 {
		t.Fatalf("%d turns within a $1 day at $0.60 a turn", len(e.specs))
	}
	if st := readTurnState(e.home); !st.HoldUntil.Equal(nextDay(e.clock)) {
		t.Fatalf("held until %s, want the next day", st.HoldUntil)
	}
	e.clock = nextDay(e.clock)
	e.tick(t)
	if len(e.specs) != 3 {
		t.Fatal("no turn on the next day")
	}

	e = newLoopEnv(t)
	e.acks = true
	writeAgentDoc(t, e.home, map[string]any{"turns": map[string]any{"attempt_budget_usd": 1}})
	e.host.attempt = &memberAttempt{ID: "att-1", State: "running", Phase: "submitted", Task: TaskRef{TaskID: "task-1"}}
	e.host.pending = []PendingMessage{msg("m1", "message")}
	e.next = func(TurnSpec, *fakeHost) TurnResult { return TurnResult{Outcome: TurnFinished, CostUSD: 1.5} }
	e.tick(t)
	e.tick(t)
	if len(e.specs) != 1 || !strings.Contains(readTurnState(e.home).Hold, "att-1") {
		t.Fatalf("an attempt over its budget: %d turns, hold %q", len(e.specs), readTurnState(e.home).Hold)
	}
}

// A turn left running by an earlier loop is recorded as interrupted when the
// loop starts again.
func TestTurnLoopInterrupted(t *testing.T) {
	e := newLoopEnv(t)
	st := readTurnState(e.home)
	st.Running = &TurnRecord{ID: "turn-1", Trigger: "1 new message(s)", StartedAt: e.clock, Denials: []string{}}
	if err := writeTurnState(e.home, st); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = e.loop.Loop(ctx)
	recs := e.records(t)
	if len(recs) != 1 || recs[0].ID != "turn-1" || recs[0].Outcome != TurnInterrupted || readTurnState(e.home).Running != nil {
		t.Fatalf("records %+v", recs)
	}
}

// The turn record names the messages the brief carried, which aicrewd
// counted delivered, and marks a turn that did not finish as having carried
// them without acting: before the brief is handed over, so a turn found
// running at a restart names them too. A continuation carries none.
func TestTurnLoopBriefMessages(t *testing.T) {
	for _, outcome := range []string{TurnFinished, TurnFailed, TurnNeedsLogin, TurnLimitReached, TurnStopped} {
		e := newLoopEnv(t)
		e.host.pending = []PendingMessage{msg("m1", "message"), msg("m2", "lifecycle")}
		e.host.inbox = []inboxMessage{{ID: "m1", Seq: 1, Kind: "message"}, {ID: "m2", Seq: 2, Kind: "lifecycle"}}
		var running []string
		e.next = func(TurnSpec, *fakeHost) TurnResult {
			if r := readTurnState(e.home).Running; r != nil {
				running = r.BriefMessages
			}
			return TurnResult{Outcome: outcome, Denials: []string{}}
		}
		e.tick(t)
		recs := e.records(t)
		if len(recs) != 1 || !slices.Equal(recs[0].BriefMessages, []string{"m1", "m2"}) ||
			recs[0].BriefUnacted != (outcome != TurnFinished) || !slices.Equal(running, []string{"m1", "m2"}) {
			t.Fatalf("%s: records %+v, running turn's messages %v", outcome, recs, running)
		}
	}

	e := newLoopEnv(t)
	st := readTurnState(e.home)
	st.Running = &TurnRecord{ID: "turn-1", Trigger: "1 new message(s)", StartedAt: e.clock, Denials: []string{},
		BriefMessages: []string{"m1"}}
	if err := writeTurnState(e.home, st); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = e.loop.Loop(ctx)
	if recs := e.records(t); len(recs) != 1 || recs[0].Outcome != TurnInterrupted || !recs[0].BriefUnacted ||
		!slices.Equal(recs[0].BriefMessages, []string{"m1"}) {
		t.Fatalf("the interrupted turn: %+v", recs)
	}

	// A continuation does not read the inbox, though messages wait there.
	e = newLoopEnv(t)
	e.host.attempt = &memberAttempt{ID: "att-1", State: "running", Phase: "working", Task: TaskRef{TaskID: "task-1"}}
	e.host.pending = []PendingMessage{msg("m1", "lifecycle")}
	e.host.inbox = []inboxMessage{{ID: "m1", Seq: 1, Kind: "lifecycle"}}
	e.next = func(TurnSpec, *fakeHost) TurnResult {
		e.host.pending = nil
		e.head += "a"
		return TurnResult{Outcome: TurnFinished, Denials: []string{}}
	}
	e.tick(t)
	e.tick(t)
	recs := e.records(t)
	if len(recs) != 2 || recs[0].Trigger == recs[1].Trigger || recs[1].BriefMessages != nil || recs[1].BriefUnacted {
		t.Fatalf("a continuation's record: %+v", recs)
	}
}

// The limits come from agent.json's turns object, with the design's
// defaults for what it leaves out or names out of range.
func TestReadTurnLimits(t *testing.T) {
	home := t.TempDir()
	if _, err := ReadTurnLimits(home); !errors.Is(err, errAgentDocMissing) {
		t.Fatalf("a missing agent.json: %v, want an error and never the defaults", err)
	}
	writeAgentDoc(t, home, map[string]any{})
	if l := must(ReadTurnLimits(home)); l.TurnTimeout != 30*time.Minute || l.TurnBudgetUSD != 2 || l.AttemptBudgetUSD != 20 ||
		l.DailyBudgetUSD != 50 || l.MaxContinuations != 20 || l.Model != "" {
		t.Fatalf("defaults: %+v", l)
	}
	writeAgentDoc(t, home, map[string]any{"turns": map[string]any{"turn_timeout": "45m", "turn_budget_usd": 1.5,
		"max_continuations": 0, "model": "claude-sonnet-5-5", "daily_budget_usd": -1}})
	if l := must(ReadTurnLimits(home)); l.TurnTimeout != 45*time.Minute || l.TurnBudgetUSD != 1.5 || l.MaxContinuations != 0 ||
		l.Model != "claude-sonnet-5-5" || l.DailyBudgetUSD != 50 {
		t.Fatalf("set: %+v", l)
	}
	writeAgentDoc(t, home, map[string]any{"turns": map[string]any{"turn_timeout": "1s", "model": "--dangerously"}})
	if l := must(ReadTurnLimits(home)); l.TurnTimeout != 30*time.Minute || l.Model != "" {
		t.Fatalf("out of range: %+v", l)
	}
}

// A turn that opens an attempt (a claim, an accepted offer) is the
// attempt's first turn: its record names the attempt and its cost is the
// attempt's.
func TestTurnLoopAttemptOpenedInATurn(t *testing.T) {
	e := newLoopEnv(t)
	writeAgentDoc(t, e.home, map[string]any{"turns": map[string]any{"attempt_budget_usd": 1}})
	e.host.role = "independent"
	e.host.pending = []PendingMessage{msg("m1", "message")}
	e.next = func(TurnSpec, *fakeHost) TurnResult {
		e.host.pending = nil
		e.host.attempt = &memberAttempt{ID: "att-9", State: "running", Phase: "working", Task: TaskRef{TaskID: "task-9"}}
		e.host.steps++ // the claim
		return TurnResult{Outcome: TurnFinished, CostUSD: 0.4}
	}
	e.tick(t)
	e.next = func(TurnSpec, *fakeHost) TurnResult { return TurnResult{Outcome: TurnFinished, CostUSD: 0.7} }
	e.tick(t)
	if len(e.specs) != 2 || e.specs[1].Conversation == e.specs[0].Conversation {
		t.Fatalf("the continuation is not a fresh conversation: %+v", e.specs)
	}
	recs := e.records(t)
	if recs[0].AttemptID != "att-9" || recs[0].Task == nil || recs[0].Task.TaskID != "task-9" {
		t.Fatalf("the claiming turn's record: %+v", recs[0])
	}
	st := readTurnState(e.home)
	if a := st.Attempts["att-9"]; a == nil || a.CostUSD != 1.1 {
		t.Fatalf("the attempt's state: %+v", st.Attempts["att-9"])
	}
	e.tick(t)
	if len(e.specs) != 2 {
		t.Fatal("a turn after the attempt's budget was spent")
	}
}

// Only a step that ran counts as progress: a request the channel refuses
// before anything is recorded does not, and a committed step does.
func TestStepsDoneCountsStepsThatRan(t *testing.T) {
	s := setupStepsWith(t, crewOptions{role: store.RoleIndependent, steps: true, shortHome: true})
	srv := s.serve(t)
	var answers []byte
	for _, c := range []StepCall{
		{Op: "work", AttemptID: "01a12ff0-5afa-7000-95ab-3277b0539633", Body: []byte(`{"intent":"block","detail":"x"}`)},
		{Op: "review"},
		{Op: "fly"},
	} {
		if ans := s.call(t, &answers, c); ans.OK {
			t.Fatalf("%s was not refused: %+v", c.Op, ans)
		}
	}
	if n := srv.StepsDone(); n != 0 {
		t.Fatalf("refused requests counted %d steps", n)
	}
	body, _ := json.Marshal(s.claimBody())
	if ans := s.call(t, &answers, StepCall{Op: "claim", Body: body}); !ans.OK {
		t.Fatalf("the claim: %+v", ans)
	}
	if n := srv.StepsDone(); n != 1 {
		t.Fatalf("a committed claim counted %d steps", n)
	}
}

// A coordinator's turn runs under the coordinator's per-turn settings, and
// any other member's under the common ones (pilot finding #15). A home not
// rejoined since the upgrade, without the coordinator's file, falls back to
// the common one rather than pass a missing file.
func TestTurnLoopSettingsByRole(t *testing.T) {
	for role, want := range map[string]string{"coordinator": CoordinatorTurnSettingsFile, "worker": TurnSettingsFile,
		"independent": TurnSettingsFile, "coordinator without its file": TurnSettingsFile} {
		e := newLoopEnv(t)
		e.host.role, _, _ = strings.Cut(role, " ")
		if role == "coordinator" {
			os.MkdirAll(filepath.Join(e.home, ".claude"), 0o700)
			os.WriteFile(filepath.Join(e.home, filepath.FromSlash(CoordinatorTurnSettingsFile)), []byte("{}"), 0o600)
		}
		e.host.pending = []PendingMessage{msg("m1", "lifecycle")}
		e.tick(t)
		if len(e.specs) != 1 || e.specs[0].Settings != want {
			t.Errorf("%s: %d turns, settings %+v", role, len(e.specs), e.specs)
		}
		if args := ClaudeTurnArgs(e.specs[0]); !slices.Contains(args, want) {
			t.Errorf("%s: the turn's arguments %q", role, args)
		}
	}
}

// A worker whose team selects a toolchain for a project runs its turn under
// the common rules and the toolchain's, which the loop writes from the team
// record (pilot finding #18). A coordinator, and an independent reviewer,
// keep their own files; a worker whose team selects none, or only names
// this build does not know, keeps the common one.
func TestTurnLoopWorkerToolchain(t *testing.T) {
	record := func(t *testing.T, home string, chains ...string) {
		t.Helper()
		rec := TeamRecord{}
		for i, c := range chains {
			rec.Projects = append(rec.Projects, TeamProject{HubID: "hub-a", ProjectID: fmt.Sprintf("p%d", i), Toolchain: c})
		}
		if err := SaveTeam(home, rec); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name, role string
		chains     []string
		want       string
	}{
		{"dev-go", "worker", []string{"dev-go", "", "dev-go"}, WorkerToolchainSettingsFile},
		{"none selected", "worker", []string{""}, TurnSettingsFile},
		{"no record", "worker", nil, TurnSettingsFile},
		{"unknown", "worker", []string{"dev-cobol"}, TurnSettingsFile},
		{"coordinator", "coordinator", []string{"dev-go"}, CoordinatorTurnSettingsFile},
		{"independent", "independent", []string{"dev-go"}, TurnSettingsFile},
	}
	for _, c := range cases {
		e := newLoopEnv(t)
		e.host.role = c.role
		os.MkdirAll(filepath.Join(e.home, ".claude"), 0o700)
		os.WriteFile(filepath.Join(e.home, filepath.FromSlash(CoordinatorTurnSettingsFile)), []byte("{}"), 0o600)
		if c.chains != nil {
			record(t, e.home, c.chains...)
		}
		e.host.pending = []PendingMessage{msg("m1", "lifecycle")}
		e.tick(t)
		if len(e.specs) != 1 || e.specs[0].Settings != c.want {
			t.Errorf("%s: %d turns, settings %+v", c.name, len(e.specs), e.specs)
			continue
		}
		raw, err := os.ReadFile(filepath.Join(e.home, filepath.FromSlash(WorkerToolchainSettingsFile)))
		if c.want != WorkerToolchainSettingsFile {
			if err == nil {
				t.Errorf("%s: the worker's toolchain file was written", c.name)
			}
			continue
		}
		var doc struct {
			Permissions struct{ Allow, Deny []string }
		}
		if err != nil || json.Unmarshal(raw, &doc) != nil {
			t.Fatalf("%s: %v %s", c.name, err, raw)
		}
		common := turnAllow(e.home, false)
		if !slices.Equal(doc.Permissions.Allow[:len(common)], common) ||
			!slices.Equal(doc.Permissions.Allow[len(common):], toolchain.Rules("dev-go")) {
			t.Errorf("%s: allow %q", c.name, doc.Permissions.Allow)
		}
		var common2 struct {
			Permissions struct{ Deny []string }
		}
		_ = json.Unmarshal([]byte(turnSettings(e.home, false)), &common2)
		if !slices.Equal(doc.Permissions.Deny, common2.Permissions.Deny) || len(doc.Permissions.Deny) == 0 {
			t.Errorf("%s: deny %q", c.name, doc.Permissions.Deny)
		}
	}
	// A selection cleared since the last turn removes the worker's file.
	e := newLoopEnv(t)
	e.host.role = "worker"
	record(t, e.home, "dev-go")
	e.host.pending = []PendingMessage{msg("m1", "lifecycle")}
	e.tick(t)
	record(t, e.home, "")
	e.clock = e.clock.Add(time.Hour)
	e.host.pending = []PendingMessage{msg("m2", "lifecycle")}
	e.tick(t)
	if _, err := os.Stat(filepath.Join(e.home, filepath.FromSlash(WorkerToolchainSettingsFile))); len(e.specs) != 2 ||
		e.specs[1].Settings != TurnSettingsFile || err == nil {
		t.Errorf("after a clear: %+v, the file %v", e.specs, err)
	}
	// The coordinator's and the common files never carry a toolchain.
	home := t.TempDir()
	for _, coordinator := range []bool{false, true} {
		if s := turnSettings(home, coordinator); strings.Contains(s, "go test") {
			t.Errorf("coordinator %v: %s", coordinator, s)
		}
	}
}

// A Claude Code turn's total_cost_usd is its conversation's total, which is
// the turn's own since every turn is a fresh conversation (DESIGN-TURNS,
// 2.1 and T1): the record and the attempt's spend take it, or the price
// list's cost when it priced the turn.
func TestTurnLoopTurnOwnCost(t *testing.T) {
	e := newLoopEnv(t)
	writeAgentDoc(t, e.home, map[string]any{"turns": map[string]any{"attempt_budget_usd": 100}})
	e.host.attempt = &memberAttempt{ID: "att-1", State: "running", Phase: "working", Task: TaskRef{TaskID: "task-1"}}
	e.host.pending = []PendingMessage{msg("m1", "message")}
	results := []TurnResult{
		{Outcome: TurnFinished, CostSource: CostClientTotal, ClientTotalUSD: 1.2, Models: []string{"m"}},
		{Outcome: TurnFinished, CostSource: CostClientTotal, ClientTotalUSD: 1.36, Models: []string{"m"}},
		{Outcome: TurnFinished, CostSource: CostPriceList, CostUSD: 0.13, ClientTotalUSD: 0.13,
			Models: []string{"claude-opus-5-5"}},
	}
	e.next = func(TurnSpec, *fakeHost) TurnResult {
		e.host.pending = nil
		e.host.steps++ // progress, so no stall
		r := results[0]
		results = results[1:]
		return r
	}
	for range 3 {
		e.tick(t)
	}
	if len(e.specs) != 3 {
		t.Fatalf("three turns: %+v", e.specs)
	}
	recs := e.records(t)
	want := []struct {
		cost   float64
		source string
		model  string
	}{{1.2, CostClientTotal, "m"}, {1.36, CostClientTotal, "m"}, {0.13, CostPriceList, "claude-opus-5-5"}}
	for i, w := range want {
		r := recs[i]
		if r.CostUSD != w.cost || r.CostSource != w.source || r.Model != w.model || r.Role != "worker" {
			t.Errorf("turn %d: cost %v from %q, model %q, role %q; want %v from %q", i+1, r.CostUSD, r.CostSource,
				r.Model, r.Role, w.cost, w.source)
		}
	}
	if recs[1].ClientTotalUSD != 1.36 || recs[2].PriceList != PriceListVersion || recs[1].PriceList != "" {
		t.Errorf("the running total and the price list are recorded as such: %+v %+v", recs[1], recs[2])
	}
	st := readTurnState(e.home)
	if a := st.Attempts["att-1"]; a == nil || math.Abs(a.CostUSD-2.69) > 1e-9 {
		t.Fatalf("the attempt spent %+v, want the sum of the turns' own costs, 2.69", st.Attempts["att-1"])
	}
	if day := st.Days[dayOf(e.clock)]; math.Abs(day-2.69) > 1e-9 {
		t.Fatalf("the day spent %v, want 2.69", day)
	}
}

// Two turns more than an hour apart are two fresh conversations: no turn
// resumes, so a hold rewrites no conversation's cache (DESIGN-TURNS, T1);
// the client gets --session-id with the turn's own ID and never --resume.
func TestTurnLoopFreshAfterHold(t *testing.T) {
	e := newLoopEnv(t)
	e.host.attempt = &memberAttempt{ID: "att-1", State: "running", Phase: "working", Task: TaskRef{TaskID: "task-1"}}
	e.host.pending = []PendingMessage{msg("m1", "message")}
	e.next = func(TurnSpec, *fakeHost) TurnResult {
		e.host.pending = nil
		e.host.steps++
		return TurnResult{Outcome: TurnFinished}
	}
	e.tick(t)
	e.clock = e.clock.Add(90 * time.Minute)
	e.host.pending = []PendingMessage{msg("m2", "message")}
	e.tick(t)
	if len(e.specs) != 2 || e.specs[0].Conversation == e.specs[1].Conversation {
		t.Fatalf("two turns, two conversations: %+v", e.specs)
	}
	for i, s := range e.specs {
		args := ClaudeTurnArgs(s)
		if slices.Contains(args, "--resume") || !slices.Contains(args, "--session-id") || !slices.Contains(args, s.Conversation) {
			t.Errorf("turn %d: %q", i+1, args)
		}
	}
	for i, r := range e.records(t) {
		if r.Resumed || r.Conversation != e.specs[i].Conversation {
			t.Errorf("record %d: %+v", i+1, r)
		}
	}
	if st := readTurnState(e.home); st.Attempts["att-1"] == nil || st.Attempts["att-1"].Continuations != 0 {
		t.Errorf("the state: %+v", st.Attempts["att-1"])
	}
}

// The brief in the prompt, in the design's order (DESIGN-TURNS section 3):
// the attempt's state as the status gives it on the first line; who and
// where; the frozen task, snapshotted from the board at the attempt's first
// turn and the same afterwards, with its revision and read time; what
// started the turn, with the messages' content redacted and bounded; the
// pull requests as last observed; where to fetch more.
func TestTurnLoopBrief(t *testing.T) {
	e := newLoopEnv(t)
	e.host.attempt = &memberAttempt{ID: "att-1", State: "running", Phase: "working",
		Task: TaskRef{HubID: "hub-a", ProjectID: "proj", TaskID: "task-1"}, Branch: "feat/x", BaseCommit: "base123",
		Process:    &ProcessPin{Repository: "https://forge.example/p/process", Commit: "pin456", Manifest: "process.json"},
		Repository: &attemptRepository{URL: "https://forge.example/p/repo", DefaultBranch: "main"}}
	e.host.tasks = map[string]TaskDoc{"task-1": {Revision: 7, Fields: map[string]json.RawMessage{
		"title": json.RawMessage(`"Fix the widget"`), "objective": json.RawMessage(`"The widget works."`),
		"acceptance_criteria": json.RawMessage(`"- A test shows it."`), "non_goals": json.RawMessage(`"No gadget."`)}}}
	e.host.pending = []PendingMessage{msg("m1", "message"), msg("m2", "action.needed")}
	e.host.inbox = []inboxMessage{
		{ID: "m1", Seq: 5, Kind: "message", SenderAgentID: "coord-1", Text: "hello; the token is ghp_0123456789abcdef"},
		{ID: "m2", Seq: 6, Kind: "action.needed", AttemptID: "att-1"},
	}
	e.host.inbox[1].Action = &struct {
		Subjects []actionSubject `json:"subjects"`
	}{Subjects: []actionSubject{{Kind: "pull", AttemptID: "att-1", Needs: []string{"review"},
		Pull:   &briefPull{Pull: 7, URL: "https://forge.example/p/repo/pull/7", State: "open", HeadCommit: "abc", Labels: []string{"review-this"}, Checks: "success", Comments: 2},
		Review: &briefReview{Author: "hands", URL: "https://forge.example/c/1", Head: "abc", AtHead: true, Verdict: "READY_FOR_HUMAN_MERGE", Body: "Fine.\nNo blocker."},
		Failed: []briefCheck{{Name: "go-test", Conclusion: "failure", URL: "https://forge.example/j/1", Excerpt: "boom"}},
		Passed: []briefCheck{{Name: "go-lint"}}}}}
	e.host.observed = []PullObservation{{Number: 7, URL: "https://forge.example/p/repo/pull/7", State: "open", HeadCommit: "abc",
		Labels: []string{"review-this", "ghp_0123456789abcdef"}, Checks: "success", Comments: 2,
		Review: &ObservedReview{Author: "hands", URL: "https://forge.example/c/1", Head: "abc", AtHead: true, Verdict: "READY_FOR_HUMAN_MERGE"}}}
	e.next = func(TurnSpec, *fakeHost) TurnResult {
		e.host.pending = nil
		e.host.steps++
		return TurnResult{Outcome: TurnFinished}
	}
	first := e.clock.Add(turnGap + time.Second)
	e.tick(t)
	if len(e.specs) != 1 {
		t.Fatal("no turn")
	}
	p := e.specs[0].Prompt
	if !strings.HasPrefix(promptBrief(t, p), "Attempt att-1: running/working.\n\n## Who and where\n\n- Role: worker; team team-1; agent agent-1.\n- Home: "+e.home+".\n") {
		t.Fatalf("the brief's head:\n%s", p)
	}
	at := first.UTC().Format(time.RFC3339)
	for _, want := range []string{
		"- Attempt att-1 on task task-1 (project proj, hub hub-a).\n- Branch feat/x from base commit base123; worktree `worktrees/att-1`.\n" +
			"- Repository https://forge.example/p/repo (default branch main).\n- Process pin: https://forge.example/p/process at pin456, manifest process.json.\n",
		"## The task\n\nTask task-1 as the board holds it now (read at " + at + ", revision 7; this first read is kept as the attempt's snapshot",
		"- Title: Fix the widget\n- Objective: The widget works.\n- Acceptance criteria: - A test shows it.\n- Non-goals: No gadget.\n",
		"## Why this turn\n\n2 new message(s) in your inbox (1 action.needed, 1 message; ids m1, m2).\n\n",
		"- Message m1 (seq 5, message, from coord-1): hello; the token is [redacted]\n",
		"- Message m2 (seq 6, action.needed, attempt att-1)\n  - Subject pull, attempt att-1; needs: review.\n" +
			"    - Pull request #7 https://forge.example/p/repo/pull/7: open, head abc, labels [review-this], checks success, 2 comment(s).\n" +
			"    - Review by hands at the head (https://forge.example/c/1): verdict READY_FOR_HUMAN_MERGE:\n      Fine.\n      No blocker.\n" +
			"    - Failed check go-test (failure) https://forge.example/j/1:\n      boom\n    - Passed checks: go-lint.\n",
		"## Pull requests\n\n- Pull request #7 https://forge.example/p/repo/pull/7: open, head abc, labels [review-this, [redacted]], checks success, 2 comment(s).\n" +
			"  - Review by hands at the head (https://forge.example/c/1): verdict READY_FOR_HUMAN_MERGE\n",
		"## Where to fetch more\n\n- `aicrew-agent inbox`",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("the brief lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "ghp_0123456789abcdef") {
		t.Error("the brief carries a token (a message's text or a label)")
	}
	order := []string{"## Who and where", "## The task", "## Why this turn", "## Pull requests", "## Where to fetch more"}
	for i := 1; i < len(order); i++ {
		if strings.Index(p, order[i-1]) > strings.Index(p, order[i]) {
			t.Errorf("%s comes before %s", order[i], order[i-1])
		}
	}
	var snap taskSnapshot
	raw, err := os.ReadFile(taskSnapshotPath(e.home, "att-1"))
	if err != nil || json.Unmarshal(raw, &snap) != nil || snap.Revision != 7 || snap.Objective != "The widget works." ||
		!snap.ReadAt.Equal(first) || snap.Task.TaskID != "task-1" {
		t.Fatalf("the snapshot: %v %s", err, raw)
	}
	// The board moved on; the next turn carries the snapshot, unchanged,
	// and says so, without reading the board.
	e.host.tasks["task-1"] = TaskDoc{Revision: 8, Fields: map[string]json.RawMessage{"title": json.RawMessage(`"Changed"`)}}
	e.host.pending = []PendingMessage{msg("m3", "message")}
	e.host.inbox = []inboxMessage{{ID: "m3", Seq: 7, Kind: "message", Text: "again"}}
	e.clock = e.clock.Add(2 * time.Hour)
	e.tick(t)
	p = e.specs[1].Prompt
	if !strings.Contains(p, "Task task-1 as the board held it at "+at+", revision 7: the attempt's snapshot, taken at its first turn; the live task may have moved on.\n") ||
		!strings.Contains(p, "- Title: Fix the widget\n") || strings.Contains(p, "Changed") || e.host.taskReads != 1 {
		t.Fatalf("the second turn's task (%d board reads):\n%s", e.host.taskReads, p)
	}
	if strings.Contains(p, "m1") || !strings.Contains(p, "- Message m3 (seq 7, message): again\n") {
		t.Errorf("the second turn's messages:\n%s", p)
	}
	// A continuation names no message.
	e.tick(t)
	if len(e.specs) != 3 || !strings.Contains(e.specs[2].Prompt, "\n## Why this turn\n\na continuation of attempt att-1.\nNo new message: go on with the attempt's work, and submit or block when it is done.\n\n## Pull requests\n") {
		t.Fatalf("the continuation: %+v", e.specs[len(e.specs)-1])
	}

	// A task the board cannot give, and no observation yet: the brief says
	// so and names where to read; a coordinator without an attempt gets
	// the first line and no task.
	e = newLoopEnv(t)
	e.host.attempt = &memberAttempt{ID: "att-2", State: "running", Phase: "working", Task: TaskRef{HubID: "hub-a", ProjectID: "proj", TaskID: "task-2"}}
	e.host.pending = []PendingMessage{msg("m1", "lifecycle")}
	e.host.inboxErr = errors.New("aicrewd is away")
	// The toolchain line does not need the task's text (task 01a1f86e-70b9).
	if err := SaveTeam(e.home, TeamRecord{Role: "worker", Projects: []TeamProject{{HubID: "hub-a", ProjectID: "proj", Toolchain: "dev-go"}}}); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	p = e.specs[0].Prompt
	for _, want := range []string{
		"## The task\n\nTask task-2 could not be read for the brief (the task is not on the board): read it with aimem's `get_task`.\n" +
			"\nToolchain: the operator selected dev-go for project proj, so this turn may run its commands in your " +
			"attempt's worktree, for example `cd worktrees/att-2 && go test ./...`.\n",
		"The messages could not be read for the brief (aicrewd is away): run `aicrew-agent inbox`.\n",
		"## Pull requests\n\nNone observed yet by the launcher's forge watch.\n",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("the brief lacks %q:\n%s", want, p)
		}
	}
	if _, err := os.Stat(taskSnapshotPath(e.home, "att-2")); err == nil {
		t.Error("a snapshot was written without the task")
	}
	// A snapshot that cannot be written (a file where its directory goes):
	// the turn still gets the task, the warning is logged, and the next
	// turn reads the board again.
	e = newLoopEnv(t)
	var logs strings.Builder
	e.loop.Log = slog.New(slog.NewTextHandler(&logs, nil))
	e.host.attempt = &memberAttempt{ID: "att-3", State: "running", Phase: "working", Task: TaskRef{TaskID: "task-3"}}
	e.host.tasks = map[string]TaskDoc{"task-3": {Revision: 2, Fields: map[string]json.RawMessage{"title": json.RawMessage(`"T3"`)}}}
	os.MkdirAll(filepath.Join(e.home, "state", "attempts"), 0o700)
	os.WriteFile(filepath.Dir(taskSnapshotPath(e.home, "att-3")), []byte("in the way"), 0o600)
	e.host.pending = []PendingMessage{msg("m1", "lifecycle")}
	e.tick(t)
	e.host.pending = []PendingMessage{msg("m2", "lifecycle")}
	e.tick(t)
	if len(e.specs) != 2 || !strings.Contains(e.specs[1].Prompt, "- Title: T3\n") || e.host.taskReads != 2 ||
		!strings.Contains(logs.String(), "the task snapshot was not written") {
		t.Fatalf("an unwritable snapshot: %d turns, %d board reads, log %q", len(e.specs), e.host.taskReads, logs.String())
	}
	e = newLoopEnv(t)
	e.host.role = "coordinator"
	e.host.pending = []PendingMessage{msg("m1", "lifecycle")}
	e.host.inbox = []inboxMessage{{ID: "m1", Seq: 1, Kind: "lifecycle", AttemptID: "att-5", Task: &TaskRef{TaskID: "task-5"},
		Forge: &briefPull{Pull: 3, URL: "https://forge.example/p/repo/pull/3", State: "merged", HeadCommit: "def", Checks: "success", Changes: []string{"state"}}}}
	e.tick(t)
	p = e.specs[0].Prompt
	if !strings.HasPrefix(promptBrief(t, p), "No open attempt.\n\n## Who and where\n\n- Role: coordinator; team team-1; agent agent-1.\n") ||
		!strings.Contains(p, "## The task\n\nNo task: no open attempt.\n") ||
		!strings.Contains(p, "- Message m1 (seq 1, lifecycle, attempt att-5, task task-5)\n  - Pull request #3 https://forge.example/p/repo/pull/3: merged, head def, labels [], checks success, 0 comment(s); changed: state.\n") {
		t.Fatalf("the coordinator's brief:\n%s", p)
	}
	// A closed attempt the status still names is on the first line, with
	// no task section for it: the loop treats it as none.
	e.host.attempt = &memberAttempt{ID: "att-6", State: "closed", Phase: "accepted", Task: TaskRef{TaskID: "task-6"}}
	e.host.pending = []PendingMessage{msg("m2", "lifecycle")}
	e.tick(t)
	if p = e.specs[1].Prompt; !strings.HasPrefix(promptBrief(t, p), "Attempt att-6: closed/accepted.\n") ||
		!strings.Contains(p, "No task: no open attempt.\n") {
		t.Fatalf("a closed attempt's brief:\n%s", p)
	}
}

// The brief and the snapshot are bounded: a long task is cut to its bound
// and says so, a long message text to its, and the whole brief to its.
func TestTurnBriefBounds(t *testing.T) {
	e := newLoopEnv(t)
	e.host.attempt = &memberAttempt{ID: "att-1", State: "running", Phase: "working", Task: TaskRef{TaskID: "task-1"}}
	long := strings.Repeat("x", maxBriefTaskBytes)
	e.host.tasks = map[string]TaskDoc{"task-1": {Revision: 1, Fields: map[string]json.RawMessage{
		"title": json.RawMessage(`"T"`), "objective": json.RawMessage(`"` + long + `"`),
		"acceptance_criteria": json.RawMessage(`"never seen"`)}}}
	e.host.pending = []PendingMessage{msg("m1", "message")}
	for i := range 12 {
		m := inboxMessage{ID: fmt.Sprintf("m%d", i), Seq: int64(i), Kind: "message", Text: strings.Repeat("y", 4*maxBriefText)}
		m.Action = &struct {
			Subjects []actionSubject `json:"subjects"`
		}{}
		for range 3 {
			m.Action.Subjects = append(m.Action.Subjects, actionSubject{Kind: "pull",
				Review: &briefReview{Author: "a", Body: strings.Repeat("z", 2*maxBriefText)}})
		}
		e.host.inbox = append(e.host.inbox, m)
	}
	e.tick(t)
	p := promptBrief(t, e.specs[0].Prompt)
	if len(p) > maxBriefBytes || !strings.Contains(p, "(The brief was cut at its bound; `aicrew-agent inbox` has the rest.)") {
		t.Fatalf("the brief is %d bytes and ends %q", len(p), p[len(p)-120:])
	}
	// The cut takes the body, never the last part with the sections.
	if !strings.HasSuffix(p, briefFetch("worker", kindWorkerReview)) {
		t.Fatalf("the cut brief lost its last part; it ends %q", p[len(p)-300:])
	}
	if !strings.Contains(p, "(The text was cut to the snapshot's bound; aimem's `get_task` has it in full.)") ||
		strings.Contains(p, "never seen") || strings.Count(p, "y") > maxBriefText*maxBriefMessages+maxBriefMessages {
		t.Errorf("the bounds:\n%s", p[:200])
	}
	var snap taskSnapshot
	raw, _ := os.ReadFile(taskSnapshotPath(e.home, "att-1"))
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	// The objective takes the room the title leaves; the criteria, with
	// none left, are empty rather than an ellipsis the bound did not hold.
	fields := len(snap.Title) + len(snap.Objective) + len(snap.AcceptanceCriteria) + len(snap.NonGoals)
	if !snap.Cut || fields > maxBriefTaskBytes || snap.AcceptanceCriteria != "" {
		t.Errorf("the snapshot: %d bytes, cut %v, criteria %q", fields, snap.Cut, snap.AcceptanceCriteria)
	}
}

// cutText keeps a text within its bound: whole when it fits, cut on a rune
// boundary with an ellipsis when it does not, and empty when the bound
// cannot hold the ellipsis.
func TestCutText(t *testing.T) {
	for _, c := range []struct {
		s    string
		n    int
		want string
	}{
		{"abcdef", 6, "abcdef"},
		{"abcdef", 5, "ab…"},
		{"abcdef", 4, "a…"},
		{"abcdef", 3, "…"},
		{"abcdef", 2, ""},
		{"abcdef", 1, ""},
		{"abcdef", 0, ""},
		{"", 0, ""},
		{"ab", 2, "ab"},
		{"aéb", 4, "aéb"},
		{"aéééb", 5, "a…"}, // the cut would split é: the rune is dropped
		{"ab   cdef", 7, "ab…"},
	} {
		got := cutText(c.s, c.n)
		if got != c.want || len(got) > c.n {
			t.Errorf("cutText(%q, %d) = %q, want %q", c.s, c.n, got, c.want)
		}
	}
}

// A coordinator's turn in which aimem refused a comment as unreadable_text
// and the member sent the rewritten text is a finished turn: no hold, no
// failure on the record, no step sent for it, and the next message gets
// its turn (01a17698-f6c3).
func TestTurnLoopRefusedWriteIsNoFailure(t *testing.T) {
	e := newLoopEnv(t)
	e.host.role = "coordinator"
	e.host.pending = []PendingMessage{msg("m1", "message")}
	e.next = func(TurnSpec, *fakeHost) TurnResult {
		e.host.pending = nil
		return ReadTurnStream(strings.NewReader(stream(streamInit, streamComment, streamUnreadable, streamRewritten,
			streamCommented, streamCorrected)), func() {})
	}
	e.tick(t)
	if st := readTurnState(e.home); !st.HoldUntil.IsZero() {
		t.Errorf("held until %s after a corrected write", st.HoldUntil)
	}
	if recs := e.records(t); len(recs) != 1 || recs[0].Outcome != TurnFinished || recs[0].Error != "" {
		t.Errorf("records %+v", recs)
	}
	// The brief's read of the open escalations is the one call.
	if len(e.host.calls) != 1 || e.host.calls[0].Op != "escalations" || len(e.host.holds) != 0 {
		t.Errorf("steps %+v and holds %+v after a corrected write", e.host.calls, e.host.holds)
	}
	e.host.pending = []PendingMessage{msg("m2", "message")}
	e.tick(t)
	if len(e.specs) != 2 {
		t.Errorf("%d turns; the next message got none", len(e.specs))
	}
}

// noForge refuses every request: the forge of a test that sets none.
type noForge struct{}

func (noForge) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("no forge in this test")
}
