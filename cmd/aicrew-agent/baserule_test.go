package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/agent"
	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/forge/fakeforge"
)

// ruleStub answers ReadBaseRule with a fixed report and records its call.
type ruleStub struct {
	rep               forge.BaseRuleReport
	err               error
	host, token, path string
	kind              forge.Kind
	o                 forge.BaseRuleOptions
}

func (s *ruleStub) ReadBaseRule(_ context.Context, host string, k forge.Kind, token, path string, o forge.BaseRuleOptions) (forge.BaseRuleReport, error) {
	s.host, s.kind, s.token, s.path, s.o = host, k, token, path, o
	return s.rep, s.err
}

func useRuleStub(t *testing.T, s *ruleStub) {
	t.Helper()
	prev := newBaseRuleAPI
	newBaseRuleAPI = func() agent.BaseRuleAPI { return s }
	t.Cleanup(func() { newBaseRuleAPI = prev })
}

func report(status forge.Value) forge.BaseRuleReport {
	return forge.BaseRuleReport{Forge: forge.GitHub, Repository: "team/app", Branch: "main", Status: status,
		Answers: []forge.Answer{
			{Question: forge.QuestionRuleChange, Value: forge.Present, Text: "GitHub: the repository's permissions for this token: the member's identity holds no admin role"},
			{Question: forge.QuestionHubDecision, Value: status, Text: "the hub's answer", Rules: []string{"GitHub: ruleset 7 on main: line"}},
		}}
}

// `forge base-rule` reads with the home's own credential for the
// repository's host, prints the answers, and exits 0 only when the status
// is present: a finding and an unknown both exit 1.
func TestForgeBaseRuleCommand(t *testing.T) {
	f := fakeforge.New(t, "github")
	home := forgeHome(t, f)
	repo := "--repository=https://" + f.Host + "/team/app.git"
	for _, tc := range []struct {
		status forge.Value
		code   int
	}{{forge.Present, exitOK}, {forge.Finding, exitFailed}, {forge.Unknown, exitFailed}} {
		s := &ruleStub{rep: report(tc.status)}
		useRuleStub(t, s)
		code, out, errOut := runForge(t, home, "", "base-rule", repo, "--branch", "main", "--check", "hub-gate", "--app-id", "999")
		if code != tc.code {
			t.Fatalf("%s: exit %d, stderr %q", tc.status, code, errOut)
		}
		if s.host != f.Host || s.kind != forge.GitHub || s.token != fakeforge.Token || s.path != "team/app" ||
			s.o != (forge.BaseRuleOptions{Branch: "main", Check: "hub-gate", AppID: 999}) {
			t.Fatalf("%s: read with %+v", tc.status, s)
		}
		for _, want := range []string{"Base branch rule of team/app (github), branch main: " + string(tc.status),
			"rule_change: present", "hub_decision: " + string(tc.status), "    - GitHub: ruleset 7 on main: line"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: output lacks %q:\n%s", tc.status, want, out)
			}
		}
	}

	// --json carries a value per question and the overall status.
	s := &ruleStub{rep: report(forge.Unknown)}
	useRuleStub(t, s)
	code, out, _ := runForge(t, home, "", "base-rule", repo, "--json")
	var got struct {
		Status  string `json:"status"`
		Answers []struct {
			Question, Value string
		} `json:"answers"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || code != exitFailed {
		t.Fatalf("exit %d, %v: %s", code, err, out)
	}
	if got.Status != "unknown" || len(got.Answers) != 2 || got.Answers[1].Question != "hub_decision" || got.Answers[1].Value != "unknown" {
		t.Errorf("json = %+v", got)
	}

	// A failed read exits 1 and never prints the token.
	useRuleStub(t, &ruleStub{err: errors.New("the forge said " + fakeforge.Token)})
	if code, _, errOut := runForge(t, home, "", "base-rule", repo); code != exitFailed || !strings.Contains(errOut, "forge base-rule:") {
		t.Errorf("exit %d, stderr %q", code, errOut)
	}

	// An input carrying the token is refused before any read.
	stub := &ruleStub{rep: report(forge.Present)}
	useRuleStub(t, stub)
	if code, _, _ := runForge(t, home, "", "base-rule", repo, "--branch", fakeforge.Token); code != exitFailed || stub.token != "" {
		t.Errorf("exit %d, read %+v", code, stub)
	}
}

func TestForgeBaseRuleUsage(t *testing.T) {
	f := fakeforge.New(t, "github")
	home := forgeHome(t, f)
	useRuleStub(t, &ruleStub{rep: report(forge.Present)})
	for _, args := range [][]string{
		{"base-rule", "--check", "hub-gate"},
		{"base-rule", "--app-id", "999"},
		{"base-rule", "--app-id", "-1", "--check", "x"},
		{"base-rule", "extra"},
		{"base-rule", "--unknown"},
	} {
		if code, _, errOut := runForge(t, home, "", args...); code != exitUsage || !strings.Contains(errOut, "usage: aicrew-agent forge base-rule") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errOut)
		}
	}
}
