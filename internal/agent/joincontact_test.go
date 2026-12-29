package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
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
		{"the write fails, and aicrewd was not reached", entryStub{challenge: always(502, badGateway)}, noSpace, JoinNotInSession, contactLeft,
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
	if made.Status != JoinReady || made.Outcome != entryMade || made.Unrecorded != "no spacea secondline" || strings.ContainsAny(made.Line, "\n") ||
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
