package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/server"
	"github.com/BlackVS/aicrew/internal/store"
)

const mailFooter = "\"Applied\" means that the hub accepted aicrewd's last call. A right that a member's own hub user gave or withdrew is not seen here.\n"

// Each state of a direction has its own text.
func TestMailText(t *testing.T) {
	coord, all := opapi.DirectionEnd{Kind: "coordinator"}, opapi.DirectionEnd{Kind: "all"}
	w1 := opapi.DirectionEnd{Kind: "member", Ref: "id-1", Label: "w1"}
	def := func(change func(*opapi.TeamDirection)) opapi.TeamDirection {
		v := opapi.TeamDirection{From: coord, To: all, On: true, Default: true}
		change(&v)
		return v
	}
	refused := opapi.TeamRight{From: "lead.crew", To: "w1.crew", Refusal: "name_inactive"}
	pending := opapi.TeamRight{From: "w1.crew", To: "lead.crew"}
	for name, c := range map[string]struct {
		problem     string
		v           opapi.TeamDirection
		withdrawing []opapi.TeamRight
		want        string
	}{
		"applied": {v: def(func(v *opapi.TeamDirection) { v.Rights, v.Given = 2, 2 }),
			want: "coordinator -> all: on (default), applied: 2 rights on the hub\n"},
		"applied while the hub is down": {problem: "hub_unavailable", v: def(func(v *opapi.TeamDirection) { v.Rights, v.Given = 1, 1 }),
			want: "coordinator -> all: on (default), applied: 1 right on the hub\n"},
		"in progress": {v: def(func(v *opapi.TeamDirection) { v.Rights, v.Given = 90, 40 }),
			want: "coordinator -> all: on (default), applying: 40 of 90 rights\n"},
		"no answer": {problem: "hub_unavailable", v: def(func(v *opapi.TeamDirection) { v.Rights = 2 }),
			want: "coordinator -> all: on (default), recorded, not yet applied (0 of 2 rights): the hub did not answer; aicrewd tries again by itself\n"},
		"hub_not_configured": {problem: "hub_not_configured", v: def(func(v *opapi.TeamDirection) { v.Rights = 1 }),
			want: "coordinator -> all: on (default), recorded, not yet applied (0 of 1 right): aicrewd's configuration has no binding for the team's hub; add it (aicrew hub add) and restart aicrewd; aicrewd applies it after that\n"},
		"team_names_no_credential": {problem: "team_names_no_credential", v: def(func(v *opapi.TeamDirection) { v.Rights = 1 }),
			want: "coordinator -> all: on (default), recorded, not yet applied (0 of 1 right): the hub binding has no credential that can carry team.names; move it to one peer credential (aicrew hub add) and restart aicrewd; aicrewd applies it after that\n"},
		"peer_credential_unreadable": {problem: "peer_credential_unreadable", v: def(func(v *opapi.TeamDirection) { v.Rights = 1 }),
			want: "coordinator -> all: on (default), recorded, not yet applied (0 of 1 right): aicrewd could not read its peer credential file and sent nothing; check the hub binding's peer_token_file; aicrewd applies it after that\n"},
		"rate_limited": {problem: "rate_limited", v: def(func(v *opapi.TeamDirection) { v.Rights = 1 }),
			want: "coordinator -> all: on (default), recorded, not yet applied (0 of 1 right): the hub limits how many calls it takes; aicrewd tries again by itself\n"},
		"hub_peer_refused": {problem: "hub_peer_refused", v: def(func(v *opapi.TeamDirection) { v.Rights = 1 }),
			want: "coordinator -> all: on (default), recorded, not yet applied (0 of 1 right): the hub refused aicrewd's peer credential; the hub's administrator checks the peer registration; aicrewd tries again by itself\n"},
		"a withdrawal and no credential file": {problem: "peer_credential_unreadable", v: opapi.TeamDirection{From: w1, To: coord, Withdrawing: []opapi.TeamRight{pending}},
			withdrawing: []opapi.TeamRight{pending},
			want: "member:id-1 (w1) -> coordinator: off, recorded, not yet applied: 1 right still to withdraw\n" +
				"the hub may still let w1.crew write to lead.crew: aicrewd could not read its peer credential file and sent nothing; " +
				"check the hub binding's peer_token_file; aicrewd applies it after that\n"},
		"a problem without a text": {problem: "later_code", v: def(func(v *opapi.TeamDirection) { v.Rights = 1 }),
			want: "coordinator -> all: on (default), recorded, not yet applied (0 of 1 right): later_code; aicrewd tries again by itself\n"},
		"no name": {v: def(func(v *opapi.TeamDirection) { v.Unnamed = []string{"w1"} }),
			want: "coordinator -> all: on (default), recorded, not yet applied\n" +
				"  not yet applied to w1: it has no hub name yet; its launcher asks for one at each start, and aicrew-agent check in the member's home shows the answer\n"},
		"no name and no hub": {problem: "team_without_hub", v: def(func(v *opapi.TeamDirection) { v.Unnamed = []string{"w1"} }),
			want: "coordinator -> all: on (default), recorded, not yet applied: the team names no hub; aicrew team register names one; aicrewd applies it after that\n" +
				"  not yet applied to w1: it has no hub name yet\n"},
		"one refused": {v: def(func(v *opapi.TeamDirection) { v.Rights, v.Given, v.Refused = 2, 1, []opapi.TeamRight{refused} }),
			want: "coordinator -> all: on (default), recorded, applied in part: 1 of 2 rights\n" +
				"  lead.crew may not write to w1.crew yet: the hub refused (name_inactive): the name w1.crew is disabled on the hub, by its administrator or by a removal or a rebind that was then refused; after the latter the member's launcher enables it at its next start; aicrewd tries again by itself\n"},
		"no coordinator": {v: def(func(v *opapi.TeamDirection) { v.Nothing = opapi.NothingNoCoordinator }),
			want: "coordinator -> all: on (default), nothing to apply: the team has no coordinator\n"},
		"no members": {v: def(func(v *opapi.TeamDirection) { v.Nothing = opapi.NothingNoMembers }),
			want: "coordinator -> all: on (default), nothing to apply: the team has no members\n"},
		"no other member": {v: def(func(v *opapi.TeamDirection) { v.Nothing = opapi.NothingNoOther }),
			want: "coordinator -> all: on (default), nothing to apply: the team has no other member\n"},
		"a removed member": {v: opapi.TeamDirection{From: opapi.DirectionEnd{Kind: "member", Ref: "id-1", Label: "w1", Removed: true}, To: all,
			On: true, Nothing: opapi.NothingRemoved},
			want: "member:id-1 (w1, removed) -> all: on, nothing to apply: the member is removed from the team; it applies again when the member is added again\n"},
		"an outside name": {v: opapi.TeamDirection{From: opapi.DirectionEnd{Kind: "name", Ref: "owner"}, To: coord, On: true, Rights: 1, Given: 1},
			want: "name:owner -> coordinator: on, applied: 1 right on the hub\n  The hub does not say whether owner exists; check its spelling.\n"},
		"off": {v: opapi.TeamDirection{From: w1, To: coord}, want: "member:id-1 (w1) -> coordinator: off\n"},
		"turned off": {v: opapi.TeamDirection{From: w1, To: coord, Changed: true},
			want: "member:id-1 (w1) -> coordinator: off\n  The sender can no longer write in the conversations it opened either. " +
				"In one that the other side opened it can go on replying: a reply needs no right.\n"},
		"off and kept": {v: opapi.TeamDirection{From: w1, To: coord, Kept: []opapi.KeptRight{{From: "w1.crew", To: "lead.crew",
			By: []opapi.DirectionEnds{{From: all, To: coord}, {From: all, To: all}}}}},
			want: "member:id-1 (w1) -> coordinator: off\n  w1.crew can still write to lead.crew: all -> coordinator, all -> all is on\n"},
		"turned off and kept": {v: opapi.TeamDirection{From: w1, To: coord, Changed: true, Kept: []opapi.KeptRight{{From: "w1.crew", To: "lead.crew",
			By: []opapi.DirectionEnds{{From: all, To: coord}}}}},
			want: "member:id-1 (w1) -> coordinator: off\n  w1.crew can still write to lead.crew: all -> coordinator is on\n"},
		"turned off and not applied": {v: opapi.TeamDirection{From: w1, To: coord, Changed: true, Withdrawing: []opapi.TeamRight{pending}},
			withdrawing: []opapi.TeamRight{pending},
			want: "member:id-1 (w1) -> coordinator: off, recorded, not yet applied: 1 right still to withdraw\n" +
				"the hub may still let w1.crew write to lead.crew; aicrewd tries again by itself\n"},
		"turned off for a removed member and not applied": {v: opapi.TeamDirection{From: opapi.DirectionEnd{Kind: "member", Ref: "id-1", Label: "w1", Removed: true},
			To: coord, Changed: true},
			withdrawing: []opapi.TeamRight{pending},
			want: "member:id-1 (w1, removed) -> coordinator: off\n" +
				"the hub may still let w1.crew write to lead.crew; aicrewd tries again by itself\n"},
		"off and not applied": {problem: "hub_unavailable", v: opapi.TeamDirection{From: w1, To: coord, Withdrawing: []opapi.TeamRight{pending}},
			withdrawing: []opapi.TeamRight{pending},
			want: "member:id-1 (w1) -> coordinator: off, recorded, not yet applied: 1 right still to withdraw\n" +
				"the hub may still let w1.crew write to lead.crew: the hub did not answer; aicrewd tries again by itself\n"},
		"a refused withdrawal": {v: def(func(v *opapi.TeamDirection) { v.Rights, v.Given = 1, 1 }),
			withdrawing: []opapi.TeamRight{{From: "a", To: "b", Refusal: "profile_disabled"}, {From: "c", To: "d"}},
			want: "coordinator -> all: on (default), applied: 1 right on the hub\n" +
				"the hub may still let a write to b: the hub refused (profile_disabled): the hub's administrator disabled the team on the hub; aicrewd tries again by itself\n" +
				"the hub may still let c write to d; aicrewd tries again by itself\n"},
	} {
		var out bytes.Buffer
		printDirections(&out, opapi.TeamDirections{TeamName: "crew", Problem: c.problem,
			Directions: []opapi.TeamDirection{c.v}, Withdrawing: c.withdrawing})
		if want := "team crew: who may write to whom\n" + c.want + mailFooter; out.String() != want {
			t.Errorf("%s:\n got %s\nwant %s", name, out.String(), want)
		}
	}
}

