package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

// Whom the command restores: an agent ID names a present or a removed agent,
// a label the one agent that has or had it. A refusal repeats at most 256
// bytes of what it was given, quoted.
func TestResolveRestore(t *testing.T) {
	d := opapi.TeamState{TeamName: "crew",
		Members: []opapi.MemberState{{AgentID: "id-1", Label: "one"}, {AgentID: "id-2", Label: "both"}, {AgentID: "id-3", Label: "two"}, {AgentID: "id-4", Label: "two"}},
		Removed: []opapi.RemovedMember{{AgentID: "id-5", Label: "both"}, {AgentID: "id-6", Label: "gone"}, {AgentID: "id-7", Label: "old"}, {AgentID: "id-8", Label: "old"}}}
	for agent, want := range map[string]struct {
		id  string
		err string
	}{
		"gone":                   {id: "id-6"},
		"one":                    {id: "id-1"},
		"id-1":                   {id: "id-1"},
		"id-2":                   {id: "id-2"},
		"id-5":                   {id: "id-5"},
		"id-6":                   {id: "id-6"},
		"both":                   {err: `2 agents of team crew have or had label "both" (id-5, id-2); name one by its agent ID`},
		"two":                    {err: `have or had label "two" (id-3, id-4)`},
		"old":                    {err: `have or had label "old" (id-7, id-8)`},
		"none":                   {err: `team crew has and had no member with agent ID or label "none"; aicrew team state lists them`},
		"ID-6":                   {err: "has and had no member"},
		" id-6":                  {err: "has and had no member"},
		"a\nb\x1b[1m":            {err: `label "a\nb\x1b[1m"`},
		strings.Repeat("a", 300): {err: `label "` + strings.Repeat("a", 256) + `";`},
	} {
		id, _, err := resolveRestore(d, agent)
		if id != want.id || (want.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), want.err)) {
			t.Errorf("%.20q: %q, %v", agent, id, err)
		}
	}
}

// What the command says for each state of the member and its team.
func TestPrintRestoration(t *testing.T) {
	const enters = "  a running service of its home enters the team by itself, within about 10 minutes\n" +
		"  a stopped one stays stopped; on the member's host: aicrew-agent service start --home HOME\n"
	const name = "  its hub name w1.crew works again once it has entered; aicrew team mail show says when its rights are given\n"
	const last = "  do not repeat an earlier aicrew member remove of this agent: it would remove it again\n" +
		"  aicrewd did not ask whether the agent's aimem user still exists; aicrew team state shows when it is in session\n"
	const again = "aicrew: agent id-1 (w1) is a member again, as worker\n"
	others := []opapi.MemberState{{AgentID: "id-1", Label: "w1", Role: "worker"}, {AgentID: "id-2", Label: "w2", Role: "worker"}, {AgentID: "id-3", Label: "lead", Role: "coordinator"}}
	for what, c := range map[string]struct {
		change func(*opapi.MemberRestoration)
		before []opapi.MemberState
		want   string
	}{
		"restored": {func(*opapi.MemberRestoration) {}, others, again + enters + name + last},
		"a repeat": {func(r *opapi.MemberRestoration) { r.AlreadyMember = true }, others,
			"aicrew: agent id-1 (w1) is a member already, as worker; nothing was changed\n" + enters + name + last},
		"no name": {func(r *opapi.MemberRestoration) { r.Name = "" }, nil, again + enters + last},
		"paused": {func(r *opapi.MemberRestoration) {
			r.Paused, r.TeamPaused = &opapi.Pause{Reason: "a check"}, &opapi.Pause{}
		}, others, again + enters + name +
			"  the member is paused still, with the reason \"a check\"; to end that: aicrew member resume --team team-1 --agent id-1\n" +
			"  the team is paused, with no reason given; to end that: aicrew team resume --team team-1\n" + last},
		"the label of another": {func(*opapi.MemberRestoration) {}, append(others[1:], opapi.MemberState{AgentID: "id-9", Label: "w1", Role: "worker"}),
			again + enters + name + "  agent id-9 has the label w1 too: name either by its agent ID\n" + last},
		"another coordinator": {func(r *opapi.MemberRestoration) { r.Role = "coordinator" }, others,
			"aicrew: agent id-1 (w1) is a member again, as coordinator\n" + enters + name +
				"  agent id-3 (lead) is a coordinator too: only one of them can be in session\n" + last},
	} {
		r := opapi.MemberRestoration{TeamID: "team-1", AgentID: "id-1", Label: "w1", Role: "worker", Name: "w1.crew"}
		c.change(&r)
		var out bytes.Buffer
		printRestoration(&out, r, c.before)
		if out.String() != c.want {
			t.Errorf("%s:\n got %s\nwant %s", what, out.String(), c.want)
		}
	}
}

