package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/BlackVS/aicrew/internal/opapi"
)

// aicrew team mail: the team's directions of mail between hub names, "who
// may write to whom" (CREW-CONTRACT.md). show prints the table; on and off
// change one direction and print the table with what the hub has taken.

const teamMailUsage = `usage:
  aicrew team mail show (--team TEAM | --team-name NAME)
  aicrew team mail on   (--team TEAM | --team-name NAME) --from END --to END
  aicrew team mail off  (--team TEAM | --team-name NAME) --from END --to END
  END is coordinator, all, member:AGENT (an agent ID or label) or, for --from only, name:HUBNAME
` + connUsage

// runTeamMail is aicrew team mail: 0 when the table was read or the change
// recorded, whether or not the hub has taken it yet; 1 on a failure or a
// refused change; 2 on a usage error.
func runTeamMail(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	usage := func() int { fmt.Fprint(stderr, teamMailUsage); return 2 }
	if len(args) < 1 {
		return usage()
	}
	verb := args[0]
	fs := flag.NewFlagSet("aicrew team mail "+verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	cn := addConn(fs)
	tf := addTeamFlags(fs)
	from := fs.String("from", "", "who writes: coordinator, all, member:AGENT or name:HUBNAME")
	to := fs.String("to", "", "who is written to: coordinator, all or member:AGENT")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return usage()
	}
	given, ok := tf.given(stderr)
	if !ok {
		return 2
	}
	switch verb {
	case "show":
		if !given || *from != "" || *to != "" {
			return usage()
		}
	case "on", "off":
		if !given || *from == "" || *to == "" {
			return usage()
		}
	default:
		return usage()
	}
	cl, ok := cn.connect(stderr)
	if !ok {
		return 1
	}
	team, err := tf.resolve(ctx, cl)
	if err != nil {
		return failed(stderr, err)
	}
	var d opapi.TeamDirections
	if verb == "show" {
		err = cl.Get(ctx, opapi.TeamDirectionsPath, url.Values{"id": {team}}, &d)
	} else {
		on := verb == "on"
		req := opapi.DirectionRequest{TeamID: team, On: &on}
		req.From.Kind, req.From.Ref, _ = strings.Cut(*from, ":")
		req.To.Kind, req.To.Ref, _ = strings.Cut(*to, ":")
		err = cl.Post(ctx, opapi.TeamDirectionsPath, req, &d)
	}
	if err != nil {
		return failed(stderr, err)
	}
	printDirections(stdout, d)
	return 0
}

// mailProblems says why the team's hub takes no right at the moment.
var mailProblems = map[string]string{
	"hub_unavailable":    "the hub did not answer",
	"rate_limited":       "the hub limits how many calls it takes",
	"team_without_hub":   "the team names no hub; aicrew team register names one",
	"hub_not_configured": "aicrewd's configuration has no binding for the team's hub; add it (aicrew hub add) and restart aicrewd",
	"team_names_no_credential": "the hub binding has no credential that can carry team.names; " +
		"move it to one peer credential (aicrew hub add) and restart aicrewd",
	"team_names_unsupported": "the hub takes no team.names call: its aimem is older than 0.28.0, or team.names is not on " +
		"the list of aicrewd's peer credential; the hub's administrator updates it or issues the credential again with it",
	"peer_credential_unreadable": "aicrewd could not read its peer credential file and sent nothing; " +
		"check the hub binding's peer_token_file",
	"hub_peer_refused": "the hub refused aicrewd's peer credential; the hub's administrator checks the peer registration",
}

// mailRefusal is the hub's refusal of one right.
func mailRefusal(r opapi.TeamRight) string {
	why := "the hub refused (" + r.Refusal + ")"
	switch r.Refusal {
	case "name_inactive":
		return why + ": the name " + r.To + " is disabled on the hub, by its administrator or by a removal or a rebind " +
			"that was then refused; after the latter the member's launcher enables it at its next start"
	case "name_not_found":
		return why + ": the hub has no name " + r.To + " for the member; its launcher asks for one at each start"
	case "profile_disabled":
		return why + ": the hub's administrator disabled the team on the hub"
	}
	return why
}

const mailRetries = "; aicrewd tries again by itself"

// mailNext is what aicrewd does next about a problem. The first four last
// until the operator has acted, whatever aicrewd tries.
func mailNext(problem string) string {
	switch problem {
	case "team_without_hub", "hub_not_configured", "team_names_no_credential", "peer_credential_unreadable":
		return "; aicrewd applies it after that"
	}
	return mailRetries
}

