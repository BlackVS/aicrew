package agent

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

// The words for what the home's last contact with aicrewd says of its
// member, beside ready, blocked and restart_required. An entry aicrewd
// refused exits as blocked does; the other two are no failure.
const (
	// JoinEntryRefused: aicrewd refused the member's last entry.
	JoinEntryRefused = "entry_refused"
	// JoinNotInSession: the member holds no session, and no entry is
	// recorded since.
	JoinNotInSession = "not_in_session"
	// JoinEntryUnknown: the record does not say whether the member can enter.
	JoinEntryUnknown = "entry_unknown"
)

// The outcomes of the report that no launcher records.
const (
	entryNone       = "none"        // no contact yet
	entryUnreported = "unreported"  // the home's session record says other than its last contact
	entryUnreadable = "unreadable"  // a record that cannot be read
	entryClockAhead = "clock_ahead" // a record from later than this host's clock
	entryMade       = "made"        // join entered just now, and left
)

const (
	// clockSlack is how far ahead of the clock a record's time is taken.
	clockSlack = time.Minute
	// dueSlack is how late a planned contact may be: the request's own time
	// and a slow host.
	dueSlack = 2 * time.Minute
)

// EntryReport is check's view of the home's last contact with aicrewd. Its
// texts give the contact's time and never an age.
type EntryReport struct {
	// Status is ready or one of the three words above.
	Status  string     `json:"status"`
	Outcome string     `json:"outcome"`
	At      *time.Time `json:"at,omitempty"`
	Request string     `json:"request,omitempty"`
	Session string     `json:"session,omitempty"`
	Code    string     `json:"code,omitempty"`
	Cause   string     `json:"cause,omitempty"`
	Due     *time.Time `json:"due,omitempty"`
	// Unrecorded is why the home's record does not have join's last contact;
	// check may then say something else than this report.
	Unrecorded string `json:"unrecorded,omitempty"`
	// Line is the report as check prints it, NextAction included.
	Line       string `json:"line"`
	NextAction string `json:"next_action,omitempty"`
}

// readContact reads the home's session record and its last contact under
// one lock, so that the two are of one moment.
func readContact(home string) (st State, held bool, c Contact, found bool, err error) {
	if _, err := os.Stat(filepath.Dir(contactPath(home))); errors.Is(err, os.ErrNotExist) {
		return State{}, false, Contact{}, false, nil
	}
	unlock, err := lockRecord(home)
	if err != nil {
		return State{}, false, Contact{}, false, err
	}
	defer unlock()
	if st, held, err = loadState(home); err != nil {
		return State{}, false, Contact{}, false, err
	}
	c, found, err = loadContact(home)
	return st, held, c, found, err
}

// entryReport is what the home's last contact says at now. It asks aicrewd
// nothing.
func entryReport(home string, doc *agentDoc, now time.Time) *EntryReport {
	st, held, c, found, err := readContact(home)
	return homeReport(home, doc, now, st, held, c, found, err)
}

// homeReport is what the contact c says beside the home's session record st.
// found and held say whether the home has the two, and err that one of them
// cannot be read.
func homeReport(home string, doc *agentDoc, now time.Time, st State, held bool, c Contact, found bool, err error) *EntryReport {
	start := startCommandFor(home, doc.wakeSettings(), doc.clients())
	ask := "to ask aicrewd, start the member (`" + start + "`)"
	// As the launcher's start does, a session of another agent or team is
	// taken for none.
	held = held && st.AgentID == str(doc.aicrew, "agent_id") && st.TeamID == str(doc.aicrew, "team_id")
	if !held && err == nil {
		// join enters only in a home that records no session.
		ask += " or run `" + joinRerun(home) + "`"
	}
	unknown := func(outcome, line string) *EntryReport {
		return &EntryReport{Status: JoinEntryUnknown, Outcome: outcome, Line: line + "; " + ask, NextAction: ask}
	}
	switch {
	case err != nil:
		return unknown(entryUnreadable, oneLine(err.Error(), 2*maxRecordText))
	case found && c.At.After(now.Add(clockSlack)):
		return unknown(entryClockAhead, "the time of the last contact with aicrewd, "+utcText(c.At)+", is ahead of this host's clock")
	case held && (!found || c.Session != st.SessionID):
		return unknown(entryUnreported, "the home records a session since "+utcText(st.UpdatedAt)+", and no launcher has reported on it")
	case found && !held && c.inSession():
		// The leave's line was lost, or the session record was removed.
		return unknown(entryUnreported, "a launcher was in session at "+utcText(c.At)+", the home records no session now, and none has reported why")
	case !found:
		return &EntryReport{Status: JoinNotInSession, Outcome: entryNone, Line: "no entry recorded yet; " + ask, NextAction: ask}
	}
	return contactReport(c, now, ask)
}

