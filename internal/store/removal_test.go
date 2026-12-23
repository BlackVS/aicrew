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
			if err := m.s.RemoveMember(ctx, operator(t), "remove", m.id, got.AgentID, got.Revision); err != nil {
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
	m.s.SetNameDisabler(func(_ context.Context, hub, team, agent string) (bool, error) {
		if asked++; hub != "main" || team != m.id || agent != m.agent["w1"] {
			t.Errorf("disable %s %s %s", hub, team, agent)
		}
		return true, nil
	})
	if res, err := m.s.CompleteRedemption(ctx, v, "complete", code, ch.ID, v.receipt("rc-2", "hub-a", "user-new", "tok-new")); err != nil || !res.Rebound || asked != 1 {
		t.Fatalf("%+v, %v, %d disables", res, err, asked)
	}
}
