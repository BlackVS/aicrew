package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The stop of a repeated coordinator turn (docs/DESIGN-COORDINATOR-TURNS.md,
// section 5). After the first coordinator turn that changed nothing on its
// messages, the launcher starts no second turn for them: it records them as
// one stuck set in its turn state, raises one escalation for the set, then
// acknowledges the set's messages and keeps their content. The launcher
// itself learns that the escalation is answered, from a complete read of the
// open escalations, and hands the set's messages to the next turn in a
// section of its brief the bound never cuts; the record goes once a turn that
// ran had that section whole. A set no escalation can carry (no message names
// a task) and a set that holds the answer to one keep today's count
// (unacked.go).

// The stages of a stuck set, in order (section 5.2).
const (
	stuckRecorded = "recorded"
	stuckRaised   = "raised"
	stuckWaiting  = "waiting"
	stuckAnswered = "answered"
)

// stuckCategory is the escalation's category: the launcher reports what it
// observed, a turn that would be repeated without progress, and classifies no
// cause; the cause goes in the question's sentence and the context.
const stuckCategory = "retry"

// stuckPrefix starts a set's identity, the first line of its escalation's
// question, by which an answer is matched to its set.
const stuckPrefix = "stuck set "

// The escalation's bounds, aicrewd's (store, maxEscalationQuestion and
// maxEscalationContext); maxStuckSection bounds the brief's section of answered
// sets, and maxOpenPages the pages of open escalations one read follows.
const (
	maxStuckQuestion = 1 << 10
	maxStuckContext  = 8 << 10
	maxStuckSection  = 12 << 10
	maxOpenPages     = 100
)

// stuckSet is one stuck set in the turn state.
type stuckSet struct {
	// ID is the set's identity: the member and the time its count began.
	ID    string `json:"id"`
	Stage string `json:"stage"`
	// Messages are the set's messages, as the brief carried them, redacted.
	Messages []stuckMessage `json:"messages"`
	// Body is the escalation's request, built once, so every attempt at
	// raising it sends the same bytes under the same key.
	Body string `json:"body"`
	// Escalation is the escalation's id once known; Answer the id of the
	// answer's message once a brief read it. The launcher keeps no decision.
	Escalation string `json:"escalation,omitempty"`
	Answer     string `json:"answer,omitempty"`
	// Carried says a turn that ran had the set's section whole: the record
	// goes at the next tick.
	Carried bool `json:"carried,omitempty"`
	// Fails counts the attempts at the stage's action that failed, for the
	// log.
	Fails int `json:"fails,omitempty"`
}

// stuckMessage is one message of a set.
type stuckMessage struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	// Rows are the message's rows from the turn's causes, for the
	// mechanics log.
	Rows []string `json:"rows,omitempty"`
}

// entryMark is where one message's entry starts and ends in the brief.
type entryMark struct {
	msg        inboxMessage
	start, end int
}

// briefEntry is a message the brief carried in full.
type briefEntry struct {
	ID   string
	Text string
	// Task is the first task the message names: an action.needed message's
	// subjects', else its envelope's; Tasks are every task it names.
	Task  *TaskRef
	Tasks []TaskRef
	// Answer says the message answers a stuck set's escalation.
	Answer bool
}

func entryOf(m inboxMessage, text string) briefEntry {
	e := briefEntry{ID: m.ID, Text: text}
	if m.Action != nil {
		for _, s := range m.Action.Subjects {
			if s.Task != nil && !slices.Contains(e.Tasks, *s.Task) {
				e.Tasks = append(e.Tasks, *s.Task)
			}
		}
	}
	if m.Task != nil && !slices.Contains(e.Tasks, *m.Task) {
		e.Tasks = append(e.Tasks, *m.Task)
	}
	if len(e.Tasks) > 0 {
		e.Task = &e.Tasks[0]
	}
	e.Answer = m.Escalation != nil && strings.HasPrefix(firstLine(m.Escalation.Question), stuckPrefix)
	return e
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(line)
}

