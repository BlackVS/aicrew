package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/filelock"
)

// withEntries makes r's conversation a real entry against s.
func (r *skillsRun) withEntries(t *testing.T, s *entryStub) *skillsRun {
	r.supports, r.installedOK = true, true
	r.open = func(ctx context.Context, home string) (Conversation, error) {
		e := s.engine(t, home)
		return enterConversation(ctx, home, "", e, e.Crew.(SessionReader))
	}
	return r
}

// join says when its last contact is not in the home's record, for each
// reason why it is not: check then says something else than join. The status
// stays what aicrewd answered.
func TestJoinSaysThatItsContactIsNotRecorded(t *testing.T) {
	const removed = `{"code":"role_forbidden","message":"m"}`
	begin := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	older := Contact{At: begin.Add(-time.Hour), Outcome: contactLeft, Request: askLeave, Session: "s-0"}
	noSpace := func(*testing.T, string, *entryStub) func() {
		return swap(&contactRename, func(string, string) error { return errNoSpace })
	}
	for _, tc := range []struct {
		name string
		stub entryStub
		// begins runs before join, and what it returns at the end of it.
		begins func(t *testing.T, home string, s *entryStub) func()
		// join's report, and then check's.
		status, outcome string
		why             string
		check           string
	}{
		{"the write fails", entryStub{entry: always(403, removed)}, noSpace, JoinEntryRefused, contactRefused,
			"no space", contactLeft},
		{"the write fails, and aicrewd was not reached", entryStub{challenge: always(502, badGateway)}, noSpace, JoinEntryUnknown, contactRetrying,
			"no space", contactLeft},
		{"the write fails, over a file that is no record", entryStub{entry: always(403, removed)}, func(t *testing.T, home string, s *entryStub) func() {
			rawContact(t, home, "no record")
			return noSpace(t, home, s)
		}, JoinEntryRefused, contactRefused, "no space", entryUnreadable},
		{"the write fails, and there is no record", entryStub{entry: always(403, removed)}, func(t *testing.T, home string, s *entryStub) func() {
			if err := os.Remove(contactPath(home)); err != nil {
				t.Error(err)
			}
			return noSpace(t, home, s)
		}, JoinEntryRefused, contactRefused, "no space", entryNone},
		{"the home records another session", entryStub{entry: func(s *entryStub, _ int) (int, string) { return 403, removed }},
			func(t *testing.T, home string, _ *entryStub) func() {
				atTheWrite(t, func() {
					if err := putRecord(home, State{AgentID: "agent-other", SessionID: "s-9"}); err != nil {
						t.Error(err)
					}
				})
				return func() {}
			}, JoinEntryRefused, contactRefused, errContactOther.Error(), contactLeft},
		{"another launcher's line is later", entryStub{entry: always(403, removed)},
			func(t *testing.T, home string, s *entryStub) func() {
				atTheWrite(t, func() {
					putContact(t, home, Contact{At: s.now.Add(time.Second), Outcome: contactRetrying, Request: askEntry})
					s.now = s.now.Add(2 * time.Second)
				})
				return func() {}
			}, JoinEntryRefused, contactRefused, errContactLater.Error(), contactRetrying},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := setupJoin(t)
			home := env.opts().Home
			s := tc.stub
			r := (&skillsRun{}).withEntries(t, &s)
			open, end := r.open, func() {}
			r.open = func(ctx context.Context, home string) (Conversation, error) {
				putContact(t, home, older)
				end = tc.begins(t, home, &s)
				return open(ctx, home)
			}
			rep := env.joinSkills(t, r)
			end()
			got := rep.Check.Entry
			if rep.Status != tc.status || got.Status != tc.status || got.Outcome != tc.outcome || got.Unrecorded != tc.why {
				t.Fatalf("join %s, its entry %+v", rep.Status, got)
			}
			said := ", was not recorded (" + tc.why + "): `aicrew-agent check` does not show it"
			if !strings.HasSuffix(got.Line, said) || strings.Count(got.Line, "join's last contact with aicrewd, at 2026-12-22T10:0") != 1 {
				t.Fatalf("the line: %s", got.Line)
			}
			doc, _, err := readAgentDoc(home)
			if err != nil {
				t.Fatal(err)
			}
			if c := entryReport(home, &doc, time.Now()); c.Outcome != tc.check || c.Unrecorded != "" {
				t.Fatalf("check says %+v", c)
			}
		})
	}

	// Entered and left again, and the leave is not recorded: ready as it is.
	home, at := t.TempDir(), begin
	made := joinEntryReport(home, testDoc(t, "a1", "t1"), at.Add(time.Minute), true, func() (Contact, error) {
		return Contact{At: at, Outcome: contactLeft, Request: askLeave, Session: "s1"}, errors.Join(errNoSpace, errors.New("a second\nline"))
	})
	if made.Status != JoinReady || made.Outcome != entryMade || made.Unrecorded != "no space; a secondline" || strings.ContainsAny(made.Line, "\n") ||
		!strings.HasPrefix(made.Line, "join entered the team and left it again at 2026-12-22T10:00:00Z; join's last contact with aicrewd, at 2026-12-22T10:00:00Z, was not") {
		t.Fatalf("entered and left: %+v", made)
	}
}

