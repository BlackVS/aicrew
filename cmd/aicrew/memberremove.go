package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/opclient"
)

// removeMember is aicrew member remove: it names the agent it is about to
// remove, removes it, and says what the hub answered and what is left to the
// operator (CREW-CONTRACT.md, "Removing a member and moving an agent").
func removeMember(ctx context.Context, cl *opclient.Client, team, agent string, stdout, stderr io.Writer) int {
	var d opapi.TeamState
	if err := cl.Get(ctx, opapi.TeamStatePath, url.Values{"id": {team}}, &d); err != nil {
		return failed(stderr, err)
	}
	id, label, err := resolveRemoval(d, agent)
	if err != nil {
		return failed(stderr, err)
	}
	fmt.Fprintf(stderr, "aicrew: removing agent %s (%s) from team %s\n", id, label, d.TeamName)
	var res opapi.MemberRemoval
	if err := cl.Post(ctx, opapi.MemberRemovePath, opapi.MemberRemoveRequest{TeamID: team, AgentID: id}, &res); err != nil {
		return failed(stderr, err)
	}
	out := json.NewEncoder(stdout)
	out.SetIndent("", "  ")
	_ = out.Encode(res)
	printRemoval(stderr, res)
	return 0
}

// resolveRemoval is the agent to remove and its label. An agent ID names a
// present or a removed agent of the team. A label names a present member
// only, and only while no removed agent of the team has it too: a repeat by
// label could otherwise remove a replacement.
func resolveRemoval(d opapi.TeamState, agent string) (id, label string, err error) {
	var present, removed []string
	for _, m := range d.Members {
		if m.AgentID == agent {
			return m.AgentID, m.Label, nil
		}
		if m.Label == agent {
			present = append(present, m.AgentID)
		}
	}
	for _, m := range d.Removed {
		if m.AgentID == agent {
			return m.AgentID, m.Label, nil
		}
		if m.Label == agent {
			removed = append(removed, m.AgentID)
		}
	}
	switch {
	case len(present) == 1 && len(removed) == 0:
		return present[0], agent, nil
	case len(present)+len(removed) == 0:
		return "", "", fmt.Errorf("team %s has and had no member with agent ID or label %q; aicrew team state lists them", d.TeamName, agent)
	case len(present) == 0:
		return "", "", fmt.Errorf("no present member of team %s has label %q; it was removed as %s: to disable its hub name again, "+
			"give the agent ID", d.TeamName, agent, strings.Join(removed, ", "))
	case len(removed) == 0:
		return "", "", fmt.Errorf("%d members of team %s have label %q (%s); name one by its agent ID",
			len(present), d.TeamName, agent, strings.Join(present, ", "))
	}
	return "", "", fmt.Errorf("label %q of team %s is that of a present member (%s) and of a removed one (%s); name one by its agent ID",
		agent, d.TeamName, strings.Join(present, ", "), strings.Join(removed, ", "))
}

// removeCommand is the command that repeats a removal, without the
// connection's flags.
func removeCommand(r opapi.MemberRemoval) string {
	return "aicrew member remove --team " + r.TeamID + " --agent " + r.AgentID
}

func printRemoval(w io.Writer, r opapi.MemberRemoval) {
	if r.AlreadyRemoved {
		fmt.Fprintf(w, "aicrew: agent %s (%s) was already removed; the store is unchanged\n", r.AgentID, r.Label)
	} else {
		fmt.Fprintf(w, "aicrew: agent %s (%s) is removed\n", r.AgentID, r.Label)
	}
	switch r.HubName {
	case opapi.HubNameNoHub:
		fmt.Fprintln(w, "  the team names no hub, so the agent has no hub name through it")
		return
	case opapi.HubNameNone:
		fmt.Fprintln(w, "  the hub answered that it has no name for this membership")
	case opapi.HubNameDisabled:
		fmt.Fprintf(w, "  the hub answered that the name %s is disabled\n", r.Name)
		fmt.Fprintln(w, "  the rights to and from it are withdrawn next; aicrew team mail show says when none is left")
		fmt.Fprintf(w, "  no other agent can get the name %s: give a replacement another label than %s\n", r.Name, r.Label)
	}
	fmt.Fprintln(w, "  a request for the name that the hub received before and finishes late can still enable it.")
	if r.Name != "" {
		fmt.Fprintln(w, "  The hub's administrator sees the name's state with:")
		fmt.Fprintf(w, "    aimem names hub show %s --hub https://HOST:PORT --admin-token-file PATH\n", r.Name)
	}
	fmt.Fprintln(w, "  If it is active, or to be sure without that, repeat the removal, which disables it again.")
	fmt.Fprintln(w, "  Connection options that you gave as flags are needed again; they are not shown here:")
	fmt.Fprintf(w, "    %s\n", removeCommand(r))
}