func stuckIdentity(agentID string, since time.Time) string {
	return stuckPrefix + agentID + " " + since.UTC().Format(time.RFC3339Nano)
}

// stuckKey is the raise's idempotency key, derived from the set's identity.
func stuckKey(id string) string {
	sum := sha256.Sum256([]byte(id))
	return "aicrew-agent-stuck-" + hex.EncodeToString(sum[:16])
}

// stuckHeld are the messages of the sets: they start no turn. Before the
// acknowledgement they wait for the raise and the acknowledgement; after it,
// a pending read older than the acknowledgement can still list them.
func stuckHeld(st turnState) []string {
	var ids []string
	for _, s := range st.Stuck {
		for _, m := range s.Messages {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

// stopRepeated records a stuck set after a coordinator's turn that changed
// nothing (section 5.1, the record's changed_nothing, noChange), and
// reports whether it did. The count has already counted the turn; after is
// the pending read after it, and whole the brief's entries carried in full.
func (l *TurnLoop) stopRepeated(ctx context.Context, st *turnState, rec TurnRecord, after []PendingMessage,
	whole []briefEntry) bool {
	u := st.Unacked
	if u == nil || len(u.Outcomes) == 0 || u.Outcomes[len(u.Outcomes)-1].Turn != rec.ID {
		return false // acknowledged a message, or not counted
	}
	pending := pendingIDs(after)
	var set []briefEntry
	for _, e := range whole {
		if slices.Contains(pending, e.ID) {
			set = append(set, e)
		}
	}
	var task *TaskRef
	for _, e := range set {
		if e.Answer {
			l.Log.Warn("the turn changed nothing on the answer to a stuck set's escalation: today's waits apply",
				"message", e.ID)
			return false
		}
		if task == nil && e.Task != nil {
			task = e.Task
		}
	}
	if len(set) == 0 || task == nil {
		if len(set) > 0 {
			l.Log.Warn("the turn changed nothing on messages that name no task: no escalation can carry them, "+
				"today's waits apply", "messages", strings.Join(entryIDs(set), ","))
		}
		return false
	}
	s := &stuckSet{ID: stuckIdentity(rec.AgentID, u.Since), Stage: stuckRecorded}
	for _, e := range set {
		m := stuckMessage{ID: e.ID, Text: e.Text}
		for _, c := range rec.Causes {
			if c.Message == e.ID {
				m.Rows = causeRows(c)
			}
		}
		s.Messages = append(s.Messages, m)
	}
	s.Body = stuckRequest(s, *task, set, rec, u)
	// The set takes the count's place for its messages: the others, if any,
	// get their own turn. Nothing goes to aicrewd before the record is on
	// disk: a record that was not written leaves the count as it was.
	hold, holdPending := st.HoldReport, st.HoldPending
	st.Stuck, st.Unacked = append(st.Stuck, s), nil
	if hold != nil && hold.Kind == holdUnacknowledged {
		setHold(st, nil)
	}
	if err := recordStuck(l.Home, *st); err != nil {
		st.Stuck, st.Unacked = st.Stuck[:len(st.Stuck)-1], u
		st.HoldReport, st.HoldPending = hold, holdPending
		l.Log.Warn("the stuck set was not recorded: today's waits apply, and nothing is raised", "error", err.Error())
		return false
	}
	l.Log.Info("the turns without progress are cleared: the turn's messages are a stuck set: "+s.ID, "turns", u.Turns)
	l.stuckLog(s, "recorded: its escalation is raised next", "messages", strings.Join(entryIDs(set), ","))
	// Only the new set moves on here: the open escalations are read once a
	// tick, by the tick's own advance.
	before := *s
	l.stepStuck(ctx, s)
	if s.Stage != before.Stage || s.Escalation != before.Escalation || s.Fails != before.Fails {
		if err := writeTurnState(l.Home, *st); err != nil {
			l.Log.Warn("record the turn state", "error", err.Error())
		}
	}
	return true
}

// stepStuck raises a recorded set, acknowledges a raised one, and marks a
// waiting set whose answer a brief read as answered.
func (l *TurnLoop) stepStuck(ctx context.Context, s *stuckSet) {
	if s.Stage == stuckRecorded {
		l.raiseStuck(ctx, s)
	}
	if s.Stage == stuckRaised {
		l.ackStuck(ctx, s)
	}
	if s.Stage == stuckWaiting && s.Answer != "" {
		s.Stage = stuckAnswered
		l.stuckLog(s, "answered: a brief read the answer", "answer", s.Answer, "escalation", s.Escalation)
	}
}

func entryIDs(es []briefEntry) []string {
	ids := make([]string, len(es))
	for i, e := range es {
		ids[i] = e.ID
	}
	return ids
}

// stuckRequest is the set's escalation (section 5.2): its question's first
// line is the set's identity, then the sentence of the condition that fired
// and the turns' denials.
func stuckRequest(s *stuckSet, task TaskRef, set []briefEntry, rec TurnRecord, u *unackedState) string {
	ids := strings.Join(entryIDs(set), ", ")
	var q strings.Builder
	q.WriteString(s.ID + "\n")
	if rec.Steps == 0 && u.Turns < 2 {
		fmt.Fprintf(&q, "The coordinator's turn %s on these messages acknowledged none of them and took no step.", rec.ID)
	} else {
		prev := u.Outcomes[max(len(u.Outcomes)-2, 0)].Turn
		fmt.Fprintf(&q, "Two turns in a row, %s and %s, acknowledged none of these messages; the last took %d step(s).",
			prev, rec.ID, rec.Steps)
	}
	if n := len(rec.Denials); n > 0 {
		fmt.Fprintf(&q, " The turn was denied %d time(s): %s.", n, strings.Join(slices.Compact(slices.Sorted(
			slices.Values(rec.Denials))), ", "))
	}
	q.WriteString(" What should be done with them?")
	var c strings.Builder
	fmt.Fprintf(&c, "Messages: %s.\n", ids)
	for _, e := range set {
		for _, t := range e.Tasks {
			if t != task {
				fmt.Fprintf(&c, "Message %s names task %s (project %s).\n", e.ID, t.TaskID, t.ProjectID)
			}
		}
	}
	for _, o := range u.Outcomes {
		fmt.Fprintf(&c, "Turn %s ended %s, %s: %s\n", o.Turn, o.EndedAt.UTC().Format(time.RFC3339), o.Outcome,
			orNone(o.Summary))
	}
	body, _ := json.Marshal(map[string]any{
		"task":     task,
		"category": stuckCategory,
		"urgency":  "today",
		"question": cutText(q.String(), maxStuckQuestion),
		"context":  cutText(c.String(), maxStuckContext),
		"options": []map[string]string{
			{"option": "give them one more turn after the cause is repaired",
				"consequence": "the coordinator's next turn reads the messages again with this answer"},
			{"option": "they need nothing",
				"consequence": "the coordinator's turn on this answer ends them; the launcher has acknowledged them"},
		},
		"recommendation": "give them one more turn after the cause is repaired",
	})
	return string(body)
}

// advanceStuck takes each set to its next stage as far as it can (sections
// 5.2 and 5.3) and removes a set a turn has carried. While a set waits, it
// reads the open escalations: a waiting set whose escalation is not among them
// is answered. pending is the member's pending read.
func (l *TurnLoop) advanceStuck(ctx context.Context, st *turnState, pending []PendingMessage) {
	if len(st.Stuck) == 0 {
		return
	}
	changed := false
	note := func(s *stuckSet, before stuckSet) {
		changed = changed || s.Stage != before.Stage || s.Escalation != before.Escalation || s.Fails != before.Fails
	}
	for _, s := range st.Stuck {
		before := *s
		l.stepStuck(ctx, s)
		note(s, before)
	}
	if waiting := slices.ContainsFunc(st.Stuck, func(s *stuckSet) bool { return s.Stage == stuckWaiting }); waiting {
		if open, ok := l.openEscalations(ctx); ok {
			for _, s := range st.Stuck {
				if s.Stage != stuckWaiting {
					continue
				}
				before := *s
				if id, found := open[s.ID]; found {
					if s.Escalation == "" {
						s.Escalation = id
					}
				} else {
					s.Stage = stuckAnswered
					l.stuckLog(s, "answered: its escalation is no longer open", "escalation", s.Escalation)
				}
				note(s, before)
			}
		}
	}
	kept := slices.DeleteFunc(slices.Clone(st.Stuck), func(s *stuckSet) bool { return s.Carried })
	for _, s := range st.Stuck {
		if s.Carried {
			l.stuckLog(s, "removed: a turn had its messages and where its answer is")
		}
	}
	if changed || len(kept) != len(st.Stuck) {
		st.Stuck = kept
		if err := writeTurnState(l.Home, *st); err != nil {
			l.Log.Warn("record the turn state", "error", err.Error())
		}
	}
}

// openEscalations reads every page of the open escalations the coordinator
// sees, the team's (store.OpenEscalationsWithToken), and returns them by the
// first line of their question, with their ids. ok says the read is complete:
// every page read without an error, following each page's next cursor until a
// page has none, which aicrewd sets only when its page is full. The cursor is
// the last escalation's creation time and id, so a page cannot skip an
// escalation opened before the read began. An error, a refusal, an
// unreadable page or more than maxOpenPages pages prove nothing.
func (l *TurnLoop) openEscalations(ctx context.Context) (map[string]string, bool) {
	open := map[string]string{}
	after := ""
	for range maxOpenPages {
		var body []byte
		if after != "" {
			body, _ = json.Marshal(map[string]string{"after": after})
		}
		ans := l.Host.Do(ctx, StepCall{Version: 1, Op: "escalations", Body: body})
		if !ans.OK {
			l.Log.Warn("the open escalations were not read: the waiting stuck sets stay waiting", "error", stepRefusal(ans))
			return nil, false
		}
		var page struct {
			Escalations *[]struct {
				ID       string `json:"id"`
				Question string `json:"question"`
			} `json:"escalations"`
			Next string `json:"next"`
		}
		if json.Unmarshal(ans.Result, &page) != nil || page.Escalations == nil {
			l.Log.Warn("the open escalations' page was not read: the waiting stuck sets stay waiting")
			return nil, false
		}
		for _, e := range *page.Escalations {
			open[firstLine(e.Question)] = e.ID
		}
		if page.Next == "" {
			return open, true
		}
		after = page.Next
	}
	l.Log.Warn("the open escalations run past the pages one read follows: the waiting stuck sets stay waiting",
		"pages", maxOpenPages)
	return nil, false
}

// raiseStuck raises the set's escalation under its key. A success or the
// refusal idempotency_conflict means it is raised: aicrewd keeps a receipt for
// a committed raise only, and a launcher restarted since resumes its session
// with a new generation, which changes the raise's digest (section 5.4). Any
// other answer is a failure, tried again at a later tick.
func (l *TurnLoop) raiseStuck(ctx context.Context, s *stuckSet) {
	m := l.mechanicsStart(mechanicsEntry{Action: "escalate", Messages: s.mechanics(), Set: s.ID, Key: stuckKey(s.ID)})
	ans := l.Host.Do(ctx, StepCall{Version: 1, Op: "escalate", Body: json.RawMessage(s.Body), Key: stuckKey(s.ID)})
	defer func() {
		m.Escalation = s.Escalation
		l.mechanicsEnd(m, ans)
	}()
	switch {
	case ans.OK:
		var e struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(ans.Result, &e) == nil && e.ID != "" {
			s.Escalation = e.ID
		}
	case ans.Error != nil && ans.Error.Code == "idempotency_conflict":
	default:
		s.Fails++
		l.Log.Warn("the stuck set's escalation was not raised: tried again later", "set", s.ID, "error", stepRefusal(ans))
		return
	}
	s.Stage, s.Fails = stuckRaised, 0
	l.stuckLog(s, "raised: its messages are acknowledged next", "escalation", s.Escalation)
}

// ackStuck acknowledges the set's messages for its escalation; aicrewd
// answers a message acknowledged already as such.
func (l *TurnLoop) ackStuck(ctx context.Context, s *stuckSet) {
	ids := make([]string, len(s.Messages))
	for i, m := range s.Messages {
		ids[i] = m.ID
	}
	body, _ := json.Marshal(map[string][]string{"ids": ids})
	m := l.mechanicsStart(mechanicsEntry{Action: "acknowledge", Messages: s.mechanics(), Acknowledgement: ackStuckSet,
		Set: s.ID, Escalation: s.Escalation})
	ans := l.Host.Do(ctx, StepCall{Version: 1, Op: "ack", Body: body})
	l.mechanicsEnd(m, ans)
	if !ans.OK {
		s.Fails++
		l.Log.Warn("the stuck set's messages were not acknowledged: tried again later", "set", s.ID,
			"error", stepRefusal(ans))
		return
	}
	s.Stage, s.Fails = stuckWaiting, 0
	l.stuckLog(s, "acknowledged by the launcher for its escalation, not by a turn", "messages", strings.Join(ids, ","))
}

// mechanics are the set's messages for the mechanics log.
func (s *stuckSet) mechanics() []mechanicsMessage {
	ms := make([]mechanicsMessage, len(s.Messages))
	for i, m := range s.Messages {
		ms[i] = mechanicsMessage{ID: m.ID, Rows: m.Rows}
	}
	return ms
}

// recordStuck writes the turn state with a new set; a test replaces it to
// fail that one write.
var recordStuck = writeTurnState

// stuckLog reports a set's stage in the launcher's log.
func (l *TurnLoop) stuckLog(s *stuckSet, stage string, args ...any) {
	l.Log.Info("stuck set "+stage, append([]any{"set", s.ID}, args...)...)
}

// clearStuck ends every set: the operator's pause and resume releases them;
// an escalation already raised stays for its readers to answer or leave.
func (l *TurnLoop) clearStuck(st *turnState) {
	if len(st.Stuck) == 0 {
		return
	}
	for _, s := range st.Stuck {
		l.stuckLog(s, "removed: the member or its team was paused")
	}
	st.Stuck = nil
	if err := writeTurnState(l.Home, *st); err != nil {
		l.Log.Warn("record the turn state", "error", err.Error())
	}
}

// stuckDue are the answered sets no turn has carried yet: each gives the
// coordinator a turn, as a delivery check does.
func stuckDue(st turnState) []string {
	var ids []string
	for _, s := range st.Stuck {
		if s.Stage == stuckAnswered && !s.Carried {
			ids = append(ids, s.ID)
		}
	}
	return ids
}

// matchAnswer records an answer the brief read against its set, by the
// identity line of the escalation's question: the answer's message id, which
// the section names. The launcher keeps no decision. A set not yet
// acknowledged reaches answered after its acknowledgement (advanceStuck).
func matchAnswer(sets []*stuckSet, m inboxMessage) {
	if m.Escalation == nil {
		return
	}
	id := firstLine(m.Escalation.Question)
	for _, s := range sets {
		if s.ID == id && s.Answer == "" {
			s.Answer, s.Escalation = m.ID, m.Escalation.ID
			if s.Stage == stuckWaiting {
				s.Stage = stuckAnswered
			}
		}
	}
}

// stuckSection is the brief's section of answered sets, written before the
// delivery lines and the messages so the bound never cuts it: where each
// answer is, and the set's messages from the record, within maxStuckSection;
// entries past it are named by id. It returns the ids of the sets it holds.
// pending are the member's pending message ids.
func stuckSection(sets []*stuckSet, pending []string) (string, []string) {
	var b strings.Builder
	var ids []string
	for _, s := range sets {
		if s.Stage != stuckAnswered || s.Carried {
			continue
		}
		var h strings.Builder
		if b.Len() == 0 {
			h.WriteString("\n## Escalations of stuck messages, answered\n")
		}
		esc := "the escalation whose question begins `" + s.ID + "`"
		ref := "the lifecycle message that carries it, by its question's first line"
		if s.Escalation != "" {
			esc = "escalation " + s.Escalation
			ref = "the lifecycle message whose `escalation.id` is " + s.Escalation
		}
		fmt.Fprintf(&h, "\nThe launcher acknowledged these messages after a turn that changed nothing, and raised %s "+
			"for them (%s); it is answered. ", esc, s.ID)
		if s.Answer != "" && slices.Contains(pending, s.Answer) {
			fmt.Fprintf(&h, "The answer is message %s: read its decision with `aicrew-agent inbox --json`.", s.Answer)
		} else {
			comment := "the task's `[escalation.answer ID]` comment on that question"
			if s.Escalation != "" {
				comment = "the task's `[escalation.answer " + s.Escalation + "]` comment"
			}
			fmt.Fprintf(&h, "The answer is %s, in `aicrew-agent inbox --json` while it is unacknowledged. If a turn of "+
				"yours already acknowledged it, act on the decision as that turn recorded it in `docs/HANDOFF.md`, or as "+
				"%s gives it; when neither gives it, escalate once, naming %s, and do not guess.", ref, comment, esc)
		}
		h.WriteString(" The messages, as an earlier brief carried them:\n")
		// The section holds the first set whatever its size; a later set
		// that would pass the bound waits for the next turn, which the
		// launcher starts for it (stuckDue).
		// Room is kept for the line naming the messages past the bound, so
		// the section stays within maxStuckSection; messages that fit whole
		// need no such line, so the room is not charged for them.
		all := make([]string, len(s.Messages))
		tail := make([]int, len(s.Messages)+1)
		for i := len(s.Messages) - 1; i >= 0; i-- {
			all[i] = s.Messages[i].ID
			tail[i] = tail[i+1] + len(s.Messages[i].Text)
		}
		reserve := len(pastBound(all))
		if len(ids) > 0 && b.Len()+h.Len()+min(tail[0], reserve) > maxStuckSection {
			break
		}
		b.WriteString(h.String())
		ids = append(ids, s.ID)
		var rest []string
		for i, m := range s.Messages {
			if len(rest) == 0 && (b.Len()+tail[i] <= maxStuckSection || b.Len()+len(m.Text)+reserve <= maxStuckSection) {
				b.WriteString(m.Text)
			} else {
				rest = append(rest, m.ID)
			}
		}
		if len(rest) > 0 {
			b.WriteString(pastBound(rest))
		}
	}
	return b.String(), ids
}

// pastBound names a set's messages the section's bound left out.
func pastBound(ids []string) string {
	return fmt.Sprintf("- Message(s) %s: past this section's bound; the launcher keeps their text in `%s` (`stuck`).\n",
		strings.Join(ids, ", "), TurnStateFile)
}

// briefWaiting names each waiting set in one line.
func briefWaiting(b *strings.Builder, sets []*stuckSet) {
	for _, s := range sets {
		if s.Stage != stuckWaiting {
			continue
		}
		ids := make([]string, len(s.Messages))
		for i, m := range s.Messages {
			ids[i] = m.ID
		}
		fmt.Fprintf(b, "\nMessage(s) %s wait for the escalation of %s: the launcher acknowledged them after a turn "+
			"that changed nothing, and gives them one turn with the answer.\n", strings.Join(ids, ", "), s.ID)
	}
}
