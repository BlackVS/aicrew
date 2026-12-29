package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/filelock"
)

var errNoSpace = errors.New("no space")

// aFailure is one way in which a line cannot be written.
type aFailure struct {
	name string
	// stays: nothing can be removed either, so the record stays as it is.
	stays  bool
	pauses int
	// begin makes the failure, and ends it.
	begin func(t *testing.T, home string) (end func())
}

func theFailures() []aFailure {
	inUse := &os.LinkError{Op: "rename", Err: filelock.ErrBusy}
	rename := func(err error) func() { return swap(&contactRename, func(string, string) error { return err }) }
	remove := func(err error) func() { return swap(&contactRemove, func(string) error { return err }) }
	both := func(a, b func()) func() { return func() { a(); b() } }
	return []aFailure{
		{"no file can be made", false, 0, func(*testing.T, string) func() {
			return swap(&contactCreate, func(string, string) (*os.File, error) { return nil, errNoSpace })
		}},
		{"the file cannot be written", false, 0, func(*testing.T, string) func() {
			return swap(&contactCreate, func(dir, pattern string) (*os.File, error) {
				f, err := os.CreateTemp(dir, pattern)
				if err == nil {
					f.Close()
				}
				return f, err
			})
		}},
		{"the replace fails", false, 0, func(*testing.T, string) func() { return rename(errNoSpace) }},
		{"the record is in use for the replace in every try", false, contactTries - 1,
			func(*testing.T, string) func() { return rename(inUse) }},
		{"the replace and the removal fail", true, 0,
			func(*testing.T, string) func() { return both(rename(errNoSpace), remove(errNoSpace)) }},
		{"the record is in use for both in every try", true, contactTries - 1,
			func(*testing.T, string) func() { return both(rename(inUse), remove(inUse)) }},
		{"the lock is held in every try", true, contactTries - 1, func(t *testing.T, home string) func() {
			unlock, err := lockRecord(home)
			if err != nil {
				t.Fatal(err)
			}
			return unlock
		}},
	}
}