// The command end to end against aicrewd, by label and by ID: a removed
// member comes back, a repeat changes nothing, and the commands it prints
// for the pauses are run as they stand. A label that two agents have is
// refused with both IDs, and a refusal prints nothing on standard output.
func TestMemberRestoreCommand(t *testing.T) {
	s := serve(t)
	ctx, op := context.Background(), operator(t)
	tm := decodeTeam(t, teamCLI(t, 0, "create", "-name", "crew"))
	add := func(key string) string {
		a, err := s.store.CreateAgent(ctx, op, "agent-"+key, store.NewAgent{Label: "w1"})
		if err == nil {
			_, err = s.store.AddMember(ctx, op, "member-"+key, tm.ID, a.ID, store.RoleIndependent)
		}
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	restored := func(already bool, args ...string) (opapi.MemberRestoration, string) {
		t.Helper()
		var got opapi.MemberRestoration
		r := memberCLI(t, 0, append([]string{"restore"}, args...)...)
		if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || got.AlreadyMember != already || got.Role != "independent" {
			t.Fatalf("restore %v: %v\n%s%s", args, err, r.stdout, r.stderr)
		}
		return got, r.stderr
	}
	first := add("1")
	memberCLI(t, 0, "pause", "-team", tm.ID, "-agent", "w1", "-reason", "a check")
	memberCLI(t, 0, "remove", "-team", tm.ID, "-agent", "w1")
	teamCLI(t, 0, "pause", "-team", tm.ID)
	got, said := restored(false, "-team-name", "crew", "-agent", "w1")
	if got.AgentID != first || got.Paused == nil || got.TeamPaused == nil || !strings.HasPrefix(said, "aicrew: restoring agent "+first+" (w1) in team crew\n") {
		t.Fatalf("%+v\n%s", got, said)
	}
	ran := 0
	for _, line := range strings.Split(said, "\n") {
		if _, command, ok := strings.Cut(line, "to end that: aicrew "); ok {
			if r := cli(t, strings.Fields(command)...); r.code != 0 || !strings.Contains(r.stdout, `"changed": true`) {
				t.Fatalf("the printed command %q: %d %s%s", command, r.code, r.stdout, r.stderr)
			}
			ran++
		}
	}
	if ran != 2 {
		t.Fatalf("%d printed commands ran:\n%s", ran, said)
	}
	if got, _ := restored(true, "-team", tm.ID, "-agent", "w1"); got.AgentID != first || got.Paused != nil || got.TeamPaused != nil {
		t.Fatalf("the repeat by label: %+v", got)
	}

	memberCLI(t, 0, "remove", "-team", tm.ID, "-agent", first)
	second := add("2")
	refused := func(says ...string) {
		t.Helper()
		r := memberCLI(t, 1, "restore", "-team", tm.ID, "-agent", says[0])
		for _, w := range says {
			if !strings.Contains(r.stderr, w) || r.stdout != "" {
				t.Fatalf("the refusal lacks %q: %s%s", w, r.stdout, r.stderr)
			}
		}
	}
	refused("w1", first, second)
	refused("nobody", "has and had no member")
	if m, err := s.store.ListMembers(ctx, tm.ID); err != nil || len(m) != 1 || m[0].AgentID != second {
		t.Fatalf("members after the refusals %+v, %v", m, err)
	}
	if _, said := restored(false, "-team", tm.ID, "-agent", first); !strings.Contains(said, "agent "+second+" has the label w1 too") {
		t.Fatalf("the other agent is not named:\n%s", said)
	}
	if r := memberCLI(t, 1, "restore", "-team-name", "nowhere", "-agent", first); r.stdout != "" {
		t.Fatalf("an unknown team: %s", r.stdout)
	}
	for _, args := range [][]string{{"restore"}, {"restore", "-team", "x"}, {"restore", "-agent", "w1"}, {"restore", "-team", "x", "-agent", ""},
		{"restore", "-team", "x", "-agent", "w1", "-reason", "r"}, {"restore", "-team", "x", "-agent", "w1", "more"}, {"restore", "-team", "x", "-team-name", "y", "-agent", "w1"}} {
		memberCLI(t, 2, args...)
	}
}

// aicrewd refuses the restore after the command has read the team's state,
// or its answer is lost: exit 1 with the reason, nothing on standard output,
// and no word that the agent is a member. After a lost answer the rerun
// finds a member and exits 0.
func TestMemberRestoreNotMade(t *testing.T) {
	serve(t) // for the operator's credential; the calls below go to the stand-in
	refuse := func(status int, code, message string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(opapi.Error{Code: code, Message: message})
		}
	}
	for name, c := range map[string]struct {
		post func(http.ResponseWriter)
		say  string
	}{
		"another act holds the agent": {refuse(http.StatusServiceUnavailable, opapi.CodeInProgress, "the member was not restored. Repeat."), "the member was not restored. Repeat."},
		"the store cannot answer":     {refuse(http.StatusInternalServerError, opapi.CodeInternal, ""), opapi.CodeInternal},
		"never a member by then":      {refuse(http.StatusNotFound, opapi.CodeNotFound, "was never a member"), "was never a member"},
		"the answer is lost":          {func(http.ResponseWriter) { panic(http.ErrAbortHandler) }, "aicrewd could not be reached"},
	} {
		t.Run(name, func(t *testing.T) {
			posts, post := 0, c.post
			ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != opapi.MemberRestorePath {
					_ = json.NewEncoder(w).Encode(opapi.TeamState{TeamID: "team-1", TeamName: "crew", Removed: []opapi.RemovedMember{{AgentID: "id-1", Label: "w1"}}})
					return
				}
				posts++
				post(w)
			}))
			ts.StartTLS()
			defer ts.Close()
			sum := sha256.Sum256(ts.Certificate().RawSubjectPublicKeyInfo)
			t.Setenv("AICREW_URL", ts.URL)
			t.Setenv("AICREW_TLS_TRUST_VALUE", "sha256-"+base64.StdEncoding.EncodeToString(sum[:]))
			r := memberCLI(t, 1, "restore", "-team", "team-1", "-agent", "w1")
			if posts != 1 || r.stdout != "" || !strings.Contains(r.stderr, c.say) || strings.Contains(r.stderr, "is a member") {
				t.Fatalf("%d calls, stdout %q, stderr\n%s", posts, r.stdout, r.stderr)
			}
			post = func(w http.ResponseWriter) {
				_ = json.NewEncoder(w).Encode(opapi.MemberRestoration{TeamID: "team-1", AgentID: "id-1", Label: "w1", Role: "worker", AlreadyMember: true})
			}
			if r := memberCLI(t, 0, "restore", "-team", "team-1", "-agent", "w1"); !strings.Contains(r.stderr, "agent id-1 (w1) is a member already") {
				t.Fatalf("the rerun: %s", r.stderr)
			}
		})
	}
}
