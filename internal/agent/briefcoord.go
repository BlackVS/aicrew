package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// What a coordinator's brief carries so that its handoff need not
// (docs/DESIGN-COORDINATOR-TURNS.md, section 4; increment 3): its open
// escalations, and what the launcher handled without a turn since the last
// turn, from the mechanics log. Each part is bounded by maxBriefTeam.

const (
	// maxEscalationLine bounds the question's first line in a line.
	maxEscalationLine = 200
	// maxLogTail is how much of the end of the mechanics log the brief
	// reads, and of the turn log at first (lastTurnStart).
	maxLogTail = 64 << 10
)

// openEscalation is one open escalation as a page of the `escalations`
// step lists it (store.EscalationSummary).
type openEscalation struct {
	ID        string    `json:"id"`
	Task      TaskRef   `json:"task"`
	Category  string    `json:"category"`
	Urgency   string    `json:"urgency"`
	Question  string    `json:"question"`
	CreatedAt time.Time `json:"created_at"`
}

// escalationPage is one page of the open escalations; Next is the cursor
// of the page after it, empty on the last.
type escalationPage struct {
	Escalations []openEscalation
	Next        string
}

// escalationPage reads the page of open escalations after the escalation
// after ("" for the first). A refusal, or an answer that is not a page, is
// an error.
func (l *TurnLoop) escalationPage(ctx context.Context, after string) (escalationPage, error) {
	var body []byte
	if after != "" {
		body, _ = json.Marshal(map[string]string{"after": after})
	}
	ans := l.Host.Do(ctx, StepCall{Version: 1, Op: "escalations", Body: body})
	if !ans.OK {
		return escalationPage{}, errors.New(stepRefusal(ans))
	}
	var page struct {
		Escalations *[]openEscalation `json:"escalations"`
		Next        string            `json:"next"`
	}
	if json.Unmarshal(ans.Result, &page) != nil || page.Escalations == nil {
		return escalationPage{}, errors.New("the answer is not a page of escalations")
	}
	return escalationPage{Escalations: *page.Escalations, Next: page.Next}, nil
}

// briefEscalations is the coordinator's open escalations, oldest first: the
// first page the tick read for its stuck sets, or, when it read none, one
// read of that page. A page that could not be read is named as such, never
// as none. The part, its heading and its closing lines included, holds at
// most maxBriefTeam bytes.
func (l *TurnLoop) briefEscalations(ctx context.Context, b *strings.Builder, first *escalationPage) {
	const head = "\n## Your open escalations\n\n"
	b.WriteString(head)
	var page escalationPage
	if first != nil {
		page = *first
	} else {
		var err error
		if page, err = l.escalationPage(ctx, ""); err != nil {
			fmt.Fprintf(b, "The open escalations could not be read for the brief (%s): run `aicrew-agent escalations`.\n",
				l.redactBrief(err.Error(), maxBriefText))
			return
		}
	}
	if len(page.Escalations) == 0 {
		b.WriteString("None are open.\n")
		return
	}
	const intro = "Unanswered, oldest first; an answer reaches you as a message:\n\n"
	const leftOut = "\n%d more were left out at the brief's bound: `aicrew-agent escalations` lists them.\n"
	const more = "\nMore are open: `aicrew-agent escalations` lists them all.\n"
	b.WriteString(intro)
	now := l.Now()
	lines := make([]string, len(page.Escalations))
	total := 0
	for i, e := range page.Escalations {
		// Each text is redacted before it is cut, so a cut never leaves part
		// of a token the redaction no longer recognises.
		lines[i] = l.redactBrief(fmt.Sprintf("- Escalation %s (%s, %s, open for %s, task %s): %s", e.ID,
			orUnknown(e.Category), orUnknown(e.Urgency), age(now, e.CreatedAt), orUnknown(e.Task.TaskID),
			l.redactBrief(firstLine(e.Question), maxEscalationLine)), maxBriefText) + "\n"
		total += len(lines[i])
	}
	room := maxBriefTeam - len(head) - len(intro)
	if page.Next != "" {
		room -= len(more)
	}
	n := len(lines)
	if total > room {
		// The count takes at most 10 digits.
		room -= len(leftOut) - len("%d") + 10
		n, total = 0, 0
		for n < len(lines) && total+len(lines[n]) <= room {
			total += len(lines[n])
			n++
		}
	}
	for _, ln := range lines[:n] {
		b.WriteString(ln)
	}
	if n < len(lines) {
		fmt.Fprintf(b, leftOut, len(lines)-n)
	}
	if page.Next != "" {
		b.WriteString(more)
	}
}

