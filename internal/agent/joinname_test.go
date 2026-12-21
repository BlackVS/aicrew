package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
		{name: "a session recorded and held", run: skillsRun{held: true}, status: JoinReady, state: JoinNameNextStart,
			says: []string{"its launcher ensures the name at its next start"}, opened: 1},
		{name: "a session aicrewd no longer knows", run: skillsRun{openErr: &leaveFirst{err: errors.New("session s-9 is not live"), session: "s-9"}},
			status: JoinBlocked, reason: NameNotEnsured, state: JoinNameNotYet,
			says: []string{"end session s-9 with `aicrew-agent session leave --home", "then rerun `aicrew-agent join --home"}},
		{name: "the session record is not one", badRecord: true, status: JoinBlocked, reason: NameNotEnsured, state: JoinNameNotYet,
			says: []string{"the home's session record cannot be read", "aicrew-session.json is not a session record"}},
		{name: "session_active", run: skillsRun{openErr: &Refusal{Status: 409, Code: "session_active"}},
			status: JoinBlocked, reason: NameNotEnsured, state: JoinNameNotYet,
			says: []string{"a member of this home holds a session in the team", "when it has started"}},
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
			says: []string{"the binding step failed (the next start tries again): aimem: no service"}},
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
			text := rep.Instruction
			if tc.status == JoinReady {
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
			// A conversation join did not open gets no ensure: no proof of
			// join's is used beside a member's session.
			if r.held && r.named != 0 {
				t.Fatalf("an ensure inside a held conversation")
			}
		})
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
