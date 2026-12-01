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
// acknowledges the set's messages and keeps their content, and gives them one
// turn with the escalation's answer. A set no escalation can carry (no message
// names a task) and a set that holds the answer to one keep today's count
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
// maxEscalationContext).
const (
	maxStuckQuestion = 1 << 10
	maxStuckContext  = 8 << 10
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
	// answer's message once read.
	Escalation string `json:"escalation,omitempty"`
	Answer     string `json:"answer,omitempty"`
	// Fails counts the attempts at the stage's action that failed, for the
	// log.
	Fails int `json:"fails,omitempty"`
}

// stuckMessage is one message of a set.
type stuckMessage struct {
	ID   string `json:"id"`
	Text string `json:"text"`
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
	// subjects', else its envelope's.
	Task *TaskRef
	// Answer says the message answers a stuck set's escalation.
	Answer bool
}

func entryOf(m inboxMessage, text string) briefEntry {
	e := briefEntry{ID: m.ID, Text: text, Task: m.Task}
	if m.Action != nil {
		for _, s := range m.Action.Subjects {
			if s.Task != nil {
				e.Task = s.Task
				break
			}
		}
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
// nothing (section 5.1), and reports whether it did. The count has already
// counted the turn; admitted are the messages the turn was started for,
// after the pending read after it, and whole the brief's entries carried in
// full.
func (l *TurnLoop) stopRepeated(ctx context.Context, st *turnState, rec TurnRecord, admitted, after []PendingMessage,
	whole []briefEntry) bool {
	u := st.Unacked
	if u == nil || len(u.Outcomes) == 0 || u.Outcomes[len(u.Outcomes)-1].Turn != rec.ID {
		return false // acknowledged a message, or not counted
	}
	if anyMissing(pendingIDs(admitted), pendingIDs(after)) {
		return false
	}
	if rec.Steps > 0 && u.Turns < 2 {
		return false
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
		s.Messages = append(s.Messages, stuckMessage{ID: e.ID, Text: e.Text})
	}
	s.Body = stuckRequest(s, *task, set, rec, u)
	st.Stuck = append(st.Stuck, s)
	// The set takes the count's place for its messages: the others, if any,
	// get their own turn.
	l.clearUnacked(st, "the turn's messages are a stuck set: "+s.ID)
	l.stuckLog(s, "recorded", "messages", strings.Join(entryIDs(set), ","))
	if err := writeTurnState(l.Home, *st); err != nil {
		l.Log.Warn("record the turn state", "error", err.Error())
	}
	l.advanceStuck(ctx, st, after)
	return true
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
		if e.Task != nil && *e.Task != task {
			fmt.Fprintf(&c, "Message %s names task %s.\n", e.ID, e.Task.TaskID)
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

// advanceStuck takes each set to its next stage as far as it can (section
// 5.2), and removes a set whose answer has left the pending read. pending is
// the member's pending read.
func (l *TurnLoop) advanceStuck(ctx context.Context, st *turnState, pending []PendingMessage) {
	if len(st.Stuck) == 0 {
		return
	}
	changed := false
	for _, s := range st.Stuck {
		before := *s
		if s.Stage == stuckRecorded {
			l.raiseStuck(ctx, s)
		}
		if s.Stage == stuckRaised {
			l.ackStuck(ctx, s)
		}
		if s.Stage == stuckWaiting && s.Answer != "" {
			s.Stage = stuckAnswered
			l.stuckLog(s, "answered", "answer", s.Answer, "escalation", s.Escalation)
		}
		changed = changed || s.Stage != before.Stage || s.Escalation != before.Escalation || s.Fails != before.Fails
	}
	ids := pendingIDs(pending)
	kept := slices.DeleteFunc(slices.Clone(st.Stuck), func(s *stuckSet) bool {
		return s.Stage == stuckAnswered && !slices.Contains(ids, s.Answer)
	})
	for _, s := range st.Stuck {
		if !slices.Contains(kept, s) {
			l.stuckLog(s, "removed", "answer", s.Answer)
		}
	}
	if changed || len(kept) != len(st.Stuck) {
		st.Stuck = kept
		if err := writeTurnState(l.Home, *st); err != nil {
			l.Log.Warn("record the turn state", "error", err.Error())
		}
	}
}

// raiseStuck raises the set's escalation under its key. A success or the
// refusal idempotency_conflict means it is raised: aicrewd keeps a receipt for
// a committed raise only, and a launcher restarted since resumes its session
// with a new generation, which changes the raise's digest (section 5.4). Any
// other answer is a failure, tried again at a later tick.
func (l *TurnLoop) raiseStuck(ctx context.Context, s *stuckSet) {
	ans := l.Host.Do(ctx, StepCall{Version: 1, Op: "escalate", Body: json.RawMessage(s.Body), Key: stuckKey(s.ID)})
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
	l.stuckLog(s, "raised", "escalation", s.Escalation)
}

// ackStuck acknowledges the set's messages for its escalation; aicrewd
// answers a message acknowledged already as such.
func (l *TurnLoop) ackStuck(ctx context.Context, s *stuckSet) {
	ids := make([]string, len(s.Messages))
	for i, m := range s.Messages {
		ids[i] = m.ID
	}
	body, _ := json.Marshal(map[string][]string{"ids": ids})
	if ans := l.Host.Do(ctx, StepCall{Version: 1, Op: "ack", Body: body}); !ans.OK {
		s.Fails++
		l.Log.Warn("the stuck set's messages were not acknowledged: tried again later", "set", s.ID,
			"error", stepRefusal(ans))
		return
	}
	s.Stage, s.Fails = stuckWaiting, 0
	l.stuckLog(s, "acknowledged", "messages", strings.Join(ids, ","))
}

// stuckLog reports a set's stage in the launcher's log.
func (l *TurnLoop) stuckLog(s *stuckSet, stage string, args ...any) {
	l.Log.Info("stuck set "+stage+": acknowledged by the launcher for its escalation, not by a turn",
		append([]any{"set", s.ID}, args...)...)
}

// clearStuck ends every set: the operator's pause and resume releases them;
// an escalation already raised stays for its readers to answer or leave.
func (l *TurnLoop) clearStuck(st *turnState) {
	if len(st.Stuck) == 0 {
		return
	}
	for _, s := range st.Stuck {
		l.stuckLog(s, "removed", "why", "the member or its team was paused")
	}
	st.Stuck = nil
	if err := writeTurnState(l.Home, *st); err != nil {
		l.Log.Warn("record the turn state", "error", err.Error())
	}
}

// matchAnswer records an answer the brief read against its set, by the
// identity line of the escalation's question.
func matchAnswer(sets []*stuckSet, m inboxMessage) {
	if m.Escalation == nil {
		return
	}
	id := firstLine(m.Escalation.Question)
	for _, s := range sets {
		if s.ID == id && s.Answer == "" {
			s.Answer, s.Escalation = m.ID, m.Escalation.ID
			// A set not yet acknowledged reaches answered after its
			// acknowledgement (advanceStuck).
			if s.Stage == stuckWaiting {
				s.Stage = stuckAnswered
			}
		}
	}
}

// briefStuck names the waiting sets in one line each, and carries the
// messages of a set whose answer has been read.
func briefStuck(b *strings.Builder, sets []*stuckSet) {
	for _, s := range sets {
		ids := make([]string, len(s.Messages))
		for i, m := range s.Messages {
			ids[i] = m.ID
		}
		if s.Answer == "" {
			if s.Stage != stuckWaiting {
				continue // not acknowledged yet: its messages are held from the turn
			}
			fmt.Fprintf(b, "\nMessage(s) %s wait for the escalation of %s: the launcher acknowledged them after a turn "+
				"that changed nothing, and gives them one turn with the answer.\n", strings.Join(ids, ", "), s.ID)
			continue
		}
		fmt.Fprintf(b, "\nMessage %s answers the escalation of %s. The messages it was raised for, which the launcher "+
			"acknowledged and kept, as an earlier brief carried them:\n", s.Answer, s.ID)
		for _, m := range s.Messages {
			b.WriteString(m.Text)
		}
	}
}