// age is the time since created in whole minutes, hours or days; a time
// not given or in the future is unknown.
func age(now, created time.Time) string {
	d := now.Sub(created)
	switch {
	case created.IsZero() || d < 0:
		return "an unknown time"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d/time.Hour))
	}
	return fmt.Sprintf("%d days", int(d/(24*time.Hour)))
}

// briefHandled is what the launcher did on messages without a turn since
// the last turn started, from the mechanics log: one line per action, the
// newest kept at the bound with a line counting the rest. The last turn's
// start is the last record of the turn log; when it is not known, the part
// says it lists the log's tail. The part, its heading and its notice
// included, holds at most maxBriefTeam bytes.
func (l *TurnLoop) briefHandled(b *strings.Builder) {
	const head = "\n## Handled by the launcher without a turn\n\n"
	b.WriteString(head)
	since, known := lastTurnStart(l.Home)
	lines, reached, err := handledLines(l.Home, since, known)
	var intro string
	switch {
	case err != nil:
		fmt.Fprintf(b, "The launcher's mechanics log could not be read for the brief (%s): it is `%s`.\n",
			l.redactBrief(err.Error(), maxBriefText), MechanicsLogFile)
		return
	case !known:
		intro = fmt.Sprintf("The start of the last turn is not known, so these are the last actions in `%s`, oldest "+
			"first:\n\n", MechanicsLogFile)
	case len(lines) == 0 && reached:
		b.WriteString("Nothing since the last turn started.\n")
		return
	default:
		intro = fmt.Sprintf("Since the last turn started (%s), oldest first:\n\n", since.UTC().Format(time.RFC3339))
	}
	b.WriteString(intro)
	for i := range lines {
		lines[i] = l.redactBrief(lines[i], maxBriefText) + "\n"
	}
	// The notice takes at most its longest form, with a 10-digit count.
	room := maxBriefTeam - len(head) - len(intro)
	if !reached {
		room -= len(handledNotice(0, false))
	}
	total := 0
	for _, ln := range lines {
		total += len(ln)
	}
	from := 0
	if total > room {
		// The notice then counts the older actions left out: room for its
		// longest form, a 10-digit count.
		room = maxBriefTeam - len(head) - len(intro) - len(handledNotice(1_000_000_000, false))
		size := 0
		for from = len(lines); from > 0 && size+len(lines[from-1]) <= room; from-- {
			size += len(lines[from-1])
		}
	}
	if from > 0 || !reached {
		b.WriteString(handledNotice(from, reached))
	} else if len(lines) == 0 {
		b.WriteString("None.\n")
	}
	for _, ln := range lines[from:] {
		b.WriteString(ln)
	}
}

// handledNotice says how many older actions the bound left out, and
// whether actions before the log's tail were not read at all.
func handledNotice(dropped int, reached bool) string {
	unread := fmt.Sprintf("any actions before the last %d KiB of `%s` were not read", maxLogTail>>10, MechanicsLogFile)
	switch {
	case dropped > 0 && reached:
		return fmt.Sprintf("(%d older action(s) were left out at the brief's bound: `%s` has them.)\n", dropped,
			MechanicsLogFile)
	case dropped > 0:
		return fmt.Sprintf("(%d older action(s) were left out at the brief's bound, and %s.)\n", dropped, unread)
	}
	return "(" + strings.ToUpper(unread[:1]) + unread[1:] + ".)\n"
}

