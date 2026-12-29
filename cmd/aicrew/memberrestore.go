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

// restoreMember is aicrew member restore: it names the agent it is about to
// bring back, does it, and says what follows by itself and what is left to a
// person (CREW-CONTRACT.md, "Bringing a removed member back").
func restoreMember(ctx context.Context, cl *opclient.Client, team, agent string, stdout, stderr io.Writer) int {
	var d opapi.TeamState
	if err := cl.Get(ctx, opapi.TeamStatePath, url.Values{"id": {team}}, &d); err != nil {
		return failed(stderr, err)
	}
	id, label, err := resolveRestore(d, agent)
	if err != nil {
		return failed(stderr, err)
	}
	fmt.Fprintf(stderr, "aicrew: restoring agent %s (%s) in team %s\n", id, label, d.TeamName)
	var res opapi.MemberRestoration
	if err := cl.Post(ctx, opapi.MemberRestorePath, opapi.MemberRestoreRequest{TeamID: team, AgentID: id}, &res); err != nil {
		return failed(stderr, err)
	}
	out := json.NewEncoder(stdout)
	out.SetIndent("", "  ")
	_ = out.Encode(res)
	printRestoration(stderr, res, d.Members)
	return 0
}

// maxEchoed bounds an agent given on the command line where a refusal
// repeats it.
const maxEchoed = 256

// resolveRestore is the agent to restore and its label. An agent ID names a
// present or a removed agent of the team; a label the one agent that has it,
// present or removed, so that a repeat by label finds the agent that the
// first run restored.
func resolveRestore(d opapi.TeamState, agent string) (id, label string, err error) {
	agents := append([]opapi.RemovedMember{}, d.Removed...)
	for _, m := range d.Members {
		agents = append(agents, opapi.RemovedMember{AgentID: m.AgentID, Label: m.Label})
	}
	var byLabel []string
	for _, a := range agents {
		if a.AgentID == agent {
			return a.AgentID, a.Label, nil
		}
		if a.Label == agent {
			byLabel = append(byLabel, a.AgentID)
		}
	}
	switch len(byLabel) {
	case 1:
		return byLabel[0], agent, nil
	case 0:
		return "", "", fmt.Errorf("team %s has and had no member with agent ID or label %q; aicrew team state lists them",
			d.TeamName, agent[:min(len(agent), maxEchoed)])
	}
	return "", "", fmt.Errorf("%d agents of team %s have or had label %q (%s); name one by its agent ID",
		len(byLabel), d.TeamName, agent, strings.Join(byLabel, ", "))
}

// printRestoration says what a restore did. before are the team's members
// as they were just before it.
func printRestoration(w io.Writer, r opapi.MemberRestoration, before []opapi.MemberState) {
	if r.AlreadyMember {
		fmt.Fprintf(w, "aicrew: agent %s (%s) is a member already, as %s; nothing was changed\n", r.AgentID, r.Label, r.Role)
	} else {
		fmt.Fprintf(w, "aicrew: agent %s (%s) is a member again, as %s\n", r.AgentID, r.Label, r.Role)
	}
	fmt.Fprintln(w, "  a running service of its home enters the team by itself, within about 10 minutes")
	fmt.Fprintln(w, "  a stopped one stays stopped; on the member's host: aicrew-agent service start --home HOME")
	if r.Name != "" {
		fmt.Fprintf(w, "  its hub name %s works again once it has entered; aicrew team mail show says when its rights are given\n", r.Name)
	}
	if p := r.Paused; p != nil {
		fmt.Fprintf(w, "  the member is paused still, %s; to end that: aicrew member resume --team %s --agent %s\n", pausedWhy(p), r.TeamID, r.AgentID)
	}
	if p := r.TeamPaused; p != nil {
		fmt.Fprintf(w, "  the team is paused, %s; to end that: aicrew team resume --team %s\n", pausedWhy(p), r.TeamID)
	}
	for _, m := range before {
		if m.AgentID == r.AgentID {
			continue
		}
		if m.Label == r.Label {
			fmt.Fprintf(w, "  agent %s has the label %s too: name either by its agent ID\n", m.AgentID, m.Label)
		}
		if m.Role == "coordinator" && r.Role == "coordinator" {
			fmt.Fprintf(w, "  agent %s (%s) is a coordinator too: only one of them can be in session\n", m.AgentID, m.Label)
		}
	}
	fmt.Fprintln(w, "  do not repeat an earlier aicrew member remove of this agent: it would remove it again")
	fmt.Fprintln(w, "  aicrewd did not ask whether the agent's aimem user still exists; aicrew team state shows when it is in session")
}

func pausedWhy(p *opapi.Pause) string {
	if p.Reason == "" {
		return "with no reason given"
	}
	return fmt.Sprintf("with the reason %q", p.Reason)
}