// A write that failed and that a later one of the same join made good is not
// reported: the record has join's last contact.
func TestJoinSaysNothingOfAContactMadeGood(t *testing.T) {
	env := setupJoin(t)
	s := &entryStub{challenge: func(s *entryStub, n int) (int, string) {
		if n == 1 {
			return 502, badGateway
		}
		return aChallenge(s, n)
	}, entry: always(403, `{"code":"role_forbidden","message":"m"}`)}
	r := (&skillsRun{}).withEntries(t, s)
	writes := 0
	rename := contactRename
	defer swap(&contactRename, func(from, to string) error {
		if writes++; writes == 1 {
			return errNoSpace
		}
		return rename(from, to)
	})()
	rep := env.joinSkills(t, r)
	if writes != 2 || rep.Status != JoinEntryRefused || rep.Check.Entry.Unrecorded != "" || strings.Contains(rep.Check.Entry.Line, "recorded") {
		t.Fatalf("after %d writes: %+v", writes, rep.Check.Entry)
	}
}

// join's time of a refusal is that of aicrewd's answer, as the record's is,
// however long join's own steps between the answer and its report take: here
// the answer's clock is days behind the report's.
func TestJoinGivesTheContactsOwnTime(t *testing.T) {
	env := setupJoin(t)
	s := &entryStub{entry: func(s *entryStub, _ int) (int, string) {
		s.now = s.now.Add(1234567890 * time.Nanosecond)
		return 409, `{"code":"session_active","message":"m"}`
	}}
	rep := env.joinSkills(t, (&skillsRun{}).withEntries(t, s))
	home := env.opts().Home
	doc, _, err := readAgentDoc(home)
	if err != nil {
		t.Fatal(err)
	}
	got, check, want := rep.Check.Entry, entryReport(home, &doc, time.Now()), lastContact(t, home).At
	if got.Status != JoinEntryRefused || !want.Equal(s.begin.Add(1234567890*time.Nanosecond)) || !got.At.Equal(want) || !check.At.Equal(want) {
		t.Fatalf("join says %s at %s, check at %s, the record %s", got.Status, got.At, check.At, want)
	}
	if got.Line != check.Line {
		t.Fatalf("join: %s\ncheck: %s", got.Line, check.Line)
	}
}

// asTheHomes gives a session that stays in the home's record the home's own
// agent and team: the tests' aicrewd for an engine has others than the one
// that join redeemed its code at.
func asTheHomes(t *testing.T, home string) {
	t.Helper()
	st, held, err := LoadState(home)
	doc, _, derr := readAgentDoc(home)
	if err != nil || derr != nil {
		t.Fatal(err, derr)
	}
	if !held {
		return
	}
	st.AgentID, st.TeamID = str(doc.aicrew, "agent_id"), str(doc.aicrew, "team_id")
	if err := putRecord(home, st); err != nil {
		t.Fatal(err)
	}
}