// joinEntryReport is entryReport for a join that asked aicrewd itself: made
// says it entered the team and left again, and contact is its last contact
// (Conversation.Contact). What aicrewd answered this join's entry is said
// from that contact, with its time. So is every other contact whose write
// failed: the record then has an older line, which can say in session when
// the leave after it was refused. A record that has another launcher's line
// stays the source: that line is true.
func joinEntryReport(home string, doc *agentDoc, now time.Time, made bool, contact func() (Contact, error)) *EntryReport {
	var last Contact
	var unrecorded error
	if contact != nil {
		last, unrecorded = contact()
	}
	var r *EntryReport
	switch {
	case made:
		at := last.At.UTC()
		r = &EntryReport{Status: JoinReady, Outcome: entryMade, At: &at, Request: askEntry,
			Line: "join entered the team and left it again at " + utcText(at)}
	case last.Outcome == contactRefused && last.Request == askEntry:
		r = contactReport(last, now, "")
	case unrecorded != nil && !anothersContact(unrecorded):
		st, held, err := LoadState(home)
		r = homeReport(home, doc, now, st, held, last, true, err)
	default:
		r = entryReport(home, doc, now)
	}
	if unrecorded != nil {
		r.Unrecorded = oneLine(unwritten(unrecorded), maxRecordText)
		r.Line += "; join's last contact with aicrewd, at " + utcText(last.At) + ", was not recorded (" + r.Unrecorded +
			"): `aicrew-agent check` does not show it"
	}
	return r
}

func utcText(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// contactReport is the report of one contact.
func contactReport(c Contact, now time.Time, ask string) *EntryReport {
	r := contactLine(c, now, ask)
	c.At, c.Due = c.At.UTC(), c.Due.UTC()
	r.Outcome, r.At, r.Request, r.Session, r.Code, r.Cause = c.Outcome, &c.At, c.Request, c.Session, c.Code, c.Cause
	if !c.Due.IsZero() {
		r.Due = &c.Due
	}
	if r.NextAction != "" {
		r.Line += "; " + r.NextAction
	}
	return r
}

// contactLine is the status, the line and the step of one contact.
func contactLine(c Contact, now time.Time, ask string) *EntryReport {
	at := utcText(c.At)
	what := map[string]string{askEntry: "the entry", askResume: "the session's resume", askRefresh: "the session's refresh",
		askLeave: "the leave"}[c.Request]
	unknown := func(line string) *EntryReport {
		return &EntryReport{Status: JoinEntryUnknown, Line: line, NextAction: ask}
	}
	switch c.Outcome {
	case contactEntered, contactRefreshed:
		if now.After(c.Due.Add(dueSlack)) {
			return unknown("in session at " + at + ", and no launcher has reported since; the next contact was due at " + utcText(c.Due))
		}
		return &EntryReport{Status: JoinReady, Line: "in session, last contact with aicrewd at " + at}
	case contactLeft, contactEnded:
		lead := "not in session since " + at
		if c.Outcome == contactEnded {
			lead = "aicrewd ended the session, as the launcher learned at " + at
		}
		return &EntryReport{Status: JoinNotInSession, Line: lead + ", no entry recorded since", NextAction: ask}
	case contactRefused:
		line := "aicrewd refused " + what + " at " + at + ": " + c.Code
		if c.Request == askLeave {
			return unknown(line)
		}
		return &EntryReport{Status: JoinEntryRefused, Line: line, NextAction: refusedStep(c.Code)}
	case contactRetrying:
		if c.Code == "" {
			return unknown("aicrewd did not answer " + what + " at " + at)
		}
		return unknown("aicrewd put off " + what + " at " + at + ": " + c.Code)
	}
	return unknown("a cause on this host kept the launcher from " + what + " at " + at + ": " + c.Cause +
		" (the launcher's log has the text)")
}

// sayEntry gives the report the status of its last contact, and leaves the
// starts out of its warnings where that status advises none.
func (r *CheckReport) sayEntry() {
	if r.Status = withEntry(r.Status, r.Entry.Status); !StartAdvised(r.Status) {
		r.Warnings = r.facts
	}
}

// StartAdvised says whether a report of status advises a start of the
// member: not after a refused entry, since the start would be refused as that
// entry was, and the refusal has a step of its own. Every step of join and
// check that is such a start asks it.
func StartAdvised(status string) bool { return status != JoinEntryRefused }

// refusedStep is what a person does about a refusal: a fixed text for the
// codes that have a step here, and none for another code, whose own step
// from aicrewd is in the launcher's log.
func refusedStep(code string) string {
	switch code {
	case "role_forbidden":
		return "the agent has no place in the team, as after a removal: ask the operator"
	case "session_active":
		return "another launcher of this agent holds a session, or none does: then the session's token ends at most 8 hours after the " +
			"lost launcher last renewed the session or entered, and the member's service enters at its next try, waiting at most 5 minutes " +
			"between two (never at an older aicrewd); the operator ends the session earlier"
	}
	return "the launcher's log has aicrewd's own step"
}

// withEntry is the status of a home whose local state is local and whose
// last contact says entry: what a person does first comes first.
func withEntry(local, entry string) string {
	switch {
	case local == JoinBlocked, local == JoinRestartRequired && entry != JoinEntryRefused:
		return local
	}
	return entry
}
