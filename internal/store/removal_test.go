package store

import (
	"context"
	"errors"
	"testing"
)

// The store's part of a removal and a rebind (aicrew task R7); the acts as a
// whole are tested against a hub in internal/server/removal_test.go.

// Only the operator reads a membership to remove. One that never was is not
// found; a removed one is, with its label and its team's hub.
func TestMemberToRemove(t *testing.T) {
	ctx := context.Background()
	m := newMailTeam(t)
	for name, c := range map[string]Caller{"zero": {}, "reconciler": ReconcilerCaller()} {
		if _, err := m.s.MemberToRemove(ctx, c, m.id, m.agent["w1"]); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := m.s.MemberToRemove(ctx, operator(t), m.id, "w1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a label: %v", err)
	}
	for i, removed := range []bool{false, true} {
		got, err := m.s.MemberToRemove(ctx, operator(t), m.id, m.agent["w1"])
		want := LeavingMember{TeamID: m.id, AgentID: m.agent["w1"], Label: "w1", Hub: "main", Removed: removed, Revision: int64(i + 1)}
		if err != nil || got != want {
			t.Fatalf("%+v, %v, want %+v", got, err, want)
		}
		if !removed {
			if err := m.s.RemoveMember(ctx, operator(t), "remove", m.id, got.AgentID, got.Revision, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A store that was given no disable moves no agent of a team with a hub: it
// never skips the step.
func TestRebindNeedsTheDisabler(t *testing.T) {
	ctx := context.Background()
	m := newMailTeam(t)
	v := newFakeVerifier()
	code := newCode(t)
	if _, err := m.s.IssueInvitation(ctx, operator(t), "invite", InvitationRequest{Purpose: PurposeRebind, HubID: "hub-a", TeamID: m.id,
		Role: RoleWorker, AgentID: m.agent["w1"], ExpectedUserID: "user-new"}, code); err != nil {
		t.Fatal(err)
	}
	ch, err := m.s.BeginRedemption(ctx, "begin", code)
	if err != nil {
		t.Fatal(err)
	}
	before, err := m.s.GetAgent(ctx, m.agent["w1"])
	if err != nil {
		t.Fatal(err)
	}
	rc := v.receipt("rc-1", "hub-a", "user-new", "tok-new")
	if _, err := m.s.CompleteRedemption(ctx, v, "complete", code, ch.ID, rc); err == nil {
		t.Fatal("the agent moved without a disable")
	}
	if now, err := m.s.GetAgent(ctx, m.agent["w1"]); err != nil || *now.Linked != *before.Linked {
		t.Fatalf("the link: %+v, %v", now.Linked, err)
	}
	asked := 0
	m.s.SetNameDisabler(func(_ context.Context, hub, team, agent string) (string, error) {
		if asked++; hub != "main" || team != m.id || agent != m.agent["w1"] {
			t.Errorf("disable %s %s %s", hub, team, agent)
		}
		return "w1.crew", nil
	})
	if res, err := m.s.CompleteRedemption(ctx, v, "complete", code, ch.ID, v.receipt("rc-2", "hub-a", "user-new", "tok-new")); err != nil || !res.Rebound || asked != 1 {
		t.Fatalf("%+v, %v, %d disables", res, err, asked)
	}
}

// A direction that names a member's hub name as an outside sender ends with
// the membership: its rights are withdrawn, and a member that joins later
// gives the name none. The operator can turn it on again.
func TestANamedSenderEndsWithTheMember(t *testing.T) {
	ctx := context.Background()
	for _, act := range []string{"removal", "rebind"} {
		t.Run(act, func(t *testing.T) {
			m := newMailTeam(t)
			m.must(endName("w9.crew"), endAll, true)
			m.must(endName("w9.crew"), endMember("w1"), true)
			m.must(endName("owner"), endMember("w1"), true)
			m.join("w9", RoleWorker)
			m.name("w9", "w9.crew")
			m.drain()
			// A right that waits after a refusal is withdrawn at once too.
			waits := RightCall{TeamID: m.id, RightKey: RightKey{ToAgent: m.agent["w1"], ToName: "w1.crew", Sender: "w9.crew"}, Give: true}
			if err := m.s.RightRefused(ctx, ReconcilerCaller(), waits, "name_inactive"); err != nil {
				t.Fatal(err)
			}
			if act == "removal" {
				lm, err := m.s.MemberToRemove(ctx, operator(t), m.id, m.agent["w9"])
				if err != nil {
					t.Fatal(err)
				}
				if err := m.s.RemoveMember(ctx, operator(t), "remove", m.id, lm.AgentID, lm.Revision, "w9.crew"); err != nil {
					t.Fatal(err)
				}
			} else {
				v, code := newFakeVerifier(), newCode(t)
				m.s.SetNameDisabler(func(context.Context, string, string, string) (string, error) { return "w9.crew", nil })
				if _, err := m.s.IssueInvitation(ctx, operator(t), "invite", InvitationRequest{Purpose: PurposeRebind, HubID: "hub-a", TeamID: m.id,
					Role: RoleWorker, AgentID: m.agent["w9"], ExpectedUserID: "user-new"}, code); err != nil {
					t.Fatal(err)
				}
				ch, err := m.s.BeginRedemption(ctx, "begin", code)
				if err != nil {
					t.Fatal(err)
				}
				if res, err := m.s.CompleteRedemption(ctx, v, "complete", code, ch.ID, v.receipt("rc", "hub-a", "user-new", "tok-new")); err != nil || !res.Rebound {
					t.Fatalf("%+v, %v", res, err)
				}
			}
			m.want("the act", m.drain(), "withdraw w9.crew>lead.crew, withdraw w9.crew>w1.crew, withdraw w9.crew>w2.crew, withdraw lead.crew>w9.crew")
			m.join("w10", RoleWorker)
			m.name("w10", "w10.crew")
			m.want("a later member", m.drain(), "give lead.crew>w10.crew")
			m.must(endName("w9.crew"), endMember("w1"), true)
			m.want("on again", m.drain(), "give w9.crew>w1.crew")
			m.must(endName("owner"), endMember("w1"), false)
			m.want("the other name had kept its direction", m.drain(), "withdraw owner>w1.crew")
		})
	}
}
