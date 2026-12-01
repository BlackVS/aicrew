package agent

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
)

// turnCause is one message a coordinator's turn was started for, with its
// rows in docs/DESIGN-COORDINATOR-TURNS.md, section 2.1 (section 7): one
// per subject for an action.needed message, and the message's own for the
// other kinds. A message the brief did not read (past its ten) has its
// kind alone.
type turnCause struct {
	Message string `json:"message"`
	Kind    string `json:"kind"`
	// Unread says the brief did not read the message, so it has no rows.
	Unread   bool           `json:"unread,omitempty"`
	Subjects []causeSubject `json:"subjects,omitempty"`
	// Row is a lifecycle message's or a member's message's row. A
	// lifecycle message is L3, L6 or L10 by its fields, and `lifecycle`
	// otherwise: its transition is named from increment 4a on.
	Row string `json:"row,omitempty"`
	// SenderRole is a lifecycle sender's role in the team, "not read" when
	// the members could not be read (the row then names L10 too), and "not
	// a member" when they were read without it; it tells L10.
	SenderRole string `json:"sender_role,omitempty"`
}

// causeSubject is one subject of an action.needed message.
type causeSubject struct {
	Kind  string      `json:"kind"`
	Needs []string    `json:"needs,omitempty"`
	Task  *TaskRef    `json:"task,omitempty"`
	Row   string      `json:"row,omitempty"`
	Board *boardCause `json:"board,omitempty"`
}

// boardCause is a board subject's change. CountsRead is false and always
// written: the launcher reads neither the team's READY tasks nor its free
// workers, so the row is "A7 or A8" and a count of board causes is an
// upper bound on A7 (increment 6 adds the reads).
type boardCause struct {
	From       string `json:"from,omitempty"`
	To         string `json:"to,omitempty"`
	CountsRead bool   `json:"counts_read"`
}

// Rows the launcher cannot tell apart from what it read.
const (
	rowBoard        = "A7 or A8"
	rowMergedUnread = "A1, A2, A12 or A13"
	rowMergedOther  = "A12 or A13"
	rowPrePush      = "A3 or A6"
	rowLifecycle    = "lifecycle"
	senderNotRead   = "not read"
	senderNotMember = "not a member"
)

// causesOf are the causes of a turn started for pending: from the brief's
// messages msgs, the team's open attempts open (nil when not read) and the
// launcher's delivery checks. The admitted messages come first, then each
// message the brief carried that arrived after the turn was admitted (hands
// review of #299): the brief reads the inbox itself. Section 5.1 and the
// stop still compare the admitted messages alone. The members are read
// once, and only when a lifecycle message names its sender.
func (l *TurnLoop) causesOf(ctx context.Context, pending []PendingMessage, msgs []inboxMessage, open *OpenAttempts,
	deliveries map[string]*deliveryCheck) []turnCause {
	read := make(map[string]inboxMessage, len(msgs))
	for _, m := range msgs {
		read[m.ID] = m
	}
	order := make([]PendingMessage, 0, len(pending)+len(msgs))
	order = append(order, pending...)
	for _, m := range msgs {
		if !slices.Contains(pendingIDs(pending), m.ID) {
			order = append(order, PendingMessage{ID: m.ID, Kind: m.Kind})
		}
	}
	var roles map[string]string
	rolesRead := false
	causes := make([]turnCause, 0, len(order))
	for _, p := range order {
		m, ok := read[p.ID]
		if !ok {
			causes = append(causes, turnCause{Message: p.ID, Kind: p.Kind, Unread: true})
			continue
		}
		c := turnCause{Message: m.ID, Kind: m.Kind}
		switch m.Kind {
		case "action.needed":
			if m.Action != nil {
				for _, s := range m.Action.Subjects {
					c.Subjects = append(c.Subjects, subjectCause(s, open, deliveries))
				}
			}
		case "lifecycle":
			if m.SenderAgentID != "" && !rolesRead {
				roles, rolesRead = l.memberRoles(ctx), true
			}
			c.Row, c.SenderRole = lifecycleRow(m, roles)
		case "message":
			c.Row = "message"
		}
		causes = append(causes, c)
	}
	return causes
}

// memberRoles are the team's members' roles by agent id, nil when they
// could not be read.
func (l *TurnLoop) memberRoles(ctx context.Context) map[string]string {
	ans := l.Host.Do(ctx, StepCall{Version: 1, Op: "members"})
	var team TeamMembers
	if !ans.OK || json.Unmarshal(ans.Result, &team) != nil {
		return nil
	}
	roles := make(map[string]string, len(team.Members))
	for _, m := range team.Members {
		roles[m.AgentID] = m.Role
	}
	return roles
}

// lifecycleRow is a lifecycle message's row from its fields alone: L10
// when its sender is another coordinator, L3 for an answered escalation,
// L6 for an operator's note, and `lifecycle` otherwise. No producer's text
// is matched.
func lifecycleRow(m inboxMessage, roles map[string]string) (row, senderRole string) {
	if m.SenderAgentID != "" {
		senderRole = senderNotRead
		if roles != nil {
			if senderRole = roles[m.SenderAgentID]; senderRole == "" {
				senderRole = senderNotMember
			}
		}
	}
	row = rowLifecycle
	switch {
	case senderRole == "coordinator":
		return "L10", senderRole
	case m.Escalation != nil:
		row = "L3"
	case m.Operator != nil:
		row = "L6"
	}
	if senderRole == senderNotRead {
		// The sender may be another coordinator, which would make it L10.
		row = "L10 or " + row
	}
	return row, senderRole
}

