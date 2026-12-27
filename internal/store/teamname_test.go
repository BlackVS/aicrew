package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// R3, criterion 1: each entry and resume records its redemption id with the
// session, replacing the earlier one; a retried entry makes no redemption
// and keeps the original's; only the session's own token reads it, with the
// membership the hub's ensure is formed from; nothing that serializes a
// session carries it.
func TestTeamNameWithToken(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	tm := mustTeam(t, s, "t1", "crew")
	a, _ := member(t, s, tm.ID, "builder", RoleWorker)
	p := newProver(t, s)
	read := func(token Secret) (TeamNameMember, error) {
		t.Helper()
		if err := s.ConfirmToken(ctx, token.Reveal()); err != nil {
			return TeamNameMember{}, err
		}
		return s.TeamNameWithToken(ctx, token.Reveal())
	}

	ch, receipt := p.proof(a.ID, "token-"+a.ID)
	entered, sec, err := s.EnterSession(ctx, p.v, "enter", ch.ID, receipt, tm.ID, testService)
	if err != nil {
		t.Fatal(err)
	}
	m, err := read(sec.Token)
	want := TeamNameMember{TeamID: tm.ID, Hub: tm.Hub, AgentID: a.ID, Label: "builder", Role: RoleWorker,
		RedemptionID: "redemption-" + receipt.Reveal()}
	if err != nil || m != want {
		t.Fatalf("after the entry: %+v, %v; want %+v", m, err, want)
	}

	// A retry of the committed entry makes no redemption: the id stays.
	_, again, err := s.EnterSession(ctx, p.v, "enter", ch.ID, receipt, tm.ID, testService)
	if err != nil {
		t.Fatalf("retried entry: %v", err)
	}
	if m, _ := read(again.Token); m.RedemptionID != "redemption-"+receipt.Reveal() {
		t.Fatalf("after the retried entry: %+v", m)
	}

	ch2, receipt2 := p.proof(a.ID, "token-"+a.ID)
	resumed, sec2, err := s.ResumeSessionWithProof(ctx, p.v, "resume", ch2.ID, receipt2, entered.Session.ID, testService)
	if err != nil {
		t.Fatal(err)
	}
	if m, err := read(sec2.Token); err != nil || m.RedemptionID != "redemption-"+receipt2.Reveal() {
		t.Fatalf("after the resume: %+v, %v", m, err)
	}
	// The fenced generation's token, and a token that is none, read nothing.
	for name, tok := range map[string]string{"fenced": again.Token.Reveal(), "none": "no-such-token", "empty": ""} {
		if _, err := s.TeamNameWithToken(ctx, tok); !errors.Is(err, ErrTokenInvalid) {
			t.Errorf("the %s token: %v", name, err)
		}
	}

	// No serialized session, entry or recorded receipt carries the id.
	for what, v := range map[string]any{"session": resumed.Session, "entry": resumed} {
		raw, _ := json.Marshal(v)
		if strings.Contains(string(raw), "redemption") {
			t.Fatalf("the %s serializes the redemption: %s", what, raw)
		}
	}
	var leaked int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM receipts WHERE result LIKE '%redemption%'`).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("receipts carrying the redemption: %d, %v", leaked, err)
	}

	// A left session reads nothing.
	if _, err := s.LeaveWithToken(ctx, "leave", sec2.Token.Reveal()); err != nil {
		t.Fatal(err)
	}
	if _, err := read(sec2.Token); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("a left session: %v", err)
	}
}

// A session entered before schema 44 has no redemption id; the read still
// answers the membership.
func TestTeamNameWithTokenBeforeV44(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	tm := mustTeam(t, s, "t1", "crew")
	a, _ := member(t, s, tm.ID, "builder", RoleWorker)
	_, sec := newProver(t, s).enter("enter", a, tm.ID)
	b := mustBind(t, s, sec.Token)
	if _, err := s.db.Exec(`UPDATE sessions SET redemption_id = '' WHERE id = ?`, b.SessionID); err != nil {
		t.Fatal(err)
	}
	if m, err := s.TeamNameWithToken(ctx, sec.Token.Reveal()); err != nil || m.RedemptionID != "" || m.AgentID != a.ID {
		t.Fatalf("a session without a redemption: %+v, %v", m, err)
	}
}
