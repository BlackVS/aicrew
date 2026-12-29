package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/filelock"
)

// lastContact is the home's record, which the test wants there.
func lastContact(t *testing.T, home string) Contact {
	t.Helper()
	_, _, c, found, err := readContact(home)
	if err != nil || !found {
		t.Fatalf("the home's last contact: found %v, %v", found, err)
	}
	return c
}

// says wants the home's report to be status and outcome now.
func (c *crewEnv) says(t *testing.T, status, outcome string) *EntryReport {
	t.Helper()
	return c.saysAt(t, time.Now(), status, outcome)
}

func (c *crewEnv) saysAt(t *testing.T, now time.Time, status, outcome string) *EntryReport {
	t.Helper()
	doc := testDoc(t, c.cfg.AgentID, c.cfg.TeamID)
	r := entryReport(c.cfg.Home, doc, now)
	if r.Status != status || r.Outcome != outcome {
		t.Fatalf("the report is %s/%s, want %s/%s: %s", r.Status, r.Outcome, status, outcome, r.Line)
	}
	return r
}

func testDoc(t *testing.T, agentID, teamID string) *agentDoc {
	t.Helper()
	doc := &agentDoc{top: map[string]json.RawMessage{}, aicrew: map[string]json.RawMessage{}}
	doc.set(doc.aicrew, "agent_id", agentID)
	doc.set(doc.aicrew, "team_id", teamID)
	return doc
}

