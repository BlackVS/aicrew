package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// join's own ensure of the home's hub name (task R5, table b): when the
// home records no session, join enters one of its own, ensures the name
// with the proof it has just made, makes the key and the binding under the
// home's deny rule (R4's guard, keyAndBind), and leaves. Beside a session
// the home records, join uses no proof of its own and ensures nothing:
// the member's launcher ensures at its next start.

// The reasons a join reports when the hub name's step failed.
const (
	NameNotEnsured = "name_not_ensured" // no name: the registration, or the projects' read before it, was refused, or not answered
	SessionNotLeft = "session_not_left" // the name was ensured, the session join entered was not left
)

// The hub name's outcomes in join's report.
const (
	JoinNameEnsured   = "ensured"    // ensured with join's own session
	JoinNameNone      = "none"       // a refusal after which the member goes on without a name
	JoinNameNotYet    = "not_yet"    // not ensured: the rerun tries again
	JoinNameNextStart = "next_start" // a session is recorded: the launcher ensures at its next start
	JoinNameWaiting   = "waiting"    // the check blocks the home: no entry yet
	// JoinNameNotEntered: join entered no session for the name (a session
	// record it cannot use, or no entry); the join goes on.
	JoinNameNotEntered = "not_entered"
)

// JoinHubName is what join did about the home's hub name.
type JoinHubName struct {
	State   string `json:"state"`
	Name    string `json:"name,omitempty"`
	Address string `json:"address,omitempty"`
	// Key is the key step's outcome (HubNameRecord's Key).
	Key       string `json:"key,omitempty"`
	KeyDetail string `json:"key_detail,omitempty"`
	// BindError is aimem's line when the binding step failed.
	BindError  string `json:"bind_error,omitempty"`
	Code       string `json:"code,omitempty"`
	NextAction string `json:"next_action,omitempty"`
	// Session is the session join entered, or the one the home records.
	Session string `json:"session,omitempty"`
	// Detail is why join entered no session, with the step (not_entered), or
	// why it asked for no name in the session it entered (not_yet).
	Detail string `json:"detail,omitempty"`
}

// ReportLine is the line join's text report prints when this join asked for
// no name, so that check's section after it, which reads the home's record,
// is not taken for this join's work. It is made of n's JSON fields alone.
// It is empty for every other state: check's section and the report's
// instruction say those.
func (n *JoinHubName) ReportLine() string {
	const lead = "hub name: not ensured by this join: "
	switch n.State {
	case JoinNameNotEntered:
		return lead + n.Detail
	case JoinNameNextStart:
		return lead + "the home records session " + oneLine(n.Session, maxRecordText) + ", whose launcher ensures the name at its next start"
	}
	return ""
}

// nameClientOf is the client whose name a home's join ensures: claude when
// the home is for it, as a turns home always is, else its first client.
func nameClientOf(clients []string) string {
	if len(clients) == 0 || slices.Contains(clients, "claude") {
		return "claude"
	}
	return clients[0]
}