// The command reads the table, records a change though the hub cannot take
// it, and stores nothing on a refusal or a usage error.
func TestTeamMailCommand(t *testing.T) {
	ctx := context.Background()
	s := serve(t, server.WithHub("main", "hub-a", newSetupHub()))
	tm := decodeTeam(t, teamCLI(t, 0, "create", "-name", "crew", "-hub", "main"))
	teamCLI(t, 0, "create", "-name", "alone")
	op := operator(t)
	for label, role := range map[string]store.Role{"lead": store.RoleCoordinator, "w1": store.RoleWorker} {
		a, err := s.store.CreateAgent(ctx, op, "agent-"+label, store.NewAgent{Label: label})
		if err == nil {
			_, err = s.store.AddMember(ctx, op, "member-"+label, tm.ID, a.ID, role)
		}
		if err == nil {
			_, err = s.store.RecordTeamName(ctx, store.ReconcilerCaller(), tm.ID, a.ID, label+".crew")
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	const noCredential = "recorded, not yet applied (0 of 1 right): the hub binding has no credential that can carry team.names"
	if r := teamCLI(t, 0, "mail", "show", "-team-name", "crew"); !strings.Contains(r.stdout, "coordinator -> all: on (default), "+noCredential) {
		t.Fatalf("show: %s", r.stdout)
	}
	if r := teamCLI(t, 0, "mail", "on", "-team", tm.ID, "-from", "member:w1", "-to", "coordinator"); !strings.Contains(r.stdout, "(w1) -> coordinator: on, "+noCredential) {
		t.Fatalf("on: %s", r.stdout)
	}
	if r := teamCLI(t, 0, "mail", "off", "-team-name", "crew", "-from", "member:w1", "-to", "coordinator"); !strings.Contains(r.stdout, "(w1) -> coordinator: off\n  The sender can no longer") {
		t.Fatalf("off: %s", r.stdout)
	}
	for want, args := range map[string][]string{
		"no member of the team":  {"on", "-team-name", "crew", "-from", "member:w9", "-to", "all"},
		"the outside name is":    {"on", "-team-name", "crew", "-from", "name:local:x", "-to", "all"},
		"can only be the sender": {"on", "-team-name", "crew", "-from", "all", "-to", "name:owner"},
		"no team is named":       {"show", "-team-name", "nowhere"},
		"names no hub":           {"on", "-team-name", "alone", "-from", "all", "-to", "all"},
	} {
		if r := teamCLI(t, 1, append([]string{"mail"}, args...)...); !strings.Contains(r.stderr, want) || r.stdout != "" {
			t.Errorf("%v: %s%s", args, r.stdout, r.stderr)
		}
	}
	for _, args := range [][]string{{}, {"list"}, {"show"}, {"show", "-team", "x", "-from", "all"}, {"on", "-team", "x", "-from", "all"},
		{"off", "-team", "x", "-to", "all"}, {"on", "-from", "all", "-to", "all"}, {"on", "-team", "x", "-from", "all", "-to", "all", "more"}} {
		if r := teamCLI(t, 2, append([]string{"mail"}, args...)...); !strings.Contains(r.stderr, "aicrew team mail show") {
			t.Errorf("%v: %s", args, r.stderr)
		}
	}
	d, err := s.store.GetTeamDirections(ctx, op, tm.ID)
	if err != nil || len(d.Directions) != 2 || len(d.Rights) != 0 {
		t.Fatalf("stored: %+v, %v", d, err)
	}
}
