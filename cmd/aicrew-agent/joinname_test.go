package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/agent"
)

// What join's text report says on stdout when this join asked for no hub
// name (task R5, table b): the reason, before check's section, over a home
// without a record and over an older record alike. The reasons are those
// internal/agent's TestJoinEnsuresTheHubName and
// TestJoinBesideAnUnusableRecordPasses get from Join. Each report is also
// printed from its own --json, and the two are the same text.
func TestJoinReportSaysTheNameWasNotEnsured(t *testing.T) {
	const lead = "hub name: not ensured by this join: "
	notEntered := func(detail string) *agent.JoinHubName {
		return &agent.JoinHubName{State: agent.JoinNameNotEntered, Detail: detail}
	}
	none := &agent.HubNameReport{State: agent.HubNamePending,
		Lines: []string{"no hub name yet: the member's next start or `aicrew-agent join` ensures it"}}
	older := &agent.HubNameReport{State: agent.HubNameNamed, Name: "worker.crew", Address: "hub:worker.crew",
		Lines: []string{"hub:worker.crew (recorded 2026-12-20T10:00:00Z)", "key file present"}}
	for _, tc := range []struct {
		name string
		hub  *agent.JoinHubName
		want string // the line; empty when the report has none
	}{
		{"another agent's record", notEntered("the home records session s-7 of another agent (a-1); end session s-7 with `x`"),
			lead + "the home records session s-7 of another agent (a-1); end session s-7 with `x`"},
		{"a record without aimem's binding", notEntered("the home records session s-7 without aimem's binding; when it has started"),
			lead + "the home records session s-7 without aimem's binding; when it has started"},
		{"a record without the team's", notEntered("the home records session s-7 but not its team's projects yet; when it has started"),
			lead + "the home records session s-7 but not its team's projects yet; when it has started"},
		{"an unreadable record", notEntered("the home's session record cannot be read; repair that first"),
			lead + "the home's session record cannot be read; repair that first"},
		{"session_active", notEntered("a member of this home holds a session in the team"),
			lead + "a member of this home holds a session in the team"},
		{"a failed entry", notEntered("join could not enter the team: aimem identity proof failed"),
			lead + "join could not enter the team: aimem identity proof failed"},
		{"a bound recorded session", &agent.JoinHubName{State: agent.JoinNameNextStart, Session: "s-7"},
			lead + "the home records session s-7, whose launcher ensures the name at its next start"},
		{"ensured", &agent.JoinHubName{State: agent.JoinNameEnsured, Address: "hub:worker.crew"}, ""},
	} {
		for record, check := range map[string]*agent.HubNameReport{"no record": none, "an older record": older} {
			t.Run(tc.name+", "+record, func(t *testing.T) {
				out := joinOutput{JoinReport: agent.JoinReport{Status: agent.JoinReady, HubName: tc.hub,
					Check: &agent.CheckReport{Status: agent.JoinReady, HubName: check}}}
				var text bytes.Buffer
				printJoinReport(&text, out)
				at := strings.Index(text.String(), "hub name: "+check.Lines[0]+"\n")
				if at < 0 {
					t.Fatalf("no check section in\n%s", text.String())
				}
				if tc.want == "" {
					if strings.Contains(text.String(), lead) {
						t.Fatalf("a not-ensured line in\n%s", text.String())
					}
				} else if n := strings.Index(text.String(), tc.want+"\n"); n < 0 || n > at {
					t.Fatalf("no line %q before check's section in\n%s", tc.want, text.String())
				}
				raw, err := json.Marshal(out)
				if err != nil {
					t.Fatal(err)
				}
				var back joinOutput
				if err := json.Unmarshal(raw, &back); err != nil {
					t.Fatal(err)
				}
				var again bytes.Buffer
				printJoinReport(&again, back)
				if again.String() != text.String() {
					t.Fatalf("the report printed from its --json differs:\n%s\nfrom\n%s", again.String(), text.String())
				}
			})
		}
	}
}
