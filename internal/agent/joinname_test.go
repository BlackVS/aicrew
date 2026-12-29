package agent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/store"
)

// join's own ensure of the hub name, one row of task R5's table b each. The
// home has its skills, so the only conversation join enters is the name's.
func TestJoinEnsuresTheHubName(t *testing.T) {
	named := func(f func(*HubNameRecord)) *HubNameRecord {
		r := HubNameRecord{Name: "builder.crew", Address: "hub:builder.crew", Key: keyMade}
		f(&r)
		return &r
	}
	for _, tc := range []struct {
		name      string
		run       skillsRun
		badRecord bool // the home's session record is not a record
		status    string
		reason    string
		state     string
		says      []string // in the instruction, or in the progress when ready
		opened    int
		closed    int
	}{
		{name: "no session: ensured, keyed and bound, left", status: JoinReady, state: JoinNameEnsured,
			says: []string{"Hub name: hub:builder.crew, its key made and the home bound"}, opened: 1, closed: 1},
		{name: "a session recorded and held", run: skillsRun{held: true}, status: JoinNotInSession, state: JoinNameNextStart,
			says: []string{"its launcher ensures the name at its next start"}, opened: 1},
		// Before the entry nothing stops the join: the report says why, with
		// the step, and the status is what the home's last contact with
		// aicrewd says. Only a refused entry exits 1.
		{name: "a session record join cannot use", run: skillsRun{openErr: &leaveFirst{err: errors.New("session s-9 is not live"), session: "s-9"}},
			status: JoinNotInSession, state: JoinNameNotEntered,
			says: []string{"Hub name: not ensured: session s-9 is not live; end session s-9 with `aicrew-agent session leave --home"}},
		{name: "the session record is not one", badRecord: true, status: JoinEntryUnknown, state: JoinNameNotEntered,
			says: []string{"the home's session record cannot be read", "aicrew-session.json is not a session record",
				"reads the same record before it starts", "then rerun `aicrew-agent join --home"}},
		{name: "session_active", run: skillsRun{openErr: &Refusal{Status: 409, Code: "session_active"}},
			status: JoinEntryRefused, reason: "session_active", state: JoinNameNotEntered,
			says: []string{"a member of this home holds a session in the team"}},
		{name: "no entry", run: skillsRun{openErr: errors.New("aimem identity proof failed")},
			status: JoinNotInSession, state: JoinNameNotEntered,
			says: []string{"join could not enter the team: aimem identity proof failed"}},
		{name: "the registration refused", run: skillsRun{nameRec: &HubNameRecord{Code: "name_outcome_unknown", NextAction: "repeat the request"}},
			status: JoinBlocked, reason: NameNotEnsured, state: JoinNameNotYet, opened: 1, closed: 1,
			says: []string{"not ensured: name_outcome_unknown (repeat the request)", "then rerun `aicrew-agent join --home"}},
		{name: "no answer", run: skillsRun{nameRec: &HubNameRecord{Code: codeNoAnswer, NextAction: "the next start or resume ensures it again"}},
			status: JoinBlocked, reason: NameNotEnsured, state: JoinNameNotYet, opened: 1, closed: 1,
			says: []string{"not ensured: no_answer"}},
		{name: "the hub has no names", run: skillsRun{nameRec: &HubNameRecord{Code: "team_names_unsupported", NextAction: "upgrade aimem on the hub"}},
			status: JoinReady, state: JoinNameNone, opened: 1, closed: 1,
			says: []string{"Hub name: not ensured: team_names_unsupported (upgrade aimem on the hub)"}},
		{name: "an older aicrewd", run: skillsRun{nameRec: &HubNameRecord{Code: "not_found", NextAction: olderCrewNextAction}},
			status: JoinReady, state: JoinNameNone, opened: 1, closed: 1, says: []string{"The operator upgrades aicrewd"}},
		{name: "the leave failed after the name", run: skillsRun{closeErr: errors.New("aicrewd: unavailable")},
			status: JoinBlocked, reason: SessionNotLeft, state: JoinNameEnsured, opened: 1, closed: 1,
			says: []string{"the hub name builder.crew is ensured, but the session sess-1", "aicrewd: unavailable",
				"end it with `aicrew-agent session leave --home"}},
		{name: "the leave failed after a refusal", run: skillsRun{closeErr: errors.New("aicrewd: unavailable"),
			nameRec: &HubNameRecord{Code: "rate_limited", NextAction: "wait"}},
			status: JoinBlocked, reason: NameNotEnsured, state: JoinNameNotYet, opened: 1, closed: 1,
			says: []string{"the hub name was not ensured (not ensured: rate_limited (wait)), and the session sess-1"}},
		{name: "taken over while held", run: skillsRun{closeErr: errTakenOver},
			status: JoinBlocked, reason: SessionNotLeft, state: JoinNameEnsured, opened: 1, closed: 1,
			says: []string{"shows `aimem_bound` true"}},
		{name: "the key step failed", run: skillsRun{nameRec: named(func(r *HubNameRecord) { r.Key, r.KeyDetail = keyFailed, "aimem: refused" })},
			status: JoinReady, state: JoinNameEnsured, opened: 1, closed: 1,
			says: []string{"the key step failed (the next start tries again): aimem: refused"}},
		{name: "the binding step failed", run: skillsRun{nameRec: named(func(r *HubNameRecord) { r.BindError = "aimem: no service" })},
			status: JoinReady, state: JoinNameEnsured, opened: 1, closed: 1,
			says: []string{"Hub name: hub:builder.crew, its key made; the binding step failed (the next start tries again): aimem: no service\n"}},
		{name: "the deny rule absent", run: skillsRun{nameRec: named(func(r *HubNameRecord) { r.Key = keyWaiting })},
			status: JoinReady, state: JoinNameEnsured, opened: 1, closed: 1,
			says: []string{"its key waits for the home's deny rule for the key files"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setupJoin(t)
			r := tc.run
			r.supports, r.installedOK, r.projects = true, true, []string{"alpha"}
			if tc.badRecord {
				dir := filepath.Join(e.opts().Home, "state")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "aicrew-session.json"), []byte("{not json"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			rep := e.joinSkills(t, &r)
			if rep.Status != tc.status || rep.Reason != tc.reason {
				t.Fatalf("status %s/%s, want %s/%s: %s", rep.Status, rep.Reason, tc.status, tc.reason, rep.Instruction)
			}
			if rep.HubName == nil || rep.HubName.State != tc.state {
				t.Fatalf("hub name %+v, want %s", rep.HubName, tc.state)
			}
			if (rep.Next == "") != (tc.status == JoinEntryRefused) {
				t.Fatalf("the command that starts the member, for %s: %q", tc.status, rep.Next)
			}
			checkReportLine(t, rep.HubName)
			text := rep.Instruction
			if tc.status != JoinBlocked { // the name's own line is progress there
				text = e.out.String()
			}
			for _, w := range tc.says {
				if !strings.Contains(text, w) {
					t.Errorf("no %q in %q", w, text)
				}
			}
			if r.opened != tc.opened || r.closed != tc.closed || len(r.installs) != 0 {
				t.Fatalf("opened %d, closed %d, installs %q; want %d, %d", r.opened, r.closed, r.installs, tc.opened, tc.closed)
			}
			r.saysMade(t, rep)
			// A conversation join did not open gets no ensure: no proof of
			// join's is used beside a member's session.
			if r.held && r.named != 0 {
				t.Fatalf("an ensure inside a held conversation")
			}
		})
	}
}

// A long error does not cut the step off the line: it ends with the whole
// rerun, and it stays one line.
func TestJoinReportLineKeepsTheStep(t *testing.T) {
	e := setupJoin(t)
	r := &skillsRun{supports: true, installedOK: true, projects: []string{"alpha"},
		openErr: &leaveFirst{session: "s-9", err: errors.New("first\nsecond " + strings.Repeat("x", 5000))}}
	rep := e.joinSkills(t, r)
	l := rep.HubName.ReportLine()
	if !strings.HasSuffix(l, "then rerun `"+joinRerun(e.opts().Home)+"`") || strings.Contains(l, "\n") || strings.Contains(l, strings.Repeat("x", maxRecordText+1)) {
		t.Fatalf("report line %q", l)
	}
}

// checkReportLine: a join that asked for no name has a report line with the
// reason, and no other state has one.
func checkReportLine(t *testing.T, n *JoinHubName) {
	t.Helper()
	l := n.ReportLine()
	switch n.State {
	case JoinNameNotEntered:
		if n.Detail == "" || l != "hub name: not ensured by this join: "+n.Detail {
			t.Fatalf("report line %q for %+v", l, n)
		}
	case JoinNameNextStart:
		if !strings.HasPrefix(l, "hub name: not ensured by this join: ") || !strings.Contains(l, n.Session) {
			t.Fatalf("report line %q for %+v", l, n)
		}
	default:
		if l != "" {
			t.Fatalf("report line %q for %+v", l, n)
		}
	}
}

// A check that blocks the home leaves the name to the rerun: no entry.
func TestJoinBlockedByTheCheckEntersNothing(t *testing.T) {
	e := setupJoin(t)
	r := &skillsRun{supports: true, projects: []string{"alpha"}, installErr: errors.New("no network")}
	rep := e.joinSkills(t, r)
	if rep.Status != JoinBlocked || r.named != 0 || rep.HubName == nil || rep.HubName.State != JoinNameWaiting {
		t.Fatalf("report %s/%s, named %d, hub name %+v", rep.Status, rep.Reason, r.named, rep.HubName)
	}
}

// The skills' conversation ensured the name, and the check still blocks
// after the install: the report gives the name, not "waiting".
func TestJoinReportsTheNameTheSkillsConversationEnsured(t *testing.T) {
	e := setupJoin(t)
	r := &skillsRun{supports: true, projects: []string{"alpha"}, blockAfter: true}
	rep := e.joinSkills(t, r)
	if rep.Status != JoinBlocked || r.opened != 1 || r.named != 1 || rep.HubName == nil || rep.HubName.State != JoinNameEnsured {
		t.Fatalf("report %s/%s, opened %d, named %d, hub name %+v", rep.Status, rep.Reason, r.opened, r.named, rep.HubName)
	}
}

// A join that entered for the skills and is refused when it enters again
// for the name reports the refusal: the last entry decides.
func TestJoinReportsItsLastEntry(t *testing.T) {
	e := setupJoin(t)
	r := &skillsRun{supports: true, projects: []string{"alpha"}}
	r.open = func(context.Context, string) (Conversation, error) {
		if r.opened++; r.opened > 1 {
			// As the real opening, with join's contact beside the refusal.
			return Conversation{Contact: func() (Contact, error) {
				return Contact{At: time.Now(), Outcome: contactRefused, Request: askEntry, Code: "role_forbidden"}, nil
			}}, &Refusal{Code: "role_forbidden"}
		}
		return Conversation{SessionID: "sess-1", Projects: r.projects, Close: func(context.Context) error { return nil }}, nil
	}
	rep := e.joinSkills(t, r)
	if r.opened != 2 || rep.Status != JoinEntryRefused || rep.Reason != "role_forbidden" {
		t.Fatalf("report %s/%s after %d entries", rep.Status, rep.Reason, r.opened)
	}
	if rep.Next != "" {
		t.Fatalf("a refused member is told to start: %q", rep.Next)
	}
}

// A code that only the cleaning turns into a definitive one is no
// definitive refusal: join, with the real ensure behind it, blocks, and
// check says the retry. The three codes as they are pass (exit 0).
func TestJoinTakesNoCleanedCodeAsDefinitive(t *testing.T) {
	for _, code := range nameUnavailable {
		for _, tc := range []struct {
			name, sent    string
			status, state string
			check         string
		}{
			{"as it is", code, JoinReady, JoinNameNone, "no hub name: " + code},
			{"a newline inside", code[:4] + `\n` + code[4:], JoinBlocked, JoinNameNotYet, "no hub name yet: http_503 ("},
			{"a control character first", `\u0007` + code, JoinBlocked, JoinNameNotYet, "no hub name yet: http_503 ("},
		} {
			t.Run(code+", "+tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, `{"code":"`+tc.sent+`","message":"m","retryable":true}`)
				}))
				defer srv.Close()
				e := setupJoin(t)
				r := &skillsRun{supports: true, installedOK: true, projects: []string{"alpha"}}
				r.ensure = func(ctx context.Context) (HubNameRecord, bool) {
					eng, _ := nameEngine(t, e.opts().Home, "claude", nil)
					eng.Crew = &Crew{base: srv.URL, client: srv.Client()}
					return eng.ensureName(ctx)
				}
				rep := e.joinSkills(t, r)
				if rep.Status != tc.status || rep.HubName.State != tc.state || (tc.status == JoinBlocked) != (rep.Reason == NameNotEnsured) {
					t.Fatalf("join %s/%s, hub name %+v", rep.Status, rep.Reason, rep.HubName)
				}
				if l := rep.Check.HubName.Lines; len(l) != 2 || !strings.HasPrefix(l[0], tc.check) {
					t.Fatalf("check says %q, want %q", l, tc.check)
				}
			})
		}
	}
}