// join enters, its line says in session, and the leave after it ends in each
// way while its own line can be neither written nor put in place of the
// older one. join says what the leave's contact says, never the older line's
// in session. check has that line alone, so it says in session until the
// line is overdue, and not after.
func TestJoinOverALeaveThatIsNotRecorded(t *testing.T) {
	refusal := func(code string) error { return &Refusal{Status: 409, Code: code} }
	for _, leave := range []struct {
		name            string
		err             error
		status, outcome string
		line            string
	}{
		{"refused for open work", refusal("work_outstanding"), JoinEntryUnknown, contactRefused, "aicrewd refused the leave at "},
		{"refused with another code", refusal("role_forbidden"), JoinEntryUnknown, contactRefused, "aicrewd refused the leave at "},
		{"put off", &Refusal{Status: 429, Code: "rate_limited", Retryable: true}, JoinEntryUnknown, contactRetrying, "aicrewd put off the leave at "},
		{"not answered", unreachable(), JoinEntryUnknown, contactRetrying, "aicrewd did not answer the leave at "},
		{"ended", refusal("context_stale"), JoinNotInSession, contactEnded, "aicrewd ended the session, as the launcher learned at "},
		{"a cause on this host", errors.New("no request was made"), JoinEntryUnknown, contactLocal, "a cause on this host kept the launcher from the leave at "},
		{"taken", nil, JoinNotInSession, contactLeft, "not in session since "},
	} {
		for _, fault := range []string{"the lock is held", "the file cannot be replaced or removed"} {
			t.Run(leave.name+", "+fault, func(t *testing.T) {
				env, c := setupJoin(t), setupCrew(t)
				home := env.opts().Home
				defer swap(&contactPause, func() {})()
				r := &skillsRun{supports: true, installedOK: true}
				r.open = func(ctx context.Context, _ string) (Conversation, error) {
					e := c.engine(t)
					e.Cfg.Home = home
					e.Sleep = func(context.Context, time.Duration) error { return nil }
					reader := &projectsReader{SessionReader: e.Crew.(SessionReader), err: unreachable()}
					if leave.err != nil {
						e.Crew = &failingCrew{Crew: e.Crew.(*Crew), at: "leave", errs: slices.Repeat([]error{leave.err}, leaveAttempts)}
					}
					// The fault begins at the leave's line, the second one.
					lines, end := 0, func() {}
					create := contactCreate
					defer swap(&contactCreate, func(dir, pattern string) (*os.File, error) {
						if lines++; lines == 2 && fault == "the lock is held" {
							unlock, err := filelock.TryLock(recordLockPath(home))
							if err != nil {
								t.Fatal(err)
							}
							end = unlock
						} else if lines == 2 {
							file, gone := swap(&contactRename, func(string, string) error { return errNoSpace }), swap(&contactRemove, func(string) error { return errNoSpace })
							end = func() { file(); gone() }
						}
						return create(dir, pattern)
					})()
					// join forgets a session that it left: the lock is free then.
					e.Aimem = freeAtClose{e.Aimem, func() { end(); end = func() {} }}
					conv, err := enterConversation(ctx, home, c.cfg.AimemHub, e, reader)
					end()
					asTheHomes(t, home)
					return conv, err
				}
				rep := env.joinSkills(t, r)
				got := rep.Check.Entry
				if rep.Status != leave.status || got.Status != leave.status || got.Outcome != leave.outcome || got.Request != askLeave ||
					!strings.HasPrefix(got.Line, leave.line) || got.Unrecorded == "" || !strings.HasSuffix(got.Line, "): `aicrew-agent check` does not show it") {
					t.Fatalf("join %s, its entry %+v", rep.Status, got)
				}
				doc, _, err := readAgentDoc(home)
				if err != nil {
					t.Fatal(err)
				}
				older := lastContact(t, home)
				if older.Outcome != contactEntered {
					t.Fatalf("the record is not join's own entry: %+v", older)
				}
				if leave.err == nil {
					// The home has no session, so the older line is not taken.
					if chk := entryReport(home, &doc, time.Now()); chk.Status != JoinEntryUnknown || chk.Outcome != entryUnreported {
						t.Fatalf("check says %+v", chk)
					}
					return
				}
				if chk := entryReport(home, &doc, older.Due.Add(dueSlack)); chk.Status != JoinReady {
					t.Fatalf("check says before the line is overdue: %+v", chk)
				}
				if chk := entryReport(home, &doc, older.Due.Add(dueSlack+time.Nanosecond)); chk.Status != JoinEntryUnknown || !strings.Contains(chk.Line, "no launcher has reported since") {
					t.Fatalf("check says once the line is overdue: %+v", chk)
				}
			})
		}
	}
}

