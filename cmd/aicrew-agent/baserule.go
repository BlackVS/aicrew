package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/BlackVS/aicrew/internal/agent"
	"github.com/BlackVS/aicrew/internal/forge"
)

const baseRuleUsage = `usage: aicrew-agent forge base-rule [--home DIR] [--repository URL] [--branch BRANCH] [--check NAME --app-id ID] [--json]
  Reads the base branch's rule of the repository with this home's own forge
  credential, the member's identity, and answers two questions, each
  present, finding or unknown:
    rule_change   the member's identity cannot change the branch's rule
                  (it holds no owner or admin role);
    hub_decision  no head reaches the branch without the hub's decision.
  GitHub: the branch's classic protection and every ruleset that applies to
  it are read, and hub_decision is present when one of them requires the
  check NAME bound to the hub's application ID, is enforced, and may not be
  bypassed by the member's identity. A check bound to GitHub Actions, whose
  ID is read from the forge, is a finding: any identity with write access
  can set it through a workflow. Without --check and --app-id the check is
  not judged (unknown). Gitea: the branch's protection, whether the
  member's identity may push to it or merge into it. GitLab: the member's
  role, the protected branch and who may merge into it; GitLab's answers
  rest on its documentation and were not observed on a GitLab instance.
  A read the forge refuses, a field it does not send, or a field of another
  type is unknown, never present. The overall status is a finding when any
  answer is one, else unknown when any is, else present. The repository is
  the current directory's origin unless --repository names it, and the
  branch its default branch unless --branch names it. It only reads: it
  never sets a rule. Not read, because a member's read does not show them:
  GitHub's "Allow force pushes" and "Allow deletions", which must stay off,
  and an organization's custom role that may bypass branch protection; so
  present means present as far as the member's reads show. A check that
  allows any application may be reported as bound to application -1 (not
  observed); it is a finding either way.
  Exit 0 when the status is present, 1 on a finding, an unknown answer or a
  failed read, 2 on usage.
  --home defaults to $` + agent.HomeEnv + `, which the launcher gives its client.`

// newBaseRuleAPI is the forge client `forge base-rule` uses; tests replace it.
var newBaseRuleAPI = func() agent.BaseRuleAPI { return forge.NewClient() }

// baseRuleCmd is `aicrew-agent forge base-rule`.
func baseRuleCmd(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("aicrew-agent forge base-rule", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	f := agent.ForgePR{}
	var o forge.BaseRuleOptions
	fs.StringVar(&f.Home, "home", getenv(agent.HomeEnv), "")
	fs.StringVar(&f.Repository, "repository", "", "")
	fs.StringVar(&o.Branch, "branch", "", "")
	fs.StringVar(&o.Check, "check", "", "")
	fs.Int64Var(&o.AppID, "app-id", 0, "")
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil || f.Home == "" || fs.NArg() != 0 || o.AppID < 0 ||
		(o.Check == "") != (o.AppID == 0) {
		fmt.Fprintln(stderr, baseRuleUsage)
		return exitUsage
	}
	rep, err := f.BaseRule(ctx, newBaseRuleAPI(), o)
	if err != nil {
		fmt.Fprintln(stderr, agent.RedactForgeTokens(f.Home, "forge base-rule: "+err.Error()))
		return exitFailed
	}
	var out strings.Builder
	if *asJSON {
		raw, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Fprintln(&out, string(raw))
	} else {
		printBaseRule(&out, rep)
	}
	text, ok := agent.RedactForgeOutput(f.Home, out.String())
	if !ok {
		fmt.Fprintln(stderr, text)
		return exitFailed
	}
	fmt.Fprint(stdout, text)
	if rep.Status != forge.Present {
		return exitFailed
	}
	return exitOK
}

func printBaseRule(w io.Writer, r forge.BaseRuleReport) {
	fmt.Fprintf(w, "Base branch rule of %s (%s), branch %s: %s\n", r.Repository, r.Forge, r.Branch, r.Status)
	for _, a := range r.Answers {
		fmt.Fprintf(w, "%s: %s\n  %s\n", a.Question, a.Value, a.Text)
		if len(a.Rules) > 0 {
			fmt.Fprintln(w, "  rules read:")
			for _, l := range a.Rules {
				fmt.Fprintf(w, "    - %s\n", l)
			}
		}
	}
}