// The skills' conversation ensured the name and was not left: the check in
// the report shows the name, though the check ran before the ensure.
func TestJoinReportsTheNameOfASessionNotLeft(t *testing.T) {
	e := setupJoin(t)
	r := &skillsRun{supports: true, projects: []string{"alpha"}, closeErr: errors.New("aicrewd: unavailable")}
	r.ensure = func(context.Context) (HubNameRecord, bool) {
		rec := HubNameRecord{At: time.Now(), Name: "builder.crew", Address: "hub:builder.crew", Key: keyMade}
		if err := SaveHubNameRecord(e.opts().Home, rec); err != nil {
			t.Fatal(err)
		}
		return rec, true
	}
	rep := e.joinSkills(t, r)
	if rep.Status != JoinBlocked || rep.HubName.State != JoinNameEnsured || r.checks != 1 {
		t.Fatalf("join %s/%s after %d checks, hub name %+v", rep.Status, rep.Reason, r.checks, rep.HubName)
	}
	if h := rep.Check.HubName; h == nil || h.Name != "builder.crew" {
		t.Fatalf("check's section %+v", h)
	}
}

// The three session records heldConversation stops on, through its own
// errors: with the skills present the join passes as before R5 (exit 0),
// enters nothing and names the step that ends the session.
func TestJoinBesideAnUnusableRecordPasses(t *testing.T) {
	for _, tc := range []struct {
		name string
		st   func(cfg Config) State
		says string
	}{
		{"another agent's", func(Config) State {
			return State{SessionID: "s-7", AgentID: "01a00000-0000-7000-8000-000000000000", AimemFile: "/f"}
		}, "of another agent"},
		{"without aimem's binding", func(cfg Config) State { return State{SessionID: "s-7", AgentID: cfg.AgentID} },
			"shows `aimem_bound` true"},
		{"without the team's record", func(cfg Config) State {
			return State{SessionID: "s-7", AgentID: cfg.AgentID, AimemFile: "/f"}
		}, "not its team's projects yet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setupJoin(t)
			r := &skillsRun{supports: true, installedOK: true, projects: []string{"alpha"}}
			code := e.invite(t, "inv-"+t.Name(), store.RoleWorker)
			reads := 0
			deps := e.deps(&recCrew{}, activeAimem(), &reads, code)
			deps.check, deps.skills = r.check, r.deps()
			deps.skills.Open = func(_ context.Context, home string) (Conversation, error) {
				cfg, err := LoadConfig(home)
				if err != nil {
					return Conversation{}, err
				}
				return heldConversation(home, cfg, tc.st(cfg))
			}
			rep, err := Join(context.Background(), e.opts(), deps)
			if err != nil || rep.Status != JoinNotInSession || rep.Reason != "" {
				t.Fatalf("join: %v %s/%s: %s", err, rep.Status, rep.Reason, rep.Instruction)
			}
			if rep.HubName == nil || rep.HubName.State != JoinNameNotEntered || rep.HubName.Session != "s-7" ||
				!strings.Contains(rep.HubName.Detail, tc.says) || !strings.Contains(rep.HubName.Detail, "session leave --home") {
				t.Fatalf("hub name %+v", rep.HubName)
			}
			checkReportLine(t, rep.HubName)
			if r.named != 0 {
				t.Fatal("an ensure beside the recorded session")
			}
		})
	}
}