func printDirections(w io.Writer, d opapi.TeamDirections) {
	problem, next := d.Problem, mailNext(d.Problem)
	if text, ok := mailProblems[problem]; ok {
		problem = text
	}
	if problem != "" {
		problem += next
	}
	fmt.Fprintf(w, "team %s: who may write to whom\n", d.TeamName)
	for _, v := range d.Directions {
		fmt.Fprintf(w, "%s: %s\n", mailArrow(v.From, v.To), mailState(v, problem))
		for _, r := range v.Refused {
			fmt.Fprintf(w, "  %s may not write to %s yet: %s%s\n", r.From, r.To, mailRefusal(r), next)
		}
		for _, label := range v.Unnamed {
			name := ""
			if problem == "" {
				name = "; its launcher asks for one at each start, and aicrew-agent check in the member's home shows the answer"
			}
			fmt.Fprintf(w, "  not yet applied to %s: it has no hub name yet%s\n", label, name)
		}
		for _, k := range v.Kept {
			by := make([]string, len(k.By))
			for i, o := range k.By {
				by[i] = mailArrow(o.From, o.To)
			}
			fmt.Fprintf(w, "  %s can still write to %s: %s is on\n", k.From, k.To, strings.Join(by, ", "))
		}
		if v.On && v.From.Kind == "name" {
			fmt.Fprintf(w, "  The hub does not say whether %s exists; check its spelling.\n", v.From.Ref)
		}
		if v.Changed && !v.On && len(v.Kept)+len(d.Withdrawing) == 0 {
			fmt.Fprintln(w, "  The sender can no longer write in the conversations it opened either. "+
				"In one that the other side opened it can go on replying: a reply needs no right.")
		}
	}
	for _, r := range d.Withdrawing {
		why := next
		if r.Refusal != "" {
			why = ": " + mailRefusal(r) + next
		} else if problem != "" {
			why = ": " + problem
		}
		fmt.Fprintf(w, "the hub may still let %s write to %s%s\n", r.From, r.To, why)
	}
	fmt.Fprintln(w, `"Applied" means that the hub accepted aicrewd's last call. A right that a member's own hub user gave or withdrew is not seen here.`)
}

// mailState is a direction's state after its two ends; problem is its text
// with what aicrewd does next, or "".
func mailState(v opapi.TeamDirection, problem string) string {
	if !v.On {
		if n := len(v.Withdrawing); n > 0 {
			return fmt.Sprintf("off, recorded, not yet applied: %s still to withdraw", rights(n))
		}
		return "off"
	}
	on := "on"
	if v.Default {
		on = "on (default)"
	}
	pending := v.Rights - v.Given
	switch {
	case v.Nothing != "":
		why := map[string]string{
			opapi.NothingNoMembers:     "the team has no members",
			opapi.NothingNoCoordinator: "the team has no coordinator",
			opapi.NothingNoOther:       "the team has no other member",
			opapi.NothingRemoved:       "the member is removed from the team; it applies again when the member is added again",
		}[v.Nothing]
		return on + ", nothing to apply: " + why
	case v.Rights == 0 && problem != "":
		return on + ", recorded, not yet applied: " + problem
	case v.Rights == 0:
		return on + ", recorded, not yet applied"
	case pending == 0:
		return fmt.Sprintf("%s, applied: %s on the hub", on, rights(v.Given))
	case problem != "":
		return fmt.Sprintf("%s, recorded, not yet applied (%d of %s): %s", on, v.Given, rights(v.Rights), problem)
	case pending == len(v.Refused):
		return fmt.Sprintf("%s, recorded, applied in part: %d of %s", on, v.Given, rights(v.Rights))
	}
	return fmt.Sprintf("%s, applying: %d of %s", on, v.Given, rights(v.Rights))
}

func rights(n int) string {
	if n == 1 {
		return "1 right"
	}
	return fmt.Sprintf("%d rights", n)
}

func mailArrow(from, to opapi.DirectionEnd) string { return mailEnd(from) + " -> " + mailEnd(to) }

// mailEnd writes an end as the command takes it, with a member's label.
func mailEnd(e opapi.DirectionEnd) string {
	switch {
	case e.Ref == "":
		return e.Kind
	case e.Removed:
		return fmt.Sprintf("%s:%s (%s, removed)", e.Kind, e.Ref, e.Label)
	case e.Label != "":
		return fmt.Sprintf("%s:%s (%s)", e.Kind, e.Ref, e.Label)
	}
	return e.Kind + ":" + e.Ref
}