// ensureHubName is join's step. It returns what join did, and the failure
// to report instead of the home's readiness, if any.
func (j *joiner) ensureHubName(ctx context.Context) (*JoinHubName, *skillsFailure) {
	home := j.o.Home
	rerun := "; then rerun `" + joinRerun(home) + "`"
	if j.named != nil {
		// The skills' conversation, which join opened, ensured it.
		out := nameOutcome(*j.named, true, j.namedSession)
		fmt.Fprintln(j.deps.Out, "Hub name: "+joinNameLine(out))
		if out.State == JoinNameNotYet {
			return out, &skillsFailure{NameNotEnsured, "the hub name was not ensured: " + joinNameLine(out) + rerun}
		}
		return out, nil
	}
	// Before the entry, nothing stops the join: a home that passed before
	// R5 passes (table b). The report says why no name was asked, with the
	// step.
	notEntered := func(session, detail string) (*JoinHubName, *skillsFailure) {
		// The parts that come from outside are bounded where they are
		// added; the whole is not cut, since it ends with the step.
		out := &JoinHubName{State: JoinNameNotEntered, Session: session, Detail: oneLine(detail, len(detail))}
		fmt.Fprintln(j.deps.Out, "Hub name: "+joinNameLine(out))
		return out, nil
	}
	if _, _, err := LoadState(home); err != nil {
		return notEntered("", "the home's session record cannot be read, so join enters no session for it: "+
			oneLine(err.Error(), maxRecordText)+"; the member's launcher reads the same record before it starts, "+
			"so repair that first, then rerun `"+joinRerun(home)+"`")
	}
	conv, err := j.skills.Open(ctx, home)
	if j.entered, j.contact = false, conv.Contact; err != nil {
		var left *leaveFirst
		var refused *projectsRefused
		switch {
		case errors.As(err, &refused):
			// The entry was taken: as for a name that is refused, the step fails.
			detail := "aicrewd refused the read of the team's projects after join's entry: " + refused.refusal.Code
			if next := refused.refusal.NextAction; next != "" {
				detail += " (" + strings.TrimSuffix(next, ".") + ")"
			}
			out := &JoinHubName{State: JoinNameNotYet, Code: oneLine(refused.refusal.Code, maxRecordText), Detail: oneLine(detail, 2*maxRecordText)}
			step := rerun
			if errors.As(err, &left) {
				out.Session = left.session
				step = "; the session " + left.session + " that join entered was not left; " + left.step(home)
			}
			fmt.Fprintln(j.deps.Out, "Hub name: "+joinNameLine(out))
			return out, &skillsFailure{NameNotEnsured, "the hub name was not ensured: " + out.Detail + step}
		case errors.As(err, &left):
			return notEntered(left.session, oneLine(err.Error(), maxRecordText)+"; "+left.step(home))
		case codeOf(err) == "session_active":
			return notEntered("", "a member of this home holds a session in the team, and its launcher ensures "+
				"the name at its start")
		}
		next := lostEntry(err) + "; the launcher's next start, or a rerun of `" + joinRerun(home) + "`, ensures the name"
		return notEntered("", "join could not enter the team: "+oneLine(err.Error(), maxRecordText)+next)
	}
	if conv.Close == nil {
		// A session the home records: join uses no proof of its own.
		fmt.Fprintln(j.deps.Out, "Hub name: the home records session "+conv.SessionID+"; its launcher ensures the name at its next start.")
		return &JoinHubName{State: JoinNameNextStart, Session: conv.SessionID}, nil
	}
	var rec HubNameRecord
	asked := false
	if conv.Name != nil {
		rec, asked = conv.Name(ctx)
	}
	lerr := conv.Close(context.WithoutCancel(ctx))
	j.entered = lerr == nil
	out := nameOutcome(rec, asked, conv.SessionID)
	fmt.Fprintln(j.deps.Out, "Hub name: "+joinNameLine(out))
	if lerr != nil {
		step := "end it with `aicrew-agent session leave --home " + ShellArg(absHome(home)) + "`" + rerun
		if errors.Is(lerr, errTakenOver) {
			step = (&leaveFirst{session: conv.SessionID, starting: true}).step(home)
		}
		said := "the session " + conv.SessionID + " that join entered for the hub name was not left: " +
			oneLine(lerr.Error(), maxRecordText) + "; " + step
		if out.State == JoinNameEnsured {
			return out, &skillsFailure{SessionNotLeft, "the hub name " + out.Name + " is ensured, but " + said}
		}
		return out, &skillsFailure{NameNotEnsured, "the hub name was not ensured (" + joinNameLine(out) + "), and " + said}
	}
	if out.State == JoinNameNotYet {
		return out, &skillsFailure{NameNotEnsured, "the hub name was not ensured: " + joinNameLine(out) + rerun}
	}
	return out, nil
}

// nameOutcome is an ensure's record as join reports it.
func nameOutcome(rec HubNameRecord, asked bool, session string) *JoinHubName {
	out := &JoinHubName{Session: session}
	switch {
	case !asked:
		out.State = JoinNameNotYet
	case rec.Name != "":
		out.State, out.Name, out.Address = JoinNameEnsured, rec.Name, rec.Address
		out.Key, out.KeyDetail, out.BindError = rec.Key, rec.KeyDetail, rec.BindError
	case isDefinitive(rec.Code):
		out.State, out.Code, out.NextAction = JoinNameNone, rec.Code, rec.NextAction
	default:
		out.State, out.Code, out.NextAction = JoinNameNotYet, rec.Code, rec.NextAction
	}
	return out
}

// joinNameLine is the hub name's outcome as join prints it.
func joinNameLine(n *JoinHubName) string {
	switch n.State {
	case JoinNameEnsured:
		line, bound := n.Address, ""
		if n.BindError == "" {
			bound = " and the home bound"
		}
		switch n.Key {
		case keyMade:
			line += ", its key made" + bound
		case keyKept:
			line += ", its key kept" + bound
		case keyWaiting:
			line += "; its key waits for the home's deny rule for the key files"
		case keyNotClient:
			line += "; no key or binding for this client"
		case keyFailed:
			line += "; the key step failed (the next start tries again): " + n.KeyDetail
		case keyNotRegular:
			line += "; the key file is not a regular file: " + n.KeyDetail
		}
		if n.BindError != "" {
			line += "; the binding step failed (the next start tries again): " + n.BindError
		}
		return oneLine(line, 2*maxRecordText)
	case JoinNameNotEntered:
		return "not ensured: " + n.Detail
	case JoinNameNone, JoinNameNotYet:
		if n.Detail != "" {
			return "not ensured: " + n.Detail
		}
		if n.Code == "" {
			return "not ensured"
		}
		line := "not ensured: " + n.Code
		if n.NextAction != "" {
			line += " (" + strings.TrimSuffix(n.NextAction, ".") + ")"
		}
		return oneLine(line, 2*maxRecordText)
	}
	return n.State
}