// lastTurnStart is the start of the turn log's last whole record. A
// coordinator's record has no size bound, so more of the log's end is read
// until it holds one. It runs at every turn, so it does not read a long log
// for a short record.
func lastTurnStart(home string) (time.Time, bool) {
	path := filepath.Join(home, filepath.FromSlash(TurnLogFile))
	for n := int64(maxLogTail); ; n *= 4 {
		tail, whole, err := readEnd(path, n)
		if err != nil {
			return time.Time{}, false
		}
		for _, line := range slices.Backward(strings.Split(tail, "\n")) {
			var r TurnRecord
			if json.Unmarshal([]byte(line), &r) == nil && !r.StartedAt.IsZero() {
				return r.StartedAt, true
			}
		}
		if whole {
			return time.Time{}, false
		}
	}
}

// handledLines are the mechanics log's actions at or after since (every
// one in the tail when since is not known), one line each, oldest first: a
// completed action with its result, and a started one without a completion
// as not completed. reached says the tail reaches back to since. A missing
// log has no actions.
func handledLines(home string, since time.Time, known bool) (lines []string, reached bool, err error) {
	tail, whole, err := readTail(filepath.Join(home, filepath.FromSlash(MechanicsLogFile)))
	if errors.Is(err, os.ErrNotExist) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	reached = whole
	var order []string
	byID := map[string]mechanicsEntry{}
	for _, raw := range strings.Split(tail, "\n") {
		var e mechanicsEntry
		if json.Unmarshal([]byte(raw), &e) != nil || e.ID == "" {
			continue
		}
		if known && e.At.Before(since) {
			reached = true
			continue
		}
		if _, seen := byID[e.ID]; !seen {
			order = append(order, e.ID)
		}
		// A completion follows its start, so the later line is the one kept.
		byID[e.ID] = e
	}
	for _, id := range order {
		lines = append(lines, handledLine(byID[id]))
	}
	return lines, reached, nil
}

// handledLine is one action of the mechanics log in a sentence: its time
// and result first, so the bound on a line cuts its message ids, not them.
func handledLine(e mechanicsEntry) string {
	ids := make([]string, len(e.Messages))
	for i, m := range e.Messages {
		ids[i] = m.ID
	}
	msgs := "messages " + strings.Join(ids, ", ")
	if len(ids) == 0 {
		msgs = "no message"
	}
	set := orUnknown(e.Set)
	var what string
	switch {
	case e.Action == "confirm-delivery":
		what = "confirmed the delivery of attempt " + orUnknown(e.Attempt)
	case e.Action == "acknowledge" && e.Acknowledgement == ackDelivery:
		what = "acknowledged a confirmed delivery of attempt " + orUnknown(e.Attempt)
	case e.Action == "escalate":
		what = fmt.Sprintf("raised the escalation of stuck set %q", set)
	case e.Action == "acknowledge" && e.Acknowledgement == ackStuckSet:
		what = fmt.Sprintf("acknowledged stuck set %q, whose messages wait for its escalation", set)
	default:
		what = orUnknown(e.Action)
	}
	if e.Escalation != "" {
		what += " (escalation " + e.Escalation + ")"
	}
	result := "not completed, the launcher stopped before its answer"
	if e.Phase == mechanicsCompleted {
		result = orUnknown(e.Result)
	}
	at := "at an unknown time"
	if !e.At.IsZero() {
		at = e.At.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("- %s, %s: %s; %s.", at, result, what, msgs)
}

// readTail is the last maxLogTail bytes of the file at path, as readEnd.
func readTail(path string) (string, bool, error) { return readEnd(path, maxLogTail) }

// readEnd is the last n bytes of the file at path, from the first whole line
// in them; whole says it is the whole file.
func readEnd(path string, n int64) (string, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", false, err
	}
	off := max(info.Size()-n, 0)
	buf := make([]byte, info.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && !errors.Is(err, io.EOF) {
		return "", false, err
	}
	s := string(buf)
	if off > 0 {
		_, s, _ = strings.Cut(s, "\n")
	}
	return s, off == 0, nil
}