func (c *crewEnv) removeMember(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	ms, err := c.store.ListMembers(ctx, c.cfg.TeamID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.AgentID == c.cfg.AgentID {
			if err := c.store.RemoveMember(ctx, c.operator, "remove-"+m.AgentID, c.cfg.TeamID, m.AgentID, m.Revision, ""); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatal("the agent is no member")
}

// The record's fields as a guard: what a write keeps of what came from
// aicrewd, and which files a read takes for a record.
func TestContactFields(t *testing.T) {
	at := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	long := strings.Repeat("a", 65)
	for _, tc := range []struct{ code, want string }{
		{"role_forbidden", "role_forbidden"}, {"a_code_of_a_later_release", "a_code_of_a_later_release"},
		{strings.Repeat("a", 64), strings.Repeat("a", 64)}, {long, malformedCode}, {"Role", malformedCode},
		{"a b", malformedCode}, {"a\nstatus: ready", malformedCode}, {"\x1b[2J", malformedCode}, {"é", malformedCode},
	} {
		home := t.TempDir()
		if err := saveContact(home, "", time.Time{}, time.Now, Contact{At: at, Outcome: contactRefused, Request: askEntry, Code: tc.code}); err != nil {
			t.Fatalf("%q: %v", tc.code, err)
		}
		if c := lastContact(t, home); c.Code != tc.want {
			t.Errorf("the code %q is stored as %q, want %q", tc.code, c.Code, tc.want)
		}
	}
	const refused = `"outcome":"refused","request":"entry"`
	for name, tc := range map[string]struct {
		raw string
		ok  bool
	}{
		"an offset and a long fraction":     {`{"version":1,"at":"2026-12-27T12:00:00.123456789+02:00",` + refused + `,"code":"x"}`, true},
		"a code that is none, read":         {`{"version":1,"at":"2026-12-27T10:00:00Z",` + refused + `,"code":"A B"}`, true},
		"empty":                             {``, false},
		"cut":                               {`{"version":1,"at":"2026-12-27T10:0`, false},
		"another version":                   {`{"version":2,"at":"2026-12-27T10:00:00Z",` + refused + `,"code":"x"}`, false},
		"no time":                           {`{"version":1,` + refused + `,"code":"x"}`, false},
		"a zero time":                       {`{"version":1,"at":"0001-01-01T00:00:00Z",` + refused + `,"code":"x"}`, false},
		"not a time":                        {`{"version":1,"at":"yesterday",` + refused + `,"code":"x"}`, false},
		"another outcome":                   {`{"version":1,"at":"2026-12-27T10:00:00Z","outcome":"lost","request":"entry"}`, false},
		"another request":                   {`{"version":1,"at":"2026-12-27T10:00:00Z","outcome":"left","request":"walk"}`, false},
		"refused without a code":            {`{"version":1,"at":"2026-12-27T10:00:00Z",` + refused + `}`, false},
		"local without a cause":             {`{"version":1,"at":"2026-12-27T10:00:00Z","outcome":"local","request":"entry"}`, false},
		"local with a cause that is none":   {`{"version":1,"at":"2026-12-27T10:00:00Z","outcome":"local","request":"entry","cause":"x"}`, false},
		"entered without the next contact":  {`{"version":1,"at":"2026-12-27T10:00:00Z","outcome":"entered","request":"entry"}`, false},
		"the next contact not after":        {`{"version":1,"at":"2026-12-27T10:00:00Z","outcome":"entered","request":"entry","due":"2026-12-27T10:00:00Z"}`, false},
		"the next contact over a day ahead": {`{"version":1,"at":"2026-12-27T10:00:00Z","outcome":"entered","request":"entry","due":"2026-12-28T10:00:01Z"}`, false},
		"left with a next contact":          {`{"version":1,"at":"2026-12-27T10:00:00Z","outcome":"left","request":"leave","due":"2026-12-27T10:10:00Z"}`, false},
		"over the file's bound":             {`{"version":1,"at":"2026-12-27T10:00:00Z",` + refused + `,"code":"x","more":"` + strings.Repeat("a", maxContactFile) + `"}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			rawContact(t, home, tc.raw)
			_, _, c, found, err := readContact(home)
			if found != tc.ok || (err == nil) != tc.ok {
				t.Fatalf("read: found %v, %v", found, err)
			}
			if err != nil {
				// The path has digits of its own: a temporary directory's.
				before, after, named := strings.Cut(err.Error(), contactPath(home))
				if !named || strings.Contains(before+after, "2026") {
					t.Fatalf("the error does not name the path alone: %v", err)
				}
			}
			if tc.ok && (c.Code != "x" && c.Code != malformedCode || utcText(c.At) != "2026-12-27T10:00:00Z") {
				t.Fatalf("read %+v", c)
			}
			// The next write replaces whatever is there.
			if err := saveContact(home, "", time.Time{}, func() time.Time { return at.Add(time.Second) }, Contact{At: at.Add(time.Second), Outcome: contactLeft, Request: askLeave}); err != nil {
				t.Fatal(err)
			}
			if c := lastContact(t, home); c.Outcome != contactLeft {
				t.Fatalf("after the next write: %+v", c)
			}
		})
	}
	home := t.TempDir()
	if err := saveContact(home, "", time.Time{}, time.Now, Contact{At: at, Outcome: contactRefused, Request: askEntry}); err == nil {
		t.Fatal("a line that no reader takes was written")
	}
	if err := os.MkdirAll(filepath.Join(contactPath(home), "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, _, found, err := readContact(home); found || err == nil {
		t.Fatalf("a directory in the record's place: %v %v", found, err)
	}
}

func rawContact(t *testing.T, home, raw string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(contactPath(home)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(contactPath(home), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

// What the record holds, by what check says of it: one row of the task's
// table C each. The rows of a home that records a session are asked for one
// that starts the member and never for join, which does not ask there.
func TestEntryReport(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	line := func(outcome, request, session string, at time.Time) *Contact {
		return &Contact{At: at, Outcome: outcome, Request: request, Session: session}
	}
	due := func(c *Contact, d time.Time) *Contact { c.Due = d; return c }
	code := func(c *Contact, s string) *Contact { c.Code = s; return c }
	cause := func(c *Contact, s string) *Contact { c.Cause = s; return c }
	for _, tc := range []struct {
		name    string
		session string // the home records it
		foreign bool   // of another agent
		contact *Contact
		raw     string
		status  string
		outcome string
		line    string // how the line begins
	}{
		{name: "entered", session: "s1", contact: due(line(contactEntered, askEntry, "s1", ago(time.Minute)), now.Add(9*time.Minute)),
			status: JoinReady, outcome: contactEntered, line: "in session, last contact with aicrewd at 2026-12-27T11:59:00Z"},
		{name: "refreshed, a little late", session: "s1", contact: due(line(contactRefreshed, askRefresh, "s1", ago(11*time.Minute)), ago(time.Minute)),
			status: JoinReady, outcome: contactRefreshed, line: "in session, last contact with aicrewd at 2026-12-27T11:49:00Z"},
		{name: "a killed launcher", session: "s1", contact: due(line(contactRefreshed, askRefresh, "s1", ago(time.Hour)), ago(50*time.Minute)),
			status: JoinEntryUnknown, outcome: contactRefreshed,
			line: "in session at 2026-12-27T11:00:00Z, and no launcher has reported since; the next contact was due at 2026-12-27T11:10:00Z; to ask"},
		{name: "left", contact: line(contactLeft, askLeave, "s1", ago(time.Hour)), status: JoinNotInSession, outcome: contactLeft,
			line: "not in session since 2026-12-27T11:00:00Z, no entry recorded since; to ask"},
		{name: "ended", contact: code(line(contactEnded, askResume, "s1", ago(time.Hour)), "context_stale"), status: JoinNotInSession, outcome: contactEnded,
			line: "aicrewd ended the session, as the launcher learned at 2026-12-27T11:00:00Z, no entry recorded since; to ask"},
		{name: "removed", contact: code(line(contactRefused, askEntry, "", ago(time.Second)), "role_forbidden"), status: JoinEntryRefused, outcome: contactRefused,
			line: "aicrewd refused the entry at 2026-12-27T11:59:59Z: role_forbidden; the agent has no place in the team"},
		{name: "a session elsewhere", contact: code(line(contactRefused, askEntry, "", ago(time.Second)), "session_active"), status: JoinEntryRefused, outcome: contactRefused,
			line: "aicrewd refused the entry at 2026-12-27T11:59:59Z: session_active; another launcher of this agent holds a session, or none does: " +
				"then the session's token ends at most 8 hours after the lost launcher last renewed the session or entered, and the member's " +
				"service enters at its next try, waiting at most 5 minutes between two (never at an older aicrewd); the operator ends the session earlier"},
		{name: "a refusal without a step here", contact: code(line(contactRefused, askEntry, "", ago(time.Second)), "coordinator_active"), status: JoinEntryRefused,
			outcome: contactRefused, line: "aicrewd refused the entry at 2026-12-27T11:59:59Z: coordinator_active; the launcher's log has aicrewd's own step"},
		{name: "a refused resume", session: "s1", contact: code(line(contactRefused, askResume, "s1", ago(time.Second)), "a_later_code"), status: JoinEntryRefused,
			outcome: contactRefused, line: "aicrewd refused the session's resume at 2026-12-27T11:59:59Z: a_later_code; "},
		{name: "a refused refresh", session: "s1", contact: code(line(contactRefused, askRefresh, "s1", ago(time.Second)), "role_forbidden"), status: JoinEntryRefused,
			outcome: contactRefused, line: "aicrewd refused the session's refresh at 2026-12-27T11:59:59Z: role_forbidden; "},
		{name: "a refused leave", session: "s1", contact: code(line(contactRefused, askLeave, "s1", ago(time.Second)), "work_outstanding"), status: JoinEntryUnknown,
			outcome: contactRefused, line: "aicrewd refused the leave at 2026-12-27T11:59:59Z: work_outstanding; to ask"},
		{name: "no answer", contact: line(contactRetrying, askEntry, "", ago(time.Second)), status: JoinEntryUnknown, outcome: contactRetrying,
			line: "aicrewd did not answer the entry at 2026-12-27T11:59:59Z; to ask"},
		{name: "rate limited", session: "s1", contact: code(line(contactRetrying, askRefresh, "s1", ago(time.Second)), "rate_limited"), status: JoinEntryUnknown,
			outcome: contactRetrying, line: "aicrewd put off the session's refresh at 2026-12-27T11:59:59Z: rate_limited; to ask"},
		{name: "a cause on this host", contact: cause(line(contactLocal, askEntry, "", ago(time.Second)), causeProof), status: JoinEntryUnknown, outcome: contactLocal,
			line: "a cause on this host kept the launcher from the entry at 2026-12-27T11:59:59Z: aimem_proof (the launcher's log has the text); to ask"},
		{name: "a session no launcher reported on", session: "s1", status: JoinEntryUnknown, outcome: entryUnreported,
			line: "the home records a session since 2026-12-27T11:30:00Z, and no launcher has reported on it; to ask"},
		{name: "a line of an earlier session", session: "s2", contact: line(contactLeft, askLeave, "s1", ago(time.Hour)), status: JoinEntryUnknown,
			outcome: entryUnreported, line: "the home records a session since"},
		{name: "a refusal older than the session", session: "s2", contact: code(line(contactRefused, askEntry, "", ago(time.Hour)), "role_forbidden"),
			status: JoinEntryUnknown, outcome: entryUnreported, line: "the home records a session since"},
		{name: "in session, and the session record is gone", contact: due(line(contactEntered, askEntry, "s1", ago(time.Minute)), now.Add(9*time.Minute)),
			status: JoinEntryUnknown, outcome: entryUnreported, line: "a launcher was in session at 2026-12-27T11:59:00Z, the home records no session now"},
		{name: "never started", status: JoinNotInSession, outcome: entryNone, line: "no entry recorded yet; to ask"},
		{name: "another agent's session", session: "s1", foreign: true, status: JoinNotInSession, outcome: entryNone, line: "no entry recorded yet; to ask"},
		{name: "a cut record", raw: `{"version":1,`, status: JoinEntryUnknown, outcome: entryUnreadable, line: "the record of the last contact, "},
		{name: "an empty record", raw: " ", status: JoinEntryUnknown, outcome: entryUnreadable, line: "the record of the last contact, "},
		{name: "a clock that stepped back a little", session: "s1", contact: due(line(contactEntered, askEntry, "s1", now.Add(time.Minute)), now.Add(11*time.Minute)),
			status: JoinReady, outcome: contactEntered, line: "in session, last contact with aicrewd at 2026-12-27T12:01:00Z"},
		{name: "a clock set back by hours", session: "s1", contact: due(line(contactEntered, askEntry, "s1", now.Add(3*time.Hour)), now.Add(3*time.Hour+10*time.Minute)),
			status: JoinEntryUnknown, outcome: entryClockAhead, line: "the time of the last contact with aicrewd, 2026-12-27T15:00:00Z, is ahead of this host's clock; to ask"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if tc.contact != nil {
				if err := saveContact(home, "", time.Time{}, time.Now, *tc.contact); err != nil {
					t.Fatal(err)
				}
			}
			if tc.raw != "" {
				rawContact(t, home, tc.raw)
			}
			if tc.session != "" {
				st := State{AgentID: "a1", TeamID: "t1", SessionID: tc.session, UpdatedAt: ago(30 * time.Minute)}
				if tc.foreign {
					st.AgentID = "a2"
				}
				if err := putRecord(home, st); err != nil {
					t.Fatal(err)
				}
			}
			r := entryReport(home, testDoc(t, "a1", "t1"), now)
			if r.Status != tc.status || r.Outcome != tc.outcome || !strings.HasPrefix(r.Line, tc.line) {
				t.Fatalf("%s/%s: %s", r.Status, r.Outcome, r.Line)
			}
			if strings.ContainsAny(r.Line, "\n\r") {
				t.Fatalf("not one line: %q", r.Line)
			}
			// join asks only in a home that records no session.
			asks := strings.Contains(r.NextAction, "to ask aicrewd, start the member")
			if want := (tc.session == "" || tc.foreign) && asks && r.Outcome != entryUnreadable; strings.Contains(r.NextAction, "aicrew-agent join --home") != want {
				t.Fatalf("the step names join: %v, want %v: %s", !want, want, r.NextAction)
			}
			if asks != (r.Status == JoinEntryUnknown || r.Status == JoinNotInSession) {
				t.Fatalf("the step of %s: %q", r.Status, r.NextAction)
			}
		})
	}
	home := t.TempDir()
	if err := putRecord(home, State{AgentID: "a1", SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath(home), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := entryReport(home, testDoc(t, "a1", "t1"), now); r.Status != JoinEntryUnknown || !strings.Contains(r.Line, "aicrew-session.json") {
		t.Fatalf("an unreadable session record: %+v", r)
	}
}

// The status beside the home's local state: every pair.
func TestWithEntry(t *testing.T) {
	want := map[string][4]string{ // by the entry's word: ready, refused, not in session, unknown
		JoinReady:           {JoinReady, JoinEntryRefused, JoinNotInSession, JoinEntryUnknown},
		JoinRestartRequired: {JoinRestartRequired, JoinEntryRefused, JoinRestartRequired, JoinRestartRequired},
		JoinBlocked:         {JoinBlocked, JoinBlocked, JoinBlocked, JoinBlocked},
	}
	for local, row := range want {
		for i, entry := range []string{JoinReady, JoinEntryRefused, JoinNotInSession, JoinEntryUnknown} {
			if got := withEntry(local, entry); got != row[i] {
				t.Errorf("%s with %s is %s, want %s", local, entry, got, row[i])
			}
		}
	}
}

// A launcher's life as its home records it: entered, refreshed, left. The
// next contact is due when the engine plans it.
func TestContactOfALaunchersLife(t *testing.T) {
	c := setupCrew(t)
	ctx := context.Background()
	c.says(t, JoinNotInSession, entryNone)
	e := c.engine(t)
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	c.says(t, JoinReady, contactEntered)
	got := lastContact(t, c.cfg.Home)
	if at, _ := e.next(); got.Session != e.SessionID() || got.Request != askEntry || !got.Due.Equal(at) {
		t.Fatalf("after the entry: %+v, planned %s", got, at)
	}
	c.saysAt(t, got.Due.Add(dueSlack+time.Second), JoinEntryUnknown, contactEntered) // killed there
	if err := e.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	c.says(t, JoinReady, contactRefreshed)
	if err := c.engine(t).Start(ctx); err != nil { // a restart resumes
		t.Fatal(err)
	}
	c.says(t, JoinReady, contactEntered)
	if got := lastContact(t, c.cfg.Home); got.Request != askResume || got.Session != e.SessionID() {
		t.Fatalf("after the resume: %+v", got)
	}
	if err := c.engine(t).LeaveRecorded(ctx); err != nil {
		t.Fatal(err)
	}
	c.says(t, JoinNotInSession, contactLeft)
}

// The documented removal: the launcher has left, and the operator removes
// the member. The record still says left, never that the member can enter;
// join's entry then says the refusal, and so does a launcher's start.
func TestContactOfARemovedMember(t *testing.T) {
	for name, enter := range starters {
		t.Run(name, func(t *testing.T) {
			c := setupCrew(t)
			ctx := context.Background()
			e := c.engine(t)
			if err := errors.Join(e.Start(ctx), e.Leave(ctx)); err != nil {
				t.Fatal(err)
			}
			c.removeMember(t)
			c.says(t, JoinNotInSession, contactLeft)
			if err := enter(c, c.engine(t)); codeOf(err) != "role_forbidden" {
				t.Fatalf("the removed member's entry: %v", err)
			}
			if r := c.says(t, JoinEntryRefused, contactRefused); r.Code != "role_forbidden" || r.Session != "" {
				t.Fatalf("the report: %+v", r)
			}
		})
	}
}

// One start with two answers: the recorded session has ended, and the new
// entry is refused. The home ends as refused and not as ended.
func TestContactOfAnEndedSessionThenARefusedEntry(t *testing.T) {
	ctx := context.Background()
	for code, before := range map[string]func(*testing.T, *crewEnv, *Engine){
		"session_active": func(t *testing.T, c *crewEnv, e *Engine) {
			c.end(t, e.SessionID())
			if err := c.copyHome(t).engine(t).Start(ctx); err != nil {
				t.Fatal(err)
			}
		},
		"role_forbidden": func(t *testing.T, c *crewEnv, _ *Engine) { c.removeMember(t) },
	} {
		t.Run(code, func(t *testing.T) {
			c := setupCrew(t)
			e := c.engine(t)
			if err := e.Start(ctx); err != nil {
				t.Fatal(err)
			}
			before(t, c, e)
			c.recorded(t, e.SessionID())
			if err := c.engine(t).Start(ctx); codeOf(err) != code {
				t.Fatalf("the start: %v", err)
			}
			c.recorded(t, "")
			if r := c.says(t, JoinEntryRefused, contactRefused); r.Code != code {
				t.Fatalf("the report: %+v", r)
			}
		})
	}
}

// A session that ends while its launcher holds it: the launcher's own word
// for it has no code, and the record has aicrewd's.
func TestContactOfAHeldSessionThatEnds(t *testing.T) {
	c := setupCrew(t)
	ctx := context.Background()
	e := c.engine(t)
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	c.end(t, e.SessionID())
	if err := e.refresh(ctx); !errors.Is(err, ErrSessionEnded) {
		t.Fatalf("the refresh: %v", err)
	}
	if r := c.says(t, JoinNotInSession, contactEnded); r.Code != "context_stale" {
		t.Fatalf("the report: %+v", r)
	}
	// A leave that finds the session ended does not say it left.
	if err := e.Leave(ctx); err != nil {
		t.Fatal(err)
	}
	c.says(t, JoinNotInSession, contactEnded)
}

// Two launchers of one home, each row in that home.
func TestContactOfTwoLaunchers(t *testing.T) {
	ctx := context.Background()
	t.Run("the replaced one's lines do not hide the holder's", func(t *testing.T) {
		c := setupCrew(t)
		one := c.engine(t)
		if err := one.Start(ctx); err != nil {
			t.Fatal(err)
		}
		c.end(t, one.SessionID())
		two := c.engine(t)
		if err := two.Start(ctx); err != nil {
			t.Fatal(err)
		}
		held := lastContact(t, c.cfg.Home)
		if err := one.refresh(ctx); !errors.Is(err, ErrSessionEnded) {
			t.Fatalf("the replaced launcher: %v", err)
		}
		one.contact(Contact{Outcome: contactRefused, Request: askEntry, Code: "session_active"})
		if got := lastContact(t, c.cfg.Home); got != held || got.Session != two.SessionID() {
			t.Fatalf("the holder's line is %+v, was %+v", got, held)
		}
		c.says(t, JoinReady, contactEntered)
	})
	t.Run("the entry of one beside the other's session", func(t *testing.T) {
		c := setupCrew(t)
		one, _ := c.hooked(t)
		two := c.engine(t)
		// two starts between one's read of the empty home and one's entry.
		one.Aimem = proofThen{Aimem: one.Aimem, then: func() {
			if err := two.Start(ctx); err != nil {
				t.Error(err)
			}
		}}
		if err := one.Start(ctx); codeOf(err) != "session_active" {
			t.Fatalf("the second entry: %v", err)
		}
		c.says(t, JoinReady, contactEntered)
	})
	t.Run("a token refused at the confirmation", func(t *testing.T) {
		c := setupCrew(t)
		if err := c.engine(t).Start(ctx); err != nil {
			t.Fatal(err)
		}
		one, h := c.hooked(t)
		h.entered = func() { // one's resume is taken, then the other start resumes the same session
			if err := c.engine(t).Start(ctx); err != nil {
				t.Error(err)
			}
		}
		if err := one.Start(ctx); codeOf(err) != "invalid_token" {
			t.Fatalf("the fenced start: %v", err)
		}
		c.says(t, JoinReady, contactEntered)
	})
	t.Run("a running one whose member is removed", func(t *testing.T) {
		c := setupCrew(t)
		one, two := c.engine(t), c.engine(t)
		if err := errors.Join(one.Start(ctx), two.Start(ctx)); err != nil {
			t.Fatal(err)
		}
		c.removeMember(t)
		// Its next request learns of the end, and the service's next start
		// of the refusal.
		if err := two.refresh(ctx); !errors.Is(err, ErrSessionEnded) {
			t.Fatalf("a removed member's refresh: %v", err)
		}
		c.says(t, JoinNotInSession, contactEnded)
		if err := c.engine(t).Start(ctx); codeOf(err) != "role_forbidden" {
			t.Fatalf("the next start: %v", err)
		}
		c.says(t, JoinEntryRefused, contactRefused)
	})
}

// A leave that aicrewd refuses keeps the session: neither left nor refused
// as an entry is.
func TestContactOfARefusedLeave(t *testing.T) {
	ctx := context.Background()
	for name, leave := range map[string]func(*Engine) error{
		"the launcher's": func(e *Engine) error { return e.Leave(ctx) },
		"join's":         func(e *Engine) error { return joinLeave(e)(ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			c := setupCrew(t)
			e := c.engine(t)
			if err := e.Start(ctx); err != nil {
				t.Fatal(err)
			}
			c.seedOpenWork(t)
			var kept *WorkOutstanding
			if err := leave(e); !errors.As(err, &kept) {
				t.Fatalf("the leave: %v", err)
			}
			if r := c.says(t, JoinEntryUnknown, contactRefused); r.Code != "work_outstanding" || r.Request != askLeave {
				t.Fatalf("the report: %+v", r)
			}
		})
	}
}

// failingAimem fails one of aimem's commands.
type failingAimem struct {
	Aimem
	proof, open, refresh bool
}

var errAimem = errors.New("aimem: a text with a path /home/x")

func (f failingAimem) Proof(ctx context.Context, a, b, c string) (string, error) {
	if f.proof {
		return "", errAimem
	}
	return f.Aimem.Proof(ctx, a, b, c)
}

func (f failingAimem) Open(ctx context.Context, a, b, c, d string) (string, error) {
	if f.open {
		return "", errAimem
	}
	return f.Aimem.Open(ctx, a, b, c, d)
}

func (f failingAimem) Refresh(ctx context.Context, id, handle string) error {
	if f.refresh {
		return errAimem
	}
	return f.Aimem.Refresh(ctx, id, handle)
}

// A cause on this host is named by its word, and aimem's text stays out.
func TestContactOfALocalCause(t *testing.T) {
	ctx := context.Background()
	for cause, tc := range map[string]struct {
		aimem   failingAimem
		started bool
		do      func(*Engine) error
	}{
		causeProof:   {failingAimem{proof: true}, false, func(e *Engine) error { return e.Start(ctx) }},
		causeBinding: {failingAimem{open: true}, false, func(e *Engine) error { return e.Start(ctx) }},
		causeHandle:  {failingAimem{refresh: true}, true, func(e *Engine) error { return e.refresh(ctx) }},
	} {
		t.Run(cause, func(t *testing.T) {
			c := setupCrew(t)
			e := c.engine(t)
			if tc.started {
				if err := e.Start(ctx); err != nil {
					t.Fatal(err)
				}
			}
			tc.aimem.Aimem = e.Aimem
			e.Aimem = tc.aimem
			if err := tc.do(e); !errors.Is(err, errAimem) {
				t.Fatalf("the start: %v", err)
			}
			r := c.says(t, JoinEntryUnknown, contactLocal)
			raw, err := os.ReadFile(contactPath(c.cfg.Home))
			if err != nil || r.Cause != cause || strings.Contains(string(raw)+r.Line, "/home/x") {
				t.Fatalf("the cause %s: %s %v %s", cause, r.Line, err, raw)
			}
		})
	}
}

// failingCrew answers the engine's first requests of one kind itself.
type failingCrew struct {
	*Crew
	at    string // challenge, entry, refresh or leave
	errs  []error
	after func(n int) // after the nth failure was answered
	n     int
}

func (f *failingCrew) fail(at string) error {
	if at != f.at || f.n >= len(f.errs) {
		return nil
	}
	f.n++
	return f.errs[f.n-1]
}

func (f *failingCrew) Challenge(ctx context.Context, key, agent string) (Challenge, error) {
	if err := f.fail("challenge"); err != nil {
		return Challenge{}, err
	}
	return f.Crew.Challenge(ctx, key, agent)
}

func (f *failingCrew) Enter(ctx context.Context, key, receipt, audience, challenge, team, session string) (Entry, error) {
	if err := f.fail("entry"); err != nil {
		return Entry{}, err
	}
	return f.Crew.Enter(ctx, key, receipt, audience, challenge, team, session)
}

func (f *failingCrew) Refresh(ctx context.Context, key, token, hub string) (Handle, error) {
	if err := f.fail("refresh"); err != nil {
		return Handle{}, err
	}
	return f.Crew.Refresh(ctx, key, token, hub)
}

func (f *failingCrew) Leave(ctx context.Context, key, token string) (Session, error) {
	if err := f.fail("leave"); err != nil {
		return Session{}, err
	}
	return f.Crew.Leave(ctx, key, token)
}

// A leave that aicrewd takes, and one it does not answer in all the tries:
// the launcher's and join's.
func TestContactOfALeave(t *testing.T) {
	ctx := context.Background()
	for name, leave := range map[string]func(*Engine) error{
		"the launcher's": func(e *Engine) error { return e.Leave(ctx) },
		"join's":         func(e *Engine) error { return joinLeave(e)(ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			c := setupCrew(t)
			e := c.engine(t)
			if err := e.Start(ctx); err != nil {
				t.Fatal(err)
			}
			e.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
			e.Crew = &failingCrew{Crew: e.Crew.(*Crew), at: "leave", errs: slices.Repeat([]error{unreachable()}, leaveAttempts)}
			if err := leave(e); err == nil {
				t.Fatal("the leave without an answer succeeded")
			}
			if r := c.says(t, JoinEntryUnknown, contactRetrying); r.Request != askLeave || r.Code != "" {
				t.Fatalf("the report: %+v", r)
			}
			if err := leave(e); err != nil {
				t.Fatal(err)
			}
			c.says(t, JoinNotInSession, contactLeft)
		})
	}
}

// The three loops that wait for aicrewd: each failed try is recorded, once,
// with its code; a write that fails is logged once and the loop still ends
// in session; a stop writes nothing.
func TestContactInTheRetryLoops(t *testing.T) {
	limit := &Refusal{Status: 429, Code: "rate_limited", Retryable: true}
	for _, at := range []string{"challenge", "entry", "refresh"} {
		setup := func(t *testing.T) (*crewEnv, *Engine, *failingCrew, func(context.Context) error) {
			t.Helper()
			c := setupCrew(t)
			e := c.engine(t)
			do := e.Start
			if at == "refresh" {
				if err := e.Start(context.Background()); err != nil {
					t.Fatal(err)
				}
				do = e.refresh
			}
			f := &failingCrew{Crew: e.Crew.(*Crew), at: at, errs: []error{unreachable(), limit, unreachable()}}
			e.Crew = f
			return c, e, f, do
		}
		t.Run(at+", each try", func(t *testing.T) {
			c, e, f, do := setup(t)
			var codes []string
			e.Sleep = func(ctx context.Context, _ time.Duration) error {
				r := c.says(t, JoinEntryUnknown, contactRetrying)
				codes = append(codes, r.Code)
				return ctx.Err()
			}
			if err := do(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(codes, []string{"", "rate_limited", ""}) || f.n != 3 {
				t.Fatalf("the tries recorded %q", codes)
			}
			if r := entryReport(c.cfg.Home, testDoc(t, c.cfg.AgentID, c.cfg.TeamID), time.Now()); r.Status != JoinReady {
				t.Fatalf("after the answer: %+v", r)
			}
		})
		t.Run(at+", the write fails", func(t *testing.T) {
			c, e, _, do := setup(t)
			before, _ := os.ReadFile(contactPath(c.cfg.Home))
			tries := 0
			defer swap(&contactRename, func(string, string) error { tries++; return errors.New("no space") })()
			e.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
			if err := do(context.Background()); err != nil {
				t.Fatalf("the loop ended with the write's failure: %v", err)
			}
			// The refresh that failed took the older line, in session, away;
			// the two others found none.
			if _, err := os.Stat(contactPath(c.cfg.Home)); !errors.Is(err, os.ErrNotExist) || (len(before) != 0) != (at == "refresh") {
				t.Fatalf("the record stays: %v; it was %s", err, before)
			}
			c.says(t, JoinEntryUnknown, entryUnreported)
			if n := strings.Count(c.logs.String(), "was not recorded"); n != 1 || tries != 4 {
				t.Fatalf("%d lines logged for %d failed writes", n, tries)
			}
			if left, _ := filepath.Glob(filepath.Join(c.cfg.Home, "state", ".aicrew-contact-*")); len(left) != 0 {
				t.Fatalf("temporary files stay: %q", left)
			}
		})
		t.Run(at+", a stop", func(t *testing.T) {
			c, e, f, do := setup(t)
			before, _ := os.ReadFile(contactPath(c.cfg.Home))
			ctx, cancel := context.WithCancel(context.Background())
			cancel() // the request is cut and reads as no answer
			f.errs = []error{unreachable()}
			if err := do(ctx); err == nil {
				t.Fatal("a stopped loop succeeded")
			}
			if after, _ := os.ReadFile(contactPath(c.cfg.Home)); string(before) != string(after) {
				t.Fatalf("the stop was recorded: %s", after)
			}
			_ = e
		})
	}
}

// A home that records a session of another agent: a start takes it for
// none, and its own refused entry is recorded beside it.
func TestContactBesideAnotherAgentsSession(t *testing.T) {
	c := setupCrew(t)
	if err := putRecord(c.cfg.Home, State{AgentID: "another", TeamID: c.cfg.TeamID, SessionID: "s-other"}); err != nil {
		t.Fatal(err)
	}
	c.removeMember(t)
	if err := c.engine(t).Start(context.Background()); codeOf(err) != "role_forbidden" {
		t.Fatalf("the start: %v", err)
	}
	c.recorded(t, "s-other")
	c.says(t, JoinEntryRefused, contactRefused)
}

// A refresh that aicrewd refuses for good, with a code that no resume
// follows.
func TestContactOfARefusedRefresh(t *testing.T) {
	c := setupCrew(t)
	e := c.engine(t)
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.Crew = &failingCrew{Crew: e.Crew.(*Crew), at: "refresh", errs: []error{&Refusal{Status: 403, Code: "role_forbidden"}}}
	if err := e.refresh(context.Background()); codeOf(err) != "role_forbidden" {
		t.Fatalf("the refresh: %v", err)
	}
	if r := c.says(t, JoinEntryRefused, contactRefused); r.Request != askRefresh || r.Session != e.SessionID() {
		t.Fatalf("the report: %+v", r)
	}
}

// secondProofFails is a home's aimem that gives one proof and no other.
type secondProofFails struct {
	Aimem
	n *int
}

func (p secondProofFails) Proof(ctx context.Context, a, b, c string) (string, error) {
	if *p.n++; *p.n > 1 {
		return "", errAimem
	}
	return p.Aimem.Proof(ctx, a, b, c)
}

// aicrewd refuses a proof, and aimem gives no other for the same challenge.
func TestContactOfARenewedProofThatFails(t *testing.T) {
	home := t.TempDir()
	e := (&entryStub{entry: always(400, badProof)}).engine(t, home)
	e.EntryLimit = 2 * time.Hour
	proofs := 0
	e.Aimem = secondProofFails{e.Aimem, &proofs}
	if err := e.enter(context.Background(), ""); !errors.Is(err, errAimem) || proofs != 2 {
		t.Fatalf("the entry: %v after %d proofs", err, proofs)
	}
	if got := lastContact(t, home); got.Outcome != contactLocal || got.Cause != causeProof || got.Request != askEntry {
		t.Fatalf("recorded %+v", got)
	}
}

// The next contact as it is recorded: the engine's plan, held to what a
// reader takes when this host's clock is far from aicrewd's.
func TestContactDue(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct{ handleEnd, want time.Time }{
		"as planned":       {now.Add(15 * time.Minute), now.Add(10 * time.Minute)},
		"already past":     {now.Add(-time.Hour), now.Add(refreshFloor)},
		"over a day ahead": {now.Add(72 * time.Hour), now.Add(maxDue)},
	} {
		t.Run(name, func(t *testing.T) {
			e := (&entryStub{}).engine(t, t.TempDir())
			e.Now = func() time.Time { return now }
			e.handleAt, e.handleEnd, e.tokenEnds = now, tc.handleEnd, now.Add(100*time.Hour)
			e.contact(Contact{Outcome: contactEntered, Request: askEntry, Session: "s1"})
			if got := lastContact(t, e.Cfg.Home); !got.Due.Equal(tc.want) {
				t.Fatalf("due %s, want %s", got.Due, tc.want)
			}
		})
	}
}

func swap[T any](p *T, v T) func() {
	old := *p
	*p = v
	return func() { *p = old }
}

// The entry's answers that are asked again although they are final, and the
// ones that are not: through the engine's real loop, on the stub's clock.
func TestContactOfTheEntrysAnswers(t *testing.T) {
	body := func(code string) string {
		return fmt.Sprintf(`{"code":%q,"message":"secret text","next_action":"other text"}`, code)
	}
	for _, tc := range []struct {
		name          string
		stub          entryStub
		outcome, code string
	}{
		{"challenges no longer valid, until the rounds end", entryStub{entry: always(400, expired)}, contactRetrying, "challenge_invalid"},
		{"a proof refused every time", entryStub{entry: always(400, badProof)}, contactRefused, "proof_invalid"},
		{"a refusal at the challenge", entryStub{challenge: always(403, body("identity_link_required"))}, contactRefused, "identity_link_required"},
		{"a refusal at the entry", entryStub{entry: always(403, body("role_forbidden"))}, contactRefused, "role_forbidden"},
		// No session was asked for, so none ended.
		{"a stale context without a session", entryStub{entry: always(403, body("context_stale"))}, contactRefused, "context_stale"},
		{"an unknown code", entryStub{entry: always(403, body("from_a_later_release"))}, contactRefused, "from_a_later_release"},
		{"a code that is none", entryStub{entry: always(403, body("Ready\nstatus: ready"))}, contactRefused, malformedCode},
		{"no answer until join's limit", entryStub{challenge: always(502, badGateway)}, contactRetrying, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			e := tc.stub.engine(t, home)
			e.EntryLimit = 2 * time.Hour
			if tc.name == "no answer until join's limit" {
				e.EntryLimit = joinEntryLimit
			}
			if err := e.enter(context.Background(), ""); err == nil {
				t.Fatal("the entry was taken")
			}
			got := lastContact(t, home)
			if got.Outcome != tc.outcome || got.Code != tc.code || got.Request != askEntry {
				t.Fatalf("recorded %+v", got)
			}
			if raw, _ := os.ReadFile(contactPath(home)); strings.Contains(string(raw), "secret text") || strings.Contains(string(raw), "other text") {
				t.Fatalf("aicrewd's text is in the record: %s", raw)
			}
		})
	}
}

// The write against the session record's lock. While another process holds
// it, the write is tried contactTries times and given up; released in time,
// the write goes through. The writer holds the lock in no pause, so a writer
// of the session record never waits for its retries.
func TestContactWriteAndTheRecordsLock(t *testing.T) {
	left := Contact{At: time.Now(), Outcome: contactLeft, Request: askLeave}
	home := t.TempDir()
	if err := saveContact(home, "", time.Time{}, time.Now, left); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockRecord(home)
	if err != nil {
		t.Fatal(err)
	}
	pauses := 0
	defer swap(&contactPause, func() { pauses++ })()
	refused := Contact{At: time.Now(), Outcome: contactRefused, Request: askEntry, Code: "role_forbidden"}
	if err := saveContact(home, "", time.Time{}, time.Now, refused); !errors.Is(err, filelock.ErrBusy) || pauses != contactTries-1 {
		t.Fatalf("a held lock: %v after %d pauses", err, pauses)
	}
	pauses = 0
	contactPause = func() {
		if pauses++; pauses == 3 {
			unlock()
		}
	}
	if err := saveContact(home, "", time.Time{}, time.Now, refused); err != nil || pauses != 3 {
		t.Fatalf("a lock released in time: %v after %d pauses", err, pauses)
	}
	if got := lastContact(t, home); got.Outcome != contactRefused {
		t.Fatalf("recorded %+v", got)
	}

	// The replace fails as Windows refuses it; in every pause the session
	// record is written at once, by a writer that waits for nothing.
	busy := &os.LinkError{Op: "rename", Err: filelock.ErrBusy}
	defer swap(&contactRename, func(string, string) error { return busy })()
	pauses = 0
	contactPause = func() {
		pauses++
		free, err := filelock.TryLock(recordLockPath(home))
		if err != nil {
			t.Fatalf("pause %d holds the record's lock: %v", pauses, err)
		}
		free()
		if err := putRecord(home, State{AgentID: "a1", SessionID: "s1"}); err != nil {
			t.Fatal(err)
		}
	}
	// The home records a session by now, so the line of none is another's.
	if err := saveContact(home, "", time.Time{}, time.Now, refused); !errors.Is(err, errContactOther) || pauses != 1 {
		t.Fatalf("a session recorded meanwhile: %v after %d pauses", err, pauses)
	}
}

// check opens no connection to the home's aicrewd, whatever the record says.
func TestCheckSendsAicrewdNoRequest(t *testing.T) {
	e := setupCheck(t, fakeTools{}, "claude", "aimem")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int32
	served := make(chan struct{})
	go func() {
		defer close(served)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			asked.Add(1)
			c.Close()
		}
	}()
	path := filepath.Join(e.home, "agent.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.Replace(string(raw), "https://aicrew.example", "https://"+ln.Addr().String(), 1)
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []Contact{
		{Outcome: contactLeft, Request: askLeave, Session: "s1"},
		{Outcome: contactRefused, Request: askEntry, Code: "role_forbidden"},
		{Outcome: contactRetrying, Request: askEntry},
	} {
		c.At = time.Now()
		if err := saveContact(e.home, "", time.Time{}, time.Now, c); err != nil {
			t.Fatal(err)
		}
		if rep := e.check(t, "claude"); rep.Entry == nil || rep.Entry.Outcome != c.Outcome {
			t.Errorf("%s: the report is %+v", c.Outcome, rep.Entry)
		}
	}
	// The listener works: one connection of the test's own is counted.
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Read(make([]byte, 1)) // until the listener closed it
	c.Close()
	ln.Close()
	<-served
	if n := asked.Load(); n != 1 {
		t.Errorf("%d connections reached aicrewd's address, want only the test's own", n)
	}
}

// join takes what aicrewd answered it from the answer: entered and left is
// ready, a refusal is one also when it could not be recorded, and an answer
// that says neither leaves it to the record.
func TestJoinEntryReport(t *testing.T) {
	now := time.Now()
	doc := testDoc(t, "a1", "t1")
	refused := &Refusal{Code: "session_active"}
	for _, tc := range []struct {
		name    string
		made    bool
		err     error
		status  string
		outcome string
	}{
		{"entered and left", true, nil, JoinReady, entryMade},
		{"refused", false, fmt.Errorf("wrapped: %w", refused), JoinEntryRefused, contactRefused},
		{"given up after a refusal it asked again", false, &entryEnded{last: &Refusal{Code: "challenge_invalid"}}, JoinNotInSession, entryNone},
		{"no answer", false, unreachable(), JoinNotInSession, entryNone},
		{"a refused token", false, &Refusal{Code: "invalid_token"}, JoinNotInSession, entryNone},
		{"no entry made", false, nil, JoinNotInSession, entryNone},
	} {
		if r := joinEntryReport(t.TempDir(), doc, now, tc.made, tc.err); r.Status != tc.status || r.Outcome != tc.outcome {
			t.Errorf("%s: %s/%s, want %s/%s", tc.name, r.Status, r.Outcome, tc.status, tc.outcome)
		}
	}
}