// A line that cannot be written, by the line that was there and by what
// failed: what check says of the home then. The home is agent a1's, and the
// writer's session is s1.
func TestContactThatCannotBeWritten(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	entered := func(session string, at time.Time) *Contact {
		return &Contact{At: at, Outcome: contactEntered, Request: askEntry, Session: session, Due: at.Add(10 * time.Minute)}
	}
	type said struct{ status, outcome string }
	unreported := said{JoinEntryUnknown, entryUnreported}
	inSession := said{JoinReady, contactEntered}
	for _, there := range []struct {
		name    string
		session string // the home records it
		line    *Contact
		raw     string
		// removed is what check says once a line out of session could not be
		// written and the removal could be made; kept, in every other case.
		removed, kept said
		// goes: the removal takes this record away.
		goes bool
	}{
		{name: "in session", session: "s1", line: entered("s1", ago(time.Minute)), removed: unreported, kept: inSession, goes: true},
		{name: "in session since the same moment", session: "s1", line: entered("s1", now), removed: unreported, kept: inSession, goes: true},
		{name: "in session, recorded later by another start", session: "s1", line: entered("s1", now.Add(time.Second)), removed: inSession, kept: inSession},
		{name: "in session, ahead of the clock", session: "s1", line: entered("s1", now.Add(time.Hour)), removed: unreported,
			kept: said{JoinEntryUnknown, entryClockAhead}, goes: true},
		{name: "in session, of a session before the home's", session: "s1", line: entered("s0", ago(time.Minute)), removed: unreported, kept: unreported},
		{name: "in session, and the home records another", session: "s2", line: entered("s2", ago(time.Minute)), removed: inSession, kept: inSession},
		{name: "in session, and the home records none", line: entered("s1", ago(time.Minute)), removed: unreported, kept: unreported},
		{name: "a refusal", session: "s1", line: &Contact{At: ago(time.Minute), Outcome: contactRefused, Request: askResume, Session: "s1", Code: "x"},
			removed: said{JoinEntryRefused, contactRefused}, kept: said{JoinEntryRefused, contactRefused}},
		{name: "no answer", session: "s1", line: &Contact{At: ago(time.Minute), Outcome: contactRetrying, Request: askRefresh, Session: "s1"},
			removed: said{JoinEntryUnknown, contactRetrying}, kept: said{JoinEntryUnknown, contactRetrying}},
		{name: "a leave", line: &Contact{At: ago(time.Minute), Outcome: contactLeft, Request: askLeave, Session: "s0"},
			removed: said{JoinNotInSession, contactLeft}, kept: said{JoinNotInSession, contactLeft}},
		{name: "none, and a session", session: "s1", removed: unreported, kept: unreported},
		{name: "none, and no session", removed: said{JoinNotInSession, entryNone}, kept: said{JoinNotInSession, entryNone}},
		{name: "one that cannot be read", session: "s1", raw: "{", removed: said{JoinEntryUnknown, entryUnreadable}, kept: said{JoinEntryUnknown, entryUnreadable}},
	} {
		for _, line := range []Contact{
			{Outcome: contactRetrying, Request: askRefresh, Session: "s1"},
			{Outcome: contactRefused, Request: askRefresh, Session: "s1", Code: "role_forbidden"},
			{Outcome: contactEnded, Request: askResume, Session: "s1", Code: "context_stale"},
			{Outcome: contactLocal, Request: askRefresh, Session: "s1", Cause: causeHandle},
			{Outcome: contactLeft, Request: askLeave, Session: "s1"},
			{Outcome: contactRefreshed, Request: askRefresh, Session: "s1", Due: now.Add(10 * time.Minute)},
		} {
			for _, f := range theFailures() {
				t.Run(there.name+"/"+line.Outcome+"/"+f.name, func(t *testing.T) {
					home := t.TempDir()
					if there.session != "" {
						if err := putRecord(home, State{AgentID: "a1", TeamID: "t1", SessionID: there.session}); err != nil {
							t.Fatal(err)
						}
					}
					if there.line != nil {
						if err := saveContact(home, there.session, time.Time{}, func() time.Time { return now }, *there.line); err != nil {
							t.Fatal(err)
						}
					}
					if there.raw != "" {
						rawContact(t, home, there.raw)
					}
					if err := os.MkdirAll(filepath.Join(home, "state"), 0o700); err != nil {
						t.Fatal(err)
					}
					pauses := 0
					defer swap(&contactPause, func() { pauses++ })()
					line.At = now
					// The clock goes on while the line is written.
					clock := func() time.Time { return now.Add(2 * time.Second) }
					end := f.begin(t, home)
					err := saveContact(home, "s1", time.Time{}, clock, line)
					end()
					if err == nil || pauses > f.pauses {
						t.Fatalf("the write: %v after %d pauses, want at most %d", err, pauses, f.pauses)
					}
					want, stays := there.kept, there.line != nil || there.raw != ""
					if !f.stays && line.Outcome != contactLeft && line.Outcome != contactRefreshed {
						want, stays = there.removed, stays && !there.goes
					}
					if _, err := os.Stat(contactPath(home)); (err == nil) != stays {
						t.Fatalf("the record: %v, want it there: %v", err, stays)
					}
					r := entryReport(home, testDoc(t, "a1", "t1"), clock())
					if (said{r.Status, r.Outcome}) != want {
						t.Fatalf("check says %s/%s, want %v: %s", r.Status, r.Outcome, want, r.Line)
					}
					if left, _ := filepath.Glob(filepath.Join(home, "state", ".aicrew-contact-*")); len(left) != 0 {
						t.Fatalf("temporary files stay: %q", left)
					}
				})
			}
		}
	}

	// What stays when nothing can be done has the bound of a killed launcher.
	home := t.TempDir()
	if err := putRecord(home, State{AgentID: "a1", TeamID: "t1", SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	last := entered("s1", ago(time.Minute))
	if err := saveContact(home, "s1", time.Time{}, func() time.Time { return now }, *last); err != nil {
		t.Fatal(err)
	}
	for d, want := range map[time.Duration]string{dueSlack: JoinReady, dueSlack + time.Second: JoinEntryUnknown} {
		if r := entryReport(home, testDoc(t, "a1", "t1"), last.Due.Add(d)); r.Status != want {
			t.Errorf("%s after the next contact was due: %s, want %s", d, r.Status, want)
		}
	}
}

// The removal is tried as the write is: a record that is in use for a while
// goes once it is free, within the same number of tries.
func TestContactRemovedOnceItIsFree(t *testing.T) {
	now := time.Now()
	home := t.TempDir()
	if err := putRecord(home, State{AgentID: "a1", TeamID: "t1", SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if err := saveContact(home, "s1", time.Time{}, time.Now, Contact{At: now, Outcome: contactEntered, Request: askEntry, Session: "s1", Due: now.Add(refreshFloor)}); err != nil {
		t.Fatal(err)
	}
	pauses, renames := 0, 0
	defer swap(&contactPause, func() { pauses++ })()
	defer swap(&contactRename, func(string, string) error { renames++; return errNoSpace })()
	defer swap(&contactRemove, func(p string) error {
		if pauses < 3 {
			return &os.PathError{Op: "remove", Err: filelock.ErrBusy}
		}
		return os.Remove(p)
	})()
	err := saveContact(home, "s1", time.Time{}, time.Now, Contact{At: time.Now(), Outcome: contactRetrying, Request: askRefresh, Session: "s1"})
	if !errors.Is(err, errNoSpace) || pauses != 3 || renames != 1 {
		t.Fatalf("the write: %v after %d pauses and %d replaces", err, pauses, renames)
	}
	if _, err := os.Stat(contactPath(home)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the record stays: %v", err)
	}
}

// A refusal that keeps the home's session, and cannot be written: a refresh
// and a resume refused for good. check does not say ready, at once.
func TestContactOfARefusalThatCannotBeWritten(t *testing.T) {
	ctx := context.Background()
	for at, code := range map[string]string{"refresh": "role_forbidden", "entry": "identity_mismatch"} {
		t.Run(at, func(t *testing.T) {
			c := setupCrew(t)
			e := c.engine(t)
			if err := e.Start(ctx); err != nil {
				t.Fatal(err)
			}
			c.says(t, JoinReady, contactEntered)
			do := e.refresh
			if at == "entry" { // the next start resumes the recorded session
				e = c.engine(t)
				do = e.Start
			}
			e.Crew = &failingCrew{Crew: e.Crew.(*Crew), at: at, errs: []error{&Refusal{Status: 403, Code: code}}}
			defer swap(&contactRename, func(string, string) error { return errNoSpace })()
			if err := do(ctx); codeOf(err) != code {
				t.Fatalf("the %s: %v", at, err)
			}
			if st, held, err := LoadState(c.cfg.Home); err != nil || !held || st.SessionID == "" {
				t.Fatalf("the home's session: %+v %v", st, err)
			}
			c.says(t, JoinEntryUnknown, entryUnreported)
		})
	}
}

// One fault that lasts through a start whose session has ended and whose new
// entry is refused: nothing is recorded, and check does not say ready.
func TestContactOfAStartThatCanWriteNothing(t *testing.T) {
	c := setupCrew(t)
	ctx := context.Background()
	if err := c.engine(t).Start(ctx); err != nil {
		t.Fatal(err)
	}
	c.removeMember(t)
	defer swap(&contactRename, func(string, string) error { return errNoSpace })()
	if err := c.engine(t).Start(ctx); codeOf(err) != "role_forbidden" {
		t.Fatalf("the start: %v", err)
	}
	c.recorded(t, "")
	if r := c.says(t, JoinNotInSession, entryNone); !strings.HasPrefix(r.Line, "no entry recorded yet; to ask aicrewd, ") {
		t.Fatalf("the line: %s", r.Line)
	}
}

// The record does not go back in time: a line, by the time of the one that
// is there.
func TestContactDoesNotGoBack(t *testing.T) {
	at := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	now := at.Add(time.Minute)
	line := Contact{At: at, Outcome: contactRetrying, Request: askEntry}
	for _, tc := range []struct {
		name    string
		there   time.Time
		own     time.Time // the writer's last line
		raw     string
		written bool
	}{
		{name: "earlier", there: at.Add(-time.Nanosecond), written: true},
		{name: "equal", there: at, written: true},
		{name: "later", there: at.Add(time.Nanosecond)},
		{name: "later, this moment", there: now},
		{name: "later, and the writer's own", there: at.Add(time.Nanosecond), own: at.Add(time.Nanosecond), written: true},
		{name: "later, another launcher's after the writer's own", there: at.Add(2 * time.Nanosecond), own: at.Add(time.Nanosecond)},
		{name: "ahead of the clock", there: now.Add(time.Nanosecond), written: true},
		{name: "ahead of the clock by hours", there: now.Add(3 * time.Hour), written: true},
		{name: "unreadable", raw: `{"version":1,"at":"2026-12-27T12:00:30Z"`, written: true},
		{name: "of another version", raw: `{"version":2,"at":"2026-12-27T12:00:30Z","outcome":"left","request":"leave"}`, written: true},
		{name: "none", written: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if tc.raw != "" {
				rawContact(t, home, tc.raw)
			}
			if !tc.there.IsZero() {
				putContact(t, home, Contact{At: tc.there, Outcome: contactLeft, Request: askLeave, Session: "s0"})
			}
			err := saveContact(home, "", tc.own, func() time.Time { return now }, line)
			if tc.written != (err == nil) || !tc.written && !errors.Is(err, errContactLater) {
				t.Fatalf("the write: %v", err)
			}
			if got := lastContact(t, home); (got.Outcome == contactRetrying) != tc.written {
				t.Fatalf("recorded %+v", got)
			}
		})
	}
}

// atTheWrite runs then once, between a launcher's answer from aicrewd and its
// write of that answer.
func atTheWrite(t *testing.T, then func()) {
	t.Helper()
	create := contactCreate
	t.Cleanup(swap(&contactCreate, func(dir, pattern string) (*os.File, error) {
		contactCreate = create
		then()
		return create(dir, pattern)
	}))
}

// ahead is e on a clock that is *d ahead of the test's.
func ahead(e *Engine, d *time.Duration) *Engine {
	e.Now = func() time.Time { return time.Now().Add(*d) }
	return e
}

// Two launchers of one home, and the older one's line late: it hides nothing
// the newer one recorded.
func TestContactOfALateLauncher(t *testing.T) {
	ctx := context.Background()
	second := time.Second
	removed := func(t *testing.T) (c *crewEnv, one *Engine, two func()) {
		c = setupCrew(t)
		var clock time.Duration
		one = ahead(c.engine(t), &clock)
		if err := one.Start(ctx); err != nil {
			t.Fatal(err)
		}
		c.removeMember(t)
		return c, one, func() {
			if err := ahead(c.engine(t), &second).Start(ctx); codeOf(err) != "role_forbidden" {
				t.Errorf("the other start: %v", err)
			}
			c.says(t, JoinEntryRefused, contactRefused)
			clock = 2 * second
		}
	}
	t.Run("ended, after the other's refusal", func(t *testing.T) {
		c, one, two := removed(t)
		atTheWrite(t, two)
		if err := one.refresh(ctx); !errors.Is(err, ErrSessionEnded) {
			t.Fatalf("the late launcher: %v", err)
		}
		c.recorded(t, "")
		c.says(t, JoinEntryRefused, contactRefused)
		if strings.Contains(c.logs.String(), "was not recorded") {
			t.Fatalf("a line that came late is logged as a failure:\n%s", c.logs.String())
		}
	})
	t.Run("ended, before the other's refusal", func(t *testing.T) {
		c, one, two := removed(t)
		if err := one.refresh(ctx); !errors.Is(err, ErrSessionEnded) {
			t.Fatalf("the first launcher: %v", err)
		}
		c.says(t, JoinNotInSession, contactEnded)
		two()
		c.says(t, JoinEntryRefused, contactRefused)
	})
	for name, fails := range map[string]bool{"no answer, after the other's resume": false, "the same, and it cannot be written": true} {
		t.Run(name, func(t *testing.T) {
			c := setupCrew(t)
			var clock time.Duration
			one := ahead(c.engine(t), &clock)
			if err := one.Start(ctx); err != nil {
				t.Fatal(err)
			}
			one.Crew = &failingCrew{Crew: one.Crew.(*Crew), at: "refresh", errs: []error{unreachable()}}
			stop := errors.New("the test's stop")
			one.Sleep = func(context.Context, time.Duration) error { return stop }
			atTheWrite(t, func() {
				if err := ahead(c.engine(t), &second).Start(ctx); err != nil {
					t.Error(err)
				}
				clock = 2 * second
				if fails {
					t.Cleanup(swap(&contactRename, func(string, string) error { return errNoSpace }))
				}
			})
			if err := one.refresh(ctx); !errors.Is(err, stop) {
				t.Fatalf("the late launcher: %v", err)
			}
			c.says(t, JoinReady, contactEntered)
		})
	}
}

// The host's clock is set back between two contacts of one launcher, and is
// past the first one's time again when the second is written: the refusal
// takes the place of the launcher's own older line, or takes it away; where
// neither can be done, the next contact does.
func TestContactOfALauncherWhoseClockIsSetBack(t *testing.T) {
	refused := &Refusal{Status: 403, Code: "role_forbidden"}
	for _, tc := range []struct {
		name            string
		fails, both     bool
		status, outcome string
	}{
		{"written", false, false, JoinEntryRefused, contactRefused},
		{"it cannot be written", true, false, JoinEntryUnknown, entryUnreported},
		{"nor can the older line be removed", true, true, JoinReady, contactEntered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := setupCrew(t)
			var clock time.Duration
			e := ahead(c.engine(t), &clock)
			if err := e.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			e.Crew = &failingCrew{Crew: e.Crew.(*Crew), at: "refresh", errs: []error{refused, refused}}
			clock = -time.Minute
			whole := func() {}
			atTheWrite(t, func() {
				clock = time.Second
				if tc.fails {
					whole = swap(&contactRename, func(string, string) error { return errNoSpace })
				}
				if tc.both {
					rename, remove := whole, swap(&contactRemove, func(string) error { return errNoSpace })
					whole = func() { rename(); remove() }
				}
			})
			defer func() { whole() }()
			if err := e.refresh(context.Background()); codeOf(err) != "role_forbidden" {
				t.Fatalf("the refresh: %v", err)
			}
			c.says(t, tc.status, tc.outcome)
			whole()
			clock = -time.Minute
			atTheWrite(t, func() { clock = time.Second })
			if err := e.refresh(context.Background()); codeOf(err) != "role_forbidden" {
				t.Fatalf("the next refresh: %v", err)
			}
			c.says(t, JoinEntryRefused, contactRefused)
		})
	}
}

// join's limit passes during the entry's own steps. A proof that aicrewd
// refused is a try, and is recorded before the limit is looked at; a
// challenge or a proof that came too late is none, and the older line, that
// no entry was recorded since, stays true.
func TestContactAtJoinsLimit(t *testing.T) {
	late := func(d time.Duration, body func(*entryStub, int) (int, string)) func(*entryStub, int) (int, string) {
		return func(s *entryStub, n int) (int, string) { s.now = s.now.Add(d); return body(s, n) }
	}
	for _, tc := range []struct {
		name            string
		stub            entryStub
		entries         int
		status, outcome string
		code            string
	}{
		{"a refused proof just after it", entryStub{entry: late(joinEntryLimit+time.Millisecond, always(400, badProof))}, 1,
			JoinEntryUnknown, contactRetrying, "proof_invalid"},
		{"a refused proof at it, and the next one after it", entryStub{entry: late(joinEntryLimit, always(400, badProof)), proofTime: time.Nanosecond}, 1,
			JoinEntryUnknown, contactRetrying, "proof_invalid"},
		{"the challenge comes after it", entryStub{challenge: late(joinEntryLimit+time.Second, aChallenge)}, 0, JoinNotInSession, contactLeft, ""},
		{"the proof comes after it", entryStub{proofTime: joinEntryLimit + time.Second}, 0, JoinNotInSession, contactLeft, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if tc.stub.entry == nil {
				tc.stub.entry = always(500, "no entry is expected")
			}
			e := tc.stub.engine(t, home)
			e.EntryLimit = joinEntryLimit
			if err := saveContact(home, "", time.Time{}, e.Now, Contact{At: tc.stub.begin.Add(-time.Hour), Outcome: contactLeft, Request: askLeave, Session: "s-0"}); err != nil {
				t.Fatal(err)
			}
			err := e.enter(context.Background(), "")
			if !errors.As(err, new(*entryEnded)) || len(tc.stub.keys) != tc.entries {
				t.Fatalf("the entry: %v after %d requests", err, len(tc.stub.keys))
			}
			for who, r := range map[string]*EntryReport{
				"check": entryReport(home, testDoc(t, "a1", "t1"), e.Now()),
				"join": joinEntryReport(home, testDoc(t, "a1", "t1"), e.Now(), false,
					func() (Contact, error) { return e.last, e.lastUnrecorded }),
			} {
				if r.Status != tc.status || r.Outcome != tc.outcome || r.Code != tc.code ||
					strings.Contains(r.Line, "no entry recorded since") != (tc.entries == 0) {
					t.Errorf("%s says %s/%s: %s", who, r.Status, r.Outcome, r.Line)
				}
			}
		})
	}
}

// The report's times are in UTC with their fractions, whatever zone the
// record or this host has: join's own refusal, and one that was recorded.
func TestEntryReportTimesAreUTC(t *testing.T) {
	zone := time.FixedZone("", 2*60*60)
	now := time.Date(2026, 12, 27, 14, 0, 0, 123456789, zone)
	doc := testDoc(t, "a1", "t1")
	times := func(r *EntryReport) string {
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		var got struct{ At, Due string }
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		return got.At + " " + got.Due
	}
	contact := func(c Contact) func() (Contact, error) {
		c.At = now
		return func() (Contact, error) { return c, nil }
	}
	refused := joinEntryReport(t.TempDir(), doc, now.Add(time.Hour), false, contact(Contact{Outcome: contactRefused, Request: askEntry, Code: "role_forbidden"}))
	if got := times(refused); got != "2026-12-27T12:00:00.123456789Z " {
		t.Errorf("join's own refusal: %s", got)
	}
	if got := times(joinEntryReport(t.TempDir(), doc, now.Add(time.Hour), true, contact(Contact{Outcome: contactLeft, Request: askLeave, Session: "s1"}))); got != "2026-12-27T12:00:00.123456789Z " {
		t.Errorf("join's own entry: %s", got)
	}
	home := t.TempDir()
	if err := putRecord(home, State{AgentID: "a1", TeamID: "t1", SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	putContact(t, home, Contact{At: now.Truncate(time.Second).Add(time.Second / 2), Outcome: contactEntered, Request: askEntry, Session: "s1",
		Due: now.Truncate(time.Second).Add(10*time.Minute + time.Second/4)})
	if got := times(entryReport(home, doc, now)); got != "2026-12-27T12:00:00.5Z 2026-12-27T12:10:00.25Z" {
		t.Errorf("a recorded contact: %s", got)
	}
	// And the hub name's, beside them in the same report.
	if err := SaveHubNameRecord(home, HubNameRecord{At: now, Name: "w.crew", Address: "hub:w.crew", BoundAt: &now}); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(hubNameReport(home))
	if err != nil || strings.Count(string(raw), `_at":"2026-12-27T12:00:00.123456789Z"`) != 2 {
		t.Errorf("the hub name's times: %s %v", raw, err)
	}
}
