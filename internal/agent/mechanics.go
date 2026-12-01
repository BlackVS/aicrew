package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// MechanicsLogFile is the launcher's mechanics log, relative to the home:
// one line for every action it takes on messages without a turn, written
// started before the action and completed after it
// (docs/DESIGN-COORDINATOR-TURNS.md, section 7). It is a diagnostic record,
// not a ledger: nothing reads it to decide an action, and a launcher that
// stops between an action and its line loses that line. aicrewd's records
// decide where they differ.
const MechanicsLogFile = "logs/mechanics.jsonl"

// Mechanics phases, and acknowledgement kinds.
const (
	mechanicsStarted   = "started"
	mechanicsCompleted = "completed"
	ackDelivery        = "delivery"
	ackStuckSet        = "stuck set"
)

// mechanicsEntry is one line of the mechanics log. A started line and its
// completion share the ID; a started line without one is never counted
// done.
type mechanicsEntry struct {
	At       time.Time          `json:"at"`
	Phase    string             `json:"phase"`
	ID       string             `json:"id"`
	Action   string             `json:"action"`
	Messages []mechanicsMessage `json:"messages"`
	Attempt  string             `json:"attempt,omitempty"`
	// Acknowledgement is what an acknowledgement was for: a confirmed
	// delivery, or a stuck set (Set is its identity).
	Acknowledgement string `json:"acknowledgement,omitempty"`
	Set             string `json:"set,omitempty"`
	// Result is the completion's: done, raised already, or refused or not
	// answered with aicrewd's code.
	Result string `json:"result,omitempty"`
	// Key is the step's idempotency key, under which aicrewd keeps its
	// receipt, for the calls whose key the launcher chooses (the delivery
	// confirmation and the stuck set's raise); an acknowledgement's line
	// carries its message ids and no key. Escalation is the escalation's
	// id when known.
	Key        string `json:"key,omitempty"`
	Escalation string `json:"escalation,omitempty"`
}

// mechanicsMessage is one message an action was for, with its rows by
// subject when the launcher knows them.
type mechanicsMessage struct {
	ID   string   `json:"id"`
	Rows []string `json:"rows,omitempty"`
}

// mechanicsStart writes e's started line and returns it with its ID.
func (l *TurnLoop) mechanicsStart(e mechanicsEntry) mechanicsEntry {
	e.ID, e.Phase, e.At = newUUID(), mechanicsStarted, l.Now()
	if e.Messages == nil {
		e.Messages = []mechanicsMessage{}
	}
	l.writeMechanics(e)
	return e
}

// mechanicsEnd writes the completion of started, with the result of ans.
func (l *TurnLoop) mechanicsEnd(started mechanicsEntry, ans StepAnswer) {
	e := started
	e.Phase, e.At, e.Result = mechanicsCompleted, l.Now(), answerResult(ans)
	l.writeMechanics(e)
}

// answerResult names a step's answer in a line.
func answerResult(ans StepAnswer) string {
	switch {
	case ans.OK:
		return "done"
	case ans.Error != nil && ans.Error.Code == "idempotency_conflict":
		return "done already"
	case ans.Status == StepFailed:
		// Not answered: the call may have committed.
		return "not answered"
	case ans.Error != nil:
		return "refused: " + ans.Error.Code
	}
	return "not answered"
}

// writeMechanics appends e; a line that cannot be written is reported in
// the launcher's log and stops nothing.
func (l *TurnLoop) writeMechanics(e mechanicsEntry) {
	b, err := json.Marshal(e)
	if err == nil {
		err = appendLine(filepath.Join(l.Home, filepath.FromSlash(MechanicsLogFile)), b)
	}
	if err != nil {
		l.Log.Warn("the mechanics log line was not written", "action", e.Action, "phase", e.Phase, "error", err.Error())
	}
}

func appendLine(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// messagesOf are ids as mechanics messages with the same rows each.
func messagesOf(ids []string, rows ...string) []mechanicsMessage {
	ms := make([]mechanicsMessage, len(ids))
	for i, id := range ids {
		ms[i] = mechanicsMessage{ID: id, Rows: rows}
	}
	return ms
}

// causeRows are a cause's rows: its subjects' in order, or its own.
func causeRows(c turnCause) []string {
	if c.Row != "" {
		return []string{c.Row}
	}
	var rows []string
	for _, s := range c.Subjects {
		if s.Row != "" {
			rows = append(rows, s.Row)
		}
	}
	return rows
}