// join's own contact, whose write failed, is read beside the home's session
// record as check reads a line: an older line in the record changes nothing.
func TestJoinReadsItsContactBesideTheHomesSession(t *testing.T) {
	now := time.Now()
	entered := Contact{At: now, Outcome: contactEntered, Request: askEntry, Session: "s1", Due: now.Add(10 * time.Minute)}
	refused := Contact{At: now, Outcome: contactRefused, Request: askLeave, Session: "s1", Code: "work_outstanding"}
	for _, tc := range []struct {
		name            string
		last            Contact
		home            string // the session the home records; "-" for a record that cannot be read
		status, outcome string
	}{
		{"in session, and the home has the session", entered, "s1", JoinReady, contactEntered},
		{"in session, and the home has none", entered, "", JoinEntryUnknown, entryUnreported},
		{"in session, and the home has another", entered, "s2", JoinEntryUnknown, entryUnreported},
		{"in session, and the home's record cannot be read", entered, "-", JoinEntryUnknown, entryUnreadable},
		{"a refused leave, and the home has the session", refused, "s1", JoinEntryUnknown, contactRefused},
		{"a refused leave, and the home has another", refused, "s2", JoinEntryUnknown, entryUnreported},
		{"a refused leave, and the home's record cannot be read", refused, "-", JoinEntryUnknown, entryUnreadable},
		{"an entry not answered, and the home has none", Contact{At: now, Outcome: contactRetrying, Request: askEntry}, "", JoinEntryUnknown, contactRetrying},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			putContact(t, home, Contact{At: now.Add(-time.Second), Outcome: contactEntered, Request: askEntry, Session: "s1", Due: now.Add(10 * time.Minute)})
			switch tc.home {
			case "":
			case "-":
				if err := os.WriteFile(statePath(home), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			default:
				if err := putRecord(home, State{AgentID: "a1", TeamID: "t1", SessionID: tc.home}); err != nil {
					t.Fatal(err)
				}
			}
			r := joinEntryReport(home, testDoc(t, "a1", "t1"), now, false, func() (Contact, error) { return tc.last, errNoSpace })
			if r.Status != tc.status || r.Outcome != tc.outcome || r.Unrecorded != "no space" {
				t.Fatalf("%+v", r)
			}
		})
	}
}

// A contact of join's that was not written because the record is another
// launcher's: that launcher's line is true, so join says what it says.
func TestJoinBesideAnotherLaunchersLine(t *testing.T) {
	now := time.Now()
	for _, why := range []error{errContactOther, errContactLater} {
		for _, last := range []Contact{
			{At: now, Outcome: contactRefused, Request: askLeave, Session: "s1", Code: "work_outstanding"},
			{At: now, Outcome: contactRetrying, Request: askEntry},
		} {
			home := t.TempDir()
			if err := putRecord(home, State{AgentID: "a1", TeamID: "t1", SessionID: "s2"}); err != nil {
				t.Fatal(err)
			}
			putContact(t, home, Contact{At: now.Add(-time.Second), Outcome: contactEntered, Request: askEntry, Session: "s2", Due: now.Add(10 * time.Minute)})
			r := joinEntryReport(home, testDoc(t, "a1", "t1"), now, false, func() (Contact, error) { return last, why })
			if r.Status != JoinReady || r.Session != "s2" || r.Unrecorded != why.Error() {
				t.Errorf("%s beside %v: %+v", last.Request, why, r)
			}
		}
	}
}

// freeAtClose runs free before the home's aimem closes a session.
type freeAtClose struct {
	Aimem
	free func()
}

func (a freeAtClose) Close(ctx context.Context, session string) error {
	a.free()
	return a.Aimem.Close(ctx, session)
}

