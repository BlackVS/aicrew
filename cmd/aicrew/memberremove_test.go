package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

// Whom the command removes: an agent ID names a present or a removed agent;
// a label a present one, and only while no other agent of the team has or
// had it.
func TestResolveRemoval(t *testing.T) {
	d := opapi.TeamState{TeamName: "crew",
		Members: []opapi.MemberState{{AgentID: "id-1", Label: "one"}, {AgentID: "id-2", Label: "both"}, {AgentID: "id-3", Label: "two"}, {AgentID: "id-4", Label: "two"}},
		Removed: []opapi.RemovedMember{{AgentID: "id-5", Label: "both"}, {AgentID: "id-6", Label: "gone"}, {AgentID: "id-7", Label: "gone"}}}
	for agent, want := range map[string]struct {
		id  string
		err string
	}{
		"one":  {id: "id-1"},
		"id-1": {id: "id-1"},
		"id-2": {id: "id-2"},
		"id-5": {id: "id-5"},
		"id-6": {id: "id-6"},
		"both": {err: "a present member (id-2) and of a removed one (id-5); name one by its agent ID"},
		"two":  {err: "2 members of team crew have label \"two\" (id-3, id-4)"},
		"gone": {err: "it was removed as id-6, id-7: to disable its hub name again, give the agent ID"},
		"none": {err: "has and had no member"},
		"ID-1": {err: "has and had no member"},
	} {
		id, _, err := resolveRemoval(d, agent)
		if id != want.id || (want.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), want.err)) {
			t.Errorf("%s: %q, %v", agent, id, err)
		}
	}
}

// What the command says for each answer of the hub, and that the command it
// prints is one the program takes.
func TestPrintRemoval(t *testing.T) {
	const late = "  a request for the name that the hub received before and finishes late can still enable it.\n"
	const again = "  If it is active, or to be sure without that, repeat the removal, which disables it again.\n" +
		"  Connection options that you gave as flags are needed again; they are not shown here:\n" +
		"    aicrew member remove --team team-1 --agent id-1\n"
	r := opapi.MemberRemoval{TeamID: "team-1", AgentID: "id-1", Label: "w1"}
	disabled := "  the hub answered that the name w1.crew is disabled\n" +
		"  the rights to and from it are withdrawn next; aicrew team mail show says when none is left\n" +
		"  no other agent can get the name w1.crew: give a replacement another label than w1\n" + late +
		"  The hub's administrator sees the name's state with:\n" +
		"    aimem names hub show w1.crew --hub https://HOST:PORT --admin-token-file PATH\n" + again
	for name, c := range map[string]struct {
		hub, hubName string
		already      bool
		want         string
	}{
		"disabled": {opapi.HubNameDisabled, "w1.crew", false, "aicrew: agent id-1 (w1) is removed\n" + disabled},
		"repeated": {opapi.HubNameDisabled, "w1.crew", true, "aicrew: agent id-1 (w1) was already removed; the store is unchanged\n" + disabled},
		"no name":  {opapi.HubNameNone, "", false, "aicrew: agent id-1 (w1) is removed\n  the hub answered that it has no name for this membership\n" + late + again},
		"no hub":   {opapi.HubNameNoHub, "", false, "aicrew: agent id-1 (w1) is removed\n  the team names no hub, so the agent has no hub name through it\n"},
	} {
		r.HubName, r.Name, r.AlreadyRemoved = c.hub, c.hubName, c.already
		var out bytes.Buffer
		printRemoval(&out, r)
		if out.String() != c.want {
			t.Errorf("%s:\n got %s\nwant %s", name, out.String(), c.want)
		}
		if c.hub != opapi.HubNameDisabled && strings.Contains(out.String(), "is disabled") {
			t.Errorf("%s says that the name is disabled", name)
		}
	}
}

// The command end to end against aicrewd: it names the agent before it
// removes it, and the command it prints for a repeat is run as it stands. A
// replacement with the same label is not removed by a repeat by label.
func TestMemberRemoveCommand(t *testing.T) {
	s := serve(t)
	ctx := context.Background()
	tm := decodeTeam(t, teamCLI(t, 0, "create", "-name", "crew"))
	op := operator(t)
	add := func(key string) string {
		a, err := s.store.CreateAgent(ctx, op, "agent-"+key, store.NewAgent{Label: "w1"})
		if err == nil {
			_, err = s.store.AddMember(ctx, op, "member-"+key, tm.ID, a.ID, store.RoleWorker)
		}
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	first := add("1")
	var got opapi.MemberRemoval
	r := memberCLI(t, 0, "remove", "-team-name", "crew", "-agent", "w1")
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || got.AgentID != first || got.AlreadyRemoved || got.HubName != opapi.HubNameNoHub ||
		!strings.HasPrefix(r.stderr, "aicrew: removing agent "+first+" (w1) from team crew\n") {
		t.Fatalf("remove: %v\n%s%s", err, r.stdout, r.stderr)
	}
	if r := memberCLI(t, 1, "remove", "-team", tm.ID, "-agent", "w1"); !strings.Contains(r.stderr, "it was removed as "+first) {
		t.Fatalf("a repeat by label: %s", r.stderr)
	}
	second := add("2")
	if r := memberCLI(t, 1, "remove", "-team", tm.ID, "-agent", "w1"); !strings.Contains(r.stderr, first) || !strings.Contains(r.stderr, second) || r.stdout != "" {
		t.Fatalf("a repeat by a replacement's label: %s%s", r.stdout, r.stderr)
	}
	words := strings.Fields(removeCommand(got))
	if words[0] != "aicrew" || words[1] != "member" {
		t.Fatalf("the command for a repeat: %v", words)
	}
	r = memberCLI(t, 0, words[2:]...)
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || got.AgentID != first || !got.AlreadyRemoved {
		t.Fatalf("the repeat: %v\n%s%s", err, r.stdout, r.stderr)
	}
	if m, err := s.store.ListMembers(ctx, tm.ID); err != nil || len(m) != 1 || m[0].AgentID != second {
		t.Fatalf("members %+v, %v", m, err)
	}
	for _, args := range [][]string{{"remove"}, {"remove", "-team", "x"}, {"remove", "-agent", "w1"}, {"remove", "-team", "x", "-agent", "w1", "-reason", "r"}} {
		memberCLI(t, 2, args...)
	}
}
