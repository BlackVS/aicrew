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
	NameNotEnsured = "name_not_ensured" // no name: the registration was refused or not answered
	SessionNotLeft = "session_not_left" // the name was ensured, the session join entered was not left
)

// The hub name's outcomes in join's report.
const (
	JoinNameEnsured   = "ensured"    // ensured with join's own session
	JoinNameNone      = "none"       // a refusal after which the member goes on without a name
	JoinNameNotYet    = "not_yet"    // not ensured: the rerun tries again
	JoinNameNextStart = "next_start" // a session is recorded: the launcher ensures at its next start
	JoinNameWaiting   = "waiting"    // the check blocks the home: no entry yet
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
	if _, _, err := LoadState(home); err != nil {
		return &JoinHubName{State: JoinNameNotYet}, &skillsFailure{NameNotEnsured,
			"the home's session record cannot be read, so join enters no session for the hub name: " +
				oneLine(err.Error(), maxRecordText) + rerun}
	}
	conv, err := j.skills.Open(ctx, home)
	if err != nil {
		var left *leaveFirst
		switch {
		case errors.As(err, &left):
			return &JoinHubName{State: JoinNameNotYet, Session: left.session}, &skillsFailure{NameNotEnsured,
				"the hub name was not ensured: " + oneLine(err.Error(), maxRecordText) + "; " + left.step(home)}
		case codeOf(err) == "session_active":
			return &JoinHubName{State: JoinNameNotYet}, &skillsFailure{NameNotEnsured,
				"the hub name was not ensured: a member of this home holds a session in the team, and its launcher " +
					"ensures the name at its start; rerun `" + joinRerun(home) + "` when it has started"}
		}
		return &JoinHubName{State: JoinNameNotYet}, &skillsFailure{NameNotEnsured,
			"the hub name was not ensured: join could not enter the team: " + oneLine(err.Error(), maxRecordText) + rerun}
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
		line := n.Address
		switch n.Key {
		case keyMade:
			line += ", its key made and the home bound"
		case keyKept:
			line += ", its key kept and the home bound"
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
	case JoinNameNone, JoinNameNotYet:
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
