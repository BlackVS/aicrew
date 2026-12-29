package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The store's part of a restore; the act as a whole is tested against a hub
// in internal/server/restore_test.go.

func removed(t *testing.T, m *mailTeam, label string) string {
	t.Helper()
	ctx, id := context.Background(), m.agent[label]
	l, err := m.s.MemberToRemove(ctx, operator(t), m.id, id)
	if err == nil {
		err = m.s.RemoveMember(ctx, operator(t), "remove-"+label, m.id, id, l.Revision, label+".crew")
	}
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// One interruption: a restore that fails before its commit leaves the agent
// removed and writes no audit line; the rerun restores it, and a rerun after
// the commit, whose answer was lost, changes nothing.
func TestRestoreInterrupted(t *testing.T) {
	ctx, m := context.Background(), newMailTeam(t)
	id := removed(t, m, "w1")
	row := func() (gone bool, revision int64) {
		t.Helper()
		if err := m.s.db.QueryRow(`SELECT removed, revision FROM memberships WHERE team_id = ? AND agent_id = ?`, m.id, id).Scan(&gone, &revision); err != nil {
			t.Fatal(err)
		}
		return gone, revision
	}
	injected, audits := errors.New("aicrewd stopped"), count(t, m.s, "audit")
	m.s.beforeReceipt = func(string) error { return injected }
	if _, err := m.s.RestoreMember(ctx, operator(t), "r1", m.id, id); !errors.Is(err, injected) {
		t.Fatalf("got %v", err)
	}
	m.s.beforeReceipt = nil
	if gone, rev := row(); !gone || rev != 2 || count(t, m.s, "audit") != audits {
		t.Fatalf("after the stop: removed %v, revision %d, %d audit lines", gone, rev, count(t, m.s, "audit")-audits)
	}
	want := RestoredMember{TeamID: m.id, AgentID: id, Label: "w1", Role: RoleWorker, Name: "w1.crew"}
	if got, err := m.s.RestoreMember(ctx, operator(t), "r2", m.id, id); err != nil || got != want {
		t.Fatalf("the rerun: %+v, %v", got, err)
	}
	want.AlreadyMember = true
	if got, err := m.s.RestoreMember(ctx, operator(t), "r3", m.id, id); err != nil || got != want {
		t.Fatalf("the rerun after the commit: %+v, %v", got, err)
	}
	if gone, rev := row(); gone || rev != 3 {
		t.Fatalf("after the reruns: removed %v, revision %d", gone, rev)
	}
}

// Only the operator restores; the bound comes before the wait for the
// agent's name, and a refusal repeats no ID over the bound.
func TestRestoreRefused(t *testing.T) {
	ctx, m := context.Background(), newMailTeam(t)
	id := removed(t, m, "w1")
	for name, c := range map[string]Caller{"zero": {}, "reconciler": ReconcilerCaller(), "agent": agentCaller(t, m.agent["w2"])} {
		for _, agent := range []string{id, ""} { // the caller is checked before the ID
			if _, err := m.s.RestoreMember(ctx, c, "c-"+name, m.id, agent); !errors.Is(err, ErrForbidden) {
				t.Errorf("%s, agent %q: %v", name, agent, err)
			}
		}
	}
	long := strings.Repeat("x", maxRefLen+1)
	release, err := m.s.HoldAgentName(ctx, long)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for name, ids := range map[string][2]string{"no team": {"", id}, "no agent": {m.id, ""}, "a long team": {long, id}, "a long agent": {m.id, long}} {
		if _, err := m.s.RestoreMember(ctx, operator(t), "b-"+name, ids[0], ids[1]); !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "xxx") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if ms, err := m.s.ListMembers(ctx, m.id); err != nil || len(ms) != 2 {
		t.Fatalf("members %+v, %v", ms, err)
	}
}

// Every role comes back as it was.
func TestRestoreKeepsTheRole(t *testing.T) {
	ctx, m := context.Background(), newMailTeam(t)
	m.join("i1", RoleIndependent)
	for label, role := range map[string]Role{"lead": RoleCoordinator, "w1": RoleWorker, "i1": RoleIndependent} {
		id := removed(t, m, label)
		if got, err := m.s.RestoreMember(ctx, operator(t), "restore-"+label, m.id, id); err != nil || got.Role != role || got.AlreadyMember {
			t.Errorf("%s: %+v, %v", label, got, err)
		}
	}
}
