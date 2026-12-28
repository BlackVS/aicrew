package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/store"
)

// The toolchain lines of check on a worker's home (task 01a1f86e-70b9): a
// project with a repository and no toolchain warns, a selected toolchain
// whose tool is missing blocks, both in place is ready; another role's
// home, a project without a repository and a record without a role have no
// line.
func TestCheckToolchains(t *testing.T) {
	e := setupCheck(t, readyTools, "aimem", "claude")
	e.installSkills(t, "1.26.1", "oh-code-review")
	if rep := e.check(t, "claude"); rep.Status != JoinRestartRequired {
		t.Fatalf("first check %+v", rep)
	}
	found, saved := true, lookTool
	t.Cleanup(func() { lookTool = saved })
	lookTool = func(name string) (string, error) {
		if name != "go" {
			t.Errorf("looked up %q", name)
		}
		if found {
			return "/usr/bin/go", nil
		}
		return "", errors.New("not found")
	}
	team := func(role, toolchain string, repo bool) {
		t.Helper()
		p := map[string]any{"hub_id": "hub-1", "project_id": "aicrew", "toolchain": toolchain, "repository": nil}
		if repo {
			p["repository"] = map[string]string{"kind": "github", "url": "https://github.com/o/aicrew", "access": "write"}
		}
		raw, _ := json.Marshal(map[string]any{"version": 1, "team_id": "team-7", "role": role, "projects": []any{p}})
		var rec TeamRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatal(err)
		}
		if err := SaveTeam(e.home, rec); err != nil {
			t.Fatal(err)
		}
	}

	team("worker", "", true)
	rep := e.check(t)
	if rep.Status != JoinNotInSession || len(rep.Warnings) != 1 || len(rep.Instructions) != 0 {
		t.Fatalf("no toolchain: %+v", rep)
	}
	for _, want := range []string{"project aicrew has no toolchain selected",
		"`aicrew team toolchain --team team-7 --project aicrew --toolchain dev-go`",
		// A stop-hook home's member starts again through its client.
		"stop the member's client and start it again: `aicrew-agent run --client claude --home " + ShellArg(e.home) + "`"} {
		if !strings.Contains(rep.Warnings[0], want) {
			t.Errorf("the warning lacks %q: %s", want, rep.Warnings[0])
		}
	}

	team("worker", "dev-go", true)
	found = false
	rep = e.check(t)
	if rep.Status != JoinBlocked || rep.Reason != ReasonToolchainToolMissing || len(rep.Warnings) != 0 ||
		len(rep.Instructions) != 1 || !strings.Contains(rep.Instructions[0], "install `go` on this host") ||
		!strings.Contains(rep.Instructions[0], "if join ended blocked, rerun it, `aicrew-agent join --home "+ShellArg(e.home)+"`") ||
		!strings.Contains(rep.Instructions[0], "aicrew-agent run --client claude --home "+ShellArg(e.home)) {
		t.Fatalf("tool missing: %+v", rep)
	}

	found = true
	if rep = e.check(t); rep.Status != JoinNotInSession || len(rep.Warnings) != 0 || len(rep.Instructions) != 0 {
		t.Fatalf("both in place: %+v", rep)
	}

	for _, c := range []struct {
		name, role string
		repo       bool
	}{{"a coordinator's home", "coordinator", true}, {"a project without a repository", "worker", false},
		{"a record without a role", "", true}} {
		team(c.role, "", c.repo)
		found = false
		if rep = e.check(t); rep.Status != JoinNotInSession || len(rep.Warnings) != 0 {
			t.Errorf("%s: %+v", c.name, rep)
		}
	}
}