// Why a contact was not written, for every step of the write: the operation
// and the reason, and never a path, also where the paths alone would fill
// the report's bound.
func TestWhyAContactIsNotRecorded(t *testing.T) {
	home := filepath.Join(`/homes`, strings.Repeat("long/", 200), "member")
	file, reason := contactPath(home), errors.New("Access is denied.")
	at := func(op string) error { return &os.PathError{Op: op, Path: file, Err: reason} }
	rename := &os.LinkError{Op: "rename", Old: file + ".new", New: file, Err: reason}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"the state directory", at("mkdir"), "mkdir: Access is denied."},
		{"the staged file", at("open"), "open: Access is denied."},
		{"its content, and its close", errors.Join(at("write"), at("close")), "write: Access is denied.; close: Access is denied."},
		{"the lock is held", filelock.ErrBusy, "the home's session record is locked"},
		{"the lock's file", at("open"), "open: Access is denied."},
		{"the lock itself", errors.New("no locks available"), "no locks available"},
		{"the session record's file", at("read"), "read: Access is denied."},
		{"the session record's content", &notSessionRecord{path: statePath(home)}, "the home's session record is not one that the launcher writes"},
		{"the rename", rename, "rename: Access is denied."},
		{"the rename, and the older line's removal", errors.Join(rename, at("remove")), "rename: Access is denied.; remove: Access is denied."},
		{"the staged file, and then the lock", errors.Join(errors.Join(at("write"), nil), filelock.ErrBusy), "write: Access is denied.; the home's session record is locked"},
		{"another session", errContactOther, errContactOther.Error()},
		{"a later line", errContactLater, errContactLater.Error()},
	} {
		if got := unwritten(tc.err); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		r := joinEntryReport(t.TempDir(), testDoc(t, "a1", "t1"), time.Now(), true, func() (Contact, error) {
			return Contact{At: time.Now(), Outcome: contactLeft, Request: askLeave, Session: "s1"}, tc.err
		})
		if r.Unrecorded != tc.want {
			t.Errorf("%s: join's report says %q", tc.name, r.Unrecorded)
		}
	}
	// A text of the system's that is no file error is bounded and one line in
	// join's report, as the others are.
	r := joinEntryReport(t.TempDir(), testDoc(t, "a1", "t1"), time.Now(), true, func() (Contact, error) {
		return Contact{At: time.Now(), Outcome: contactLeft, Request: askLeave, Session: "s1"},
			errors.New("no locks\n" + strings.Repeat("available ", maxRecordText))
	})
	if !strings.HasPrefix(r.Unrecorded, "no locksavailable ") || len(r.Unrecorded) != maxRecordText || strings.Contains(r.Line, "\n") {
		t.Errorf("the lock's own error, long and with a line end: %q", r.Line)
	}
	// The session record's real error, through the writer. Its own text is
	// what check, join's hub name line and the launcher's log print.
	broken := t.TempDir()
	if err := os.MkdirAll(filepath.Join(broken, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	left := Contact{At: time.Now(), Outcome: contactLeft, Request: askLeave, Session: "s1"}
	for _, content := range []string{"{not json", `{"version": 2, "session_id": "s1"}`, `{"version": 1}`} {
		if err := os.WriteFile(statePath(broken), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		err := saveContact(broken, "", time.Time{}, time.Now, left)
		if want := filepath.Join(broken, "state", "aicrew-session.json") + " is not a session record"; err == nil || err.Error() != want {
			t.Errorf("%s: the error's text is %v, want %s", content, err, want)
		} else if got := unwritten(err); got != "the home's session record is not one that the launcher writes" {
			t.Errorf("%s: %q", content, got)
		}
	}
	// The real errors of the operating system, through the writer.
	env := t.TempDir()
	if err := os.MkdirAll(contactPath(env)+"/in the way", 0o700); err != nil {
		t.Fatal(err)
	}
	defer swap(&contactPause, func() {})()
	err := saveContact(env, "", time.Time{}, time.Now, left)
	if got := unwritten(err); !strings.HasPrefix(got, "rename: ") || strings.Contains(got, filepath.Base(env)) || strings.Contains(got, "aicrew-contact") {
		t.Errorf("a directory in the record's place: %q", got)
	}
}

// projectsReader answers the read of the team's projects with err, once set.
type projectsReader struct {
	SessionReader
	err error
}

func (r *projectsReader) Read(ctx context.Context, token, path string) (json.RawMessage, error) {
	if r.err != nil && path == projectsPath {
		return nil, r.err
	}
	return r.SessionReader.Read(ctx, token, path)
}

// aicrewd takes join's entry for the hub name and refuses the read of the
// team's projects. The step failed: join is blocked, says the refusal with
// its code, and does not say that the entry was refused. The session is
// left, and the rerun completes the step once the read is allowed. A read
// that may be asked again, and a refused token, leave the step to the next
// start as before.
func TestJoinWithTheTeamsProjectsRefused(t *testing.T) {
	refused := &Refusal{Status: 403, Code: "role_forbidden", Message: "m", NextAction: "Ask the operator."}
	for _, tc := range []struct {
		name    string
		err     error
		leave   error
		blocked bool
	}{
		{name: "refused", err: refused, blocked: true},
		{name: "refused, and the leave is not answered", err: refused, leave: unreachable(), blocked: true},
		{name: "asked again", err: &Refusal{Status: 429, Code: "rate_limited", Retryable: true}},
		{name: "not answered", err: unreachable()},
		{name: "the token refused", err: &Refusal{Status: 401, Code: "invalid_token"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, c := setupJoin(t), setupCrew(t)
			reader := &projectsReader{err: tc.err}
			r := &skillsRun{supports: true, installedOK: true}
			r.open = func(ctx context.Context, home string) (Conversation, error) {
				e := c.engine(t) // its aimem stays that of its own home
				e.Cfg.Home = home
				e.Sleep = func(context.Context, time.Duration) error { return nil }
				reader.SessionReader = e.Crew.(SessionReader)
				if tc.leave != nil && reader.err != nil {
					e.Crew = &failingCrew{Crew: e.Crew.(*Crew), at: "leave", errs: []error{tc.leave, tc.leave, tc.leave, tc.leave, tc.leave, tc.leave}}
				}
				conv, err := enterConversation(ctx, home, c.cfg.AimemHub, e, reader)
				asTheHomes(t, home)
				conv.Name = func(context.Context) (HubNameRecord, bool) {
					return HubNameRecord{Name: "builder.crew", Address: "hub:builder.crew", Key: keyMade}, true
				}
				return conv, err
			}
			rep := env.joinSkills(t, r)
			entry, line := rep.Check.Entry, "aicrewd refused the read of the team's projects after join's entry: role_forbidden (Ask the operator)"
			if !tc.blocked {
				if rep.Status != JoinNotInSession || rep.Reason != "" || entry.Outcome != contactLeft || rep.HubName.State != JoinNameNotEntered {
					t.Fatalf("join %s/%s, its entry %+v, the name %+v", rep.Status, rep.Reason, entry, rep.HubName)
				}
				return
			}
			if rep.Status != JoinBlocked || rep.Reason != NameNotEnsured || !strings.Contains(rep.Instruction, "the hub name was not ensured: "+line) ||
				!strings.HasSuffix(rep.Instruction, "then rerun `"+joinRerun(env.opts().Home)+"`") {
				t.Fatalf("join %s/%s: %s", rep.Status, rep.Reason, rep.Instruction)
			}
			if !strings.Contains(env.out.String(), "Hub name: not ensured: "+line+"\n") || rep.HubName.State != JoinNameNotYet || rep.HubName.Code != "role_forbidden" {
				t.Fatalf("the step's line in\n%s\nfor %+v", env.out.String(), rep.HubName)
			}
			if entry.Status == JoinEntryRefused || strings.Contains(entry.Line, "refused the entry") {
				t.Fatalf("the entry was taken: %s", entry.Line)
			}
			if tc.leave != nil {
				if st, held, err := LoadState(env.opts().Home); err != nil || !held || rep.HubName.Session != st.SessionID ||
					!strings.Contains(rep.Instruction, "session "+st.SessionID+" that join entered was not left; end session ") {
					t.Fatalf("the session that stays (%+v, %v): %s", st, err, rep.Instruction)
				}
				return
			}
			if entry.Outcome != contactLeft {
				t.Fatalf("the entry: %+v", entry)
			}
			if _, held, err := LoadState(env.opts().Home); held || err != nil {
				t.Fatalf("a session stays: %v", err)
			}

			// The rerun, once aicrewd allows the read.
			reader.err = nil
			reads := 0
			deps := env.deps(&recCrew{}, activeAimem(), &reads)
			deps.check, deps.skills = r.check, r.deps()
			again, err := Join(context.Background(), env.opts(), deps)
			if err != nil || again.Status != JoinReady || again.HubName.State != JoinNameEnsured || again.Check.Entry.Outcome != entryMade {
				t.Fatalf("the rerun: %v %s/%s: %s, the name %+v", err, again.Status, again.Reason, again.Instruction, again.HubName)
			}
		})
	}
}