func subjectCause(s actionSubject, open *OpenAttempts, deliveries map[string]*deliveryCheck) causeSubject {
	c := causeSubject{Kind: s.Kind, Needs: s.Needs, Task: s.Task}
	switch s.Kind {
	case deliverySubjectKind:
		c.Row = pullRow(s, open, deliveries)
	case "board":
		c.Row, c.Board = rowBoard, &boardCause{}
		if s.Board != nil {
			c.Board.From, c.Board.To = s.Board.From, s.Board.To
		}
	case "blocked":
		c.Row = "A9"
	case "automation":
		c.Row = "A10"
	case "review_pickup":
		c.Row = "A11"
	}
	return c
}

// pullRow is a pull subject's row by its needs; several needs that fall in
// different rows give them all.
func pullRow(s actionSubject, open *OpenAttempts, deliveries map[string]*deliveryCheck) string {
	var rows []string
	add := func(r string) {
		if !slices.Contains(rows, r) {
			rows = append(rows, r)
		}
	}
	for _, n := range s.Needs {
		switch n {
		case deliveryNeed:
			add(mergedRow(s, open, deliveries))
		case "review", "ci":
			add("A3")
		case "pre_push":
			add(rowPrePush)
		case "gates":
			add("A4")
		case "closed", "reopened":
			add("A5")
		}
	}
	return strings.Join(rows, " and ")
}

// mergedRow tells a merge's row as the delivery check's classify does: the
// accepted result's own pull request is A1, or A2 once its check was
// handed to a turn; another pull request of an accepted attempt is A13; an
// open attempt not yet accepted is A12.
func mergedRow(s actionSubject, open *OpenAttempts, deliveries map[string]*deliveryCheck) string {
	if open == nil {
		return rowMergedUnread
	}
	a := acceptedAttempt(open, s.AttemptID)
	switch {
	case a != nil && s.Pull != nil && samePull(s.Pull.URL, a.LatestResult):
		if c := deliveries[s.AttemptID]; c != nil && c.Handed {
			return "A2"
		}
		return "A1"
	case a != nil:
		return "A13"
	case openAttempt(open, s.AttemptID):
		return "A12"
	}
	return rowMergedOther
}

// changedNothing is section 5.1's result for a coordinator's turn: Why
// names the condition that decided it, and Steps the turn's steps and, when
// condition 4 looked at it, those of the turn before it on the same
// messages.
type changedNothing struct {
	Result bool   `json:"result"`
	Why    string `json:"why"`
	// Steps is absent when the count is unknown: a turn found running at a
	// restart.
	Steps       *int `json:"steps,omitempty"`
	StepsBefore *int `json:"steps_before,omitempty"`
}

// Why a turn did or did not change nothing.
const (
	whyNotMessages = "not started by unacknowledged messages" // condition 1
	whyNotRead     = "the pending read after the turn failed"
	whyPaused      = "the member or its team was paused"
	whyNotEnded    = "the turn did not end"                                       // condition 2
	whyAcked       = "a message it was started for was acknowledged"              // condition 3
	whyFirstStep   = "it took a step, and no turn before it on the same messages" // condition 4
	whyNoStep      = "it took no step"
	whySecond      = "the turn before it on the same messages also acknowledged none"
)

// noChange is section 5.1 for a turn on admitted, from the count u as it
// was before the turn was counted, the turn's record and the pending read
// after it (read false when that read failed). countable says the turn was
// started by unacknowledged messages; stopping that the loop is ending.
func noChange(u *unackedState, rec TurnRecord, admitted, after []PendingMessage, countable, read,
	stopping bool) changedNothing {
	steps := rec.Steps
	r := changedNothing{Steps: &steps}
	if !countable || len(admitted) == 0 {
		r.Why = whyNotMessages
		return r
	}
	same := sameMessages(u, pendingIDs(admitted))
	r.StepsBefore = stepsBefore(u, same)
	switch {
	case !read:
		r.Why = whyNotRead
		return r
	}
	stuck := pendingIDs(admitted)
	if u != nil {
		stuck = u.Stuck
	}
	if anyMissing(stuck, pendingIDs(after)) || anyMissing(pendingIDs(admitted), pendingIDs(after)) {
		r.Why = whyAcked
		return r
	}
	if !countedOutcome(rec, stopping) {
		r.Why = whyNotEnded
		return r
	}
	switch {
	case rec.Steps == 0:
		r.Result, r.Why = true, whyNoStep
	case same:
		r.Result, r.Why = true, whySecond
	default:
		r.Why = whyFirstStep
	}
	return r
}

// sameMessages says the counted turn before was on the same messages: it
// was admitted with every one of ids, so a message that arrived since gets
// its own first turn (hands review of #299).
func sameMessages(u *unackedState, ids []string) bool {
	return u != nil && u.Turns > 0 && len(ids) > 0 && !anyMissing(ids, u.Messages)
}

// stepsBefore are the steps of the counted turn before, when it was on the
// same messages and its count is known.
func stepsBefore(u *unackedState, same bool) *int {
	if !same || len(u.Outcomes) == 0 {
		return nil
	}
	return u.Outcomes[len(u.Outcomes)-1].Steps
}

// countedOutcome says the turn ended: finished, cut by its own budget, or
// stopped by its time limit rather than by the loop.
func countedOutcome(rec TurnRecord, stopping bool) bool {
	return rec.Outcome == TurnFinished || (rec.Outcome == TurnStopped && !stopping) ||
		(rec.Outcome == TurnLimitReached && rec.LimitKind == "budget")
}

// acknowledgedOf are the ids among the causes that after no longer lists.
func acknowledgedOf(causes []turnCause, after []PendingMessage) []string {
	ids := []string{}
	left := pendingIDs(after)
	for _, c := range causes {
		if !slices.Contains(left, c.Message) {
			ids = append(ids, c.Message)
		}
	}
	return ids
}