// The two toolchain lines beside a refused entry, in check and in join's
// rerun: the warning keeps its fact and the operator's step and names no
// start of the member; a missing tool blocks, and blocked comes first.
func TestToolchainLinesOfARefusedMember(t *testing.T) {
	saved := lookTool
	t.Cleanup(func() { lookTool = saved })
	lookTool = func(string) (string, error) { return "", errors.New("not found") }
	refused := &Refusal{Status: 403, Code: "role_forbidden"}
	for toolchain, status := range map[string]string{"": JoinEntryRefused, "dev-go": JoinBlocked} {
		team := func(t *testing.T, home string) {
			t.Helper()
			var rec TeamRecord
			if err := json.Unmarshal([]byte(`{"version":1,"team_id":"team-7","role":"worker","projects":[{"hub_id":"h","project_id":"aicrew","toolchain":"`+
				toolchain+`","repository":{"kind":"github","url":"https://github.com/o/aicrew","access":"write"}}]}`), &rec); err != nil {
				t.Fatal(err)
			}
			if err := SaveTeam(home, rec); err != nil {
				t.Fatal(err)
			}
		}
		says := func(t *testing.T, rep CheckReport) {
			t.Helper()
			if rep.Status != status {
				t.Fatalf("status %s, want %s", rep.Status, status)
			}
			if status == JoinBlocked {
				if len(rep.Warnings) != 0 || len(rep.Instructions) != 1 {
					t.Fatalf("a missing tool: %q %q", rep.Warnings, rep.Instructions)
				}
				return
			}
			if len(rep.Warnings) != 1 || len(rep.Instructions) != 0 || strings.Contains(rep.Warnings[0], "aicrew-agent") ||
				!strings.HasPrefix(rep.Warnings[0], "project aicrew has no toolchain selected: ") ||
				!strings.HasSuffix(rep.Warnings[0], "--project aicrew --toolchain dev-go` (docs/BRING-UP.md)") {
				t.Fatalf("no toolchain: %q %q", rep.Warnings, rep.Instructions)
			}
		}
		t.Run("check, "+status, func(t *testing.T) {
			e := setupCheck(t, readyTools, "aimem", "claude")
			e.installSkills(t, "1.26.1", "oh-code-review")
			e.check(t, "claude") // the wiring
			team(t, e.home)
			if err := saveContact(e.home, "", time.Time{}, time.Now, Contact{At: time.Now(), Outcome: contactRefused, Request: askEntry, Code: refused.Code}); err != nil {
				t.Fatal(err)
			}
			says(t, e.check(t, "claude"))
		})
		t.Run("join, "+status, func(t *testing.T) {
			setupCheck(t, readyTools, "aimem", "claude").installSkills(t, "1.26.1", "oh-code-review")
			e := setupJoin(t)
			reads := 0
			deps := e.deps(&recCrew{}, activeAimem(), &reads, e.invite(t, "inv-refused", store.RoleWorker))
			deps.check, deps.skills = runCheck, (&skillsRun{supports: true, openErr: refused}).deps()
			if _, err := Join(context.Background(), e.opts(), deps); err != nil {
				t.Fatal(err)
			}
			team(t, e.opts().Home)
			rep, err := Join(context.Background(), JoinOptions{Home: e.opts().Home}, deps)
			if err != nil || rep.Status != status || rep.Check == nil {
				t.Fatalf("the rerun: %v %+v", err, rep)
			}
			says(t, *rep.Check)
		})
	}
}

// The restart a toolchain line names fits the home: a turns home's
// service, a stop-hook home's client, each with the home quoted for the
// shell, so a path with a space pastes as one argument.
func TestCheckToolchainsRestart(t *testing.T) {
	home := filepath.Join(t.TempDir(), "worker one")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	for mode, want := range map[string]string{
		WakeTurns:    "restart the worker's service: `aicrew-agent service restart --home " + ShellArg(home) + "`",
		WakeStopHook: "stop the member's client and start it again: `aicrew-agent run --client claude --home " + ShellArg(home) + "`",
	} {
		writeAgentDoc(t, home, map[string]any{"clients": []string{"claude"}, "wake": map[string]any{"mode": mode}})
		doc, ok, err := readAgentDoc(home)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		c := &checker{o: CheckOptions{Home: home}, doc: &doc}
		if got := c.restartMember(); got != want {
			t.Errorf("%s: %s", mode, got)
		}
	}
	if q := ShellArg(home); q == home {
		t.Fatalf("a home with a space is not quoted: %s", q)
	}
}
