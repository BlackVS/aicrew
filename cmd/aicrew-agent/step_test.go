package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/agent"
)

func shortHome(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("", "ah")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	return home
}

func runStep(home string, stdin string, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	env := func(name string) string {
		if name == agent.HomeEnv {
			return home
		}
		return ""
	}
	code := step(context.Background(), args, strings.NewReader(stdin), &out, &errOut, env)
	return code, out.String(), errOut.String()
}

// The step command finds the launcher through AICREW_AGENT_HOME and maps
// the answer's status to its exit code; without a launcher it says so.
func TestStepCommand(t *testing.T) {
	home := shortHome(t)
	if code, _, stderr := runStep(home, "", "pending"); code != stepFailed || !strings.Contains(stderr, "no launcher serves") {
		t.Fatalf("no launcher: %d %q", code, stderr)
	}
	for _, args := range [][]string{{}, {"-home", home}, {"pending", "extra"}, {"claim", "-body", "{not json"}} {
		if code, _, _ := runStep(home, "", args...); code != exitUsage {
			t.Fatalf("%q: exit %d, want usage", args, code)
		}
	}
	if code, _, _ := runStep("", "", "pending"); code != exitUsage {
		t.Fatal("no home: not a usage error")
	}

	srv, err := agent.ServeSteps(home, &agent.Driver{Home: home}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	code, stdout, _ := runStep(home, "", "pending")
	var ans agent.StepAnswer
	if code != stepDone || json.Unmarshal([]byte(stdout), &ans) != nil || ans.Status != agent.StepDone {
		t.Fatalf("pending: %d %s", code, stdout)
	}
	// -home overrides the environment.
	if code, _, _ := runStep(shortHome(t), "", "pending", "-home", home); code != stepDone {
		t.Fatalf("-home: exit %d", code)
	}
	// A body on stdin; the channel refuses a claim that names no task.
	if code, stdout, _ := runStep(home, `{"task":{}}`, "claim", "-body", "-"); code != stepRefused ||
		!strings.Contains(stdout, "invalid_request") {
		t.Fatalf("claim without a task: %d %s", code, stdout)
	}
	if code, _, _ := runStep(home, "", "confirm-stop"); code != stepRefused {
		t.Fatalf("a local step without an attempt: exit %d", code)
	}
}

func TestStepExit(t *testing.T) {
	for status, code := range map[string]int{agent.StepDone: 0, agent.StepPending: 4, agent.StepRefused: 3,
		agent.StepFailed: 1, "": 1} {
		if got := stepExit(status); got != code {
			t.Fatalf("%q: exit %d, want %d", status, got, code)
		}
	}
}

// --repository resolves the base of an offer or a claim only, and names a
// host the home holds no credential for before any launcher is asked.
func TestStepRepository(t *testing.T) {
	home := shortHome(t)
	if code, _, stderr := runStep(home, "", "accept", "--repository", "https://github.com/team/app"); code != exitUsage ||
		!strings.Contains(stderr, "offer or a claim only") {
		t.Fatalf("accept with --repository: %d %q", code, stderr)
	}
	if code, _, stderr := runStep(home, "", "offer", "--repository", "https://github.com/team/app", "--body", "{}"); code != stepFailed ||
		!strings.Contains(stderr, "--cred github.com=FILE") {
		t.Fatalf("offer without a credential: %d %q", code, stderr)
	}
}

// --process fills an offer only. A failed pin read ends the step before
// any launcher is asked; a filled pin is reported and the step goes on to
// the launcher.
func TestStepProcess(t *testing.T) {
	home := shortHome(t)
	saved := readPin
	t.Cleanup(func() { readPin = saved })
	var fail error
	readPin = func(string) (func(context.Context, string) (agent.HubPin, error), error) {
		return func(_ context.Context, project string) (agent.HubPin, error) {
			return agent.HubPin{Project: project, Repository: "https://forge.example/team/process.git",
				Commit: strings.Repeat("ab", 20), Manifest: "process/manifest.json", InstructionDigest: "sha256:" + strings.Repeat("cd", 32)}, fail
		}, nil
	}
	if code, _, stderr := runStep(home, "", "claim", "--process"); code != exitUsage || !strings.Contains(stderr, "an offer's process pin only") {
		t.Fatalf("claim with --process: %d %q", code, stderr)
	}
	body := `{"task":{"hub_id":"hub-a","project_id":"pilot","task_id":"t-1"}}`
	fail = errors.New("aimem process pin failed: no process is selected for project pilot")
	if code, _, stderr := runStep(home, "", "offer", "--process", "--body", body); code != stepFailed ||
		!strings.Contains(stderr, "no process is selected for project pilot") || strings.Contains(stderr, "no launcher serves") {
		t.Fatalf("a failed read: %d %q", code, stderr)
	}
	fail = nil
	code, _, stderr := runStep(home, "", "offer", "--process", "--body", body)
	if code != stepFailed || !strings.Contains(stderr, "process https://forge.example/team/process.git@"+strings.Repeat("ab", 20)+
		" process/manifest.json, instruction_digest sha256:") || !strings.Contains(stderr, "no launcher serves") {
		t.Fatalf("a filled pin: %d %q", code, stderr)
	}
}

// step refuses the body of a reservation step that names a field twice or
// spells one in another way, with aicrewd's sentence in the usual answer,
// before the forge or the hub is asked and before a launcher is looked for,
// with --repository and --process as without them. A local step's body goes
// to the launcher as it is.
func TestStepRefusesAnOddBody(t *testing.T) {
	home := shortHome(t)
	savedPin, savedForge := readPin, newForge
	t.Cleanup(func() { readPin, newForge = savedPin, savedForge })
	readPin = func(string) (func(context.Context, string) (agent.HubPin, error), error) {
		t.Error("the hub was asked for a process pin")
		return nil, errors.New("asked")
	}
	newForge = func() agent.BaseAPI {
		t.Error("a forge client was made")
		return nil
	}
	odd := map[string]string{
		"twice":                `{"task":{"task_id":"t-1"},"task":{"task_id":"t-2"}}`,
		"twice, null last":     `{"task":{"task_id":"t-1"},"task":null}`,
		"the same value twice": `{"expected_revision":3,"expected_revision":3}`,
		"after a huge number":  `{"expected_revision":1e999,"expected_revision":3}`,
		"an escape":            `{"task":{},"t\u0061sk":{}}`,
		"another case":         `{"Task":{"task_id":"t-1"}}`,
		"in repository":        `{"repository":{"url":"https://git.example/a","url":"https://git.example/b"}}`,
		"in process":           `{"process":{"repo":"a","repo":"b"}}`,
	}
	repository := []string{"--repository", "https://github.com/team/app"}
	for _, args := range [][]string{{"offer"}, {"claim"}, {"accept"}, {"withdraw"}, {"work"}, {"release"}, {"finalize"},
		append([]string{"offer"}, repository...), append([]string{"claim"}, repository...), {"offer", "--process"},
		append([]string{"offer", "--process"}, repository...)} {
		for name, body := range odd {
			for _, stdin := range []bool{false, true} {
				given, in := append(args[:len(args):len(args)], "--body", body), ""
				if stdin {
					given[len(given)-1], in = "-", body
				}
				code, stdout, stderr := runStep(home, in, given...)
				var ans agent.StepAnswer
				if code != stepRefused || json.Unmarshal([]byte(stdout), &ans) != nil || ans.OK || ans.Status != agent.StepRefused ||
					ans.Error == nil || ans.Error.Code != "invalid_request" ||
					ans.Error.Message != "The body names a field twice, or spells one in another way." || stderr != "" {
					t.Errorf("%q, %s: exit %d, %s %s", args, name, code, stdout, stderr)
				}
			}
		}
	}
	for _, op := range []string{"answer", "review", "stop"} {
		if code, _, stderr := runStep(home, "", op, "--attempt", "a-1", "--body", `{"x":1,"x":2}`); code != stepFailed ||
			!strings.Contains(stderr, "no launcher serves") {
			t.Errorf("%s: exit %d %q, want the launcher asked", op, code, stderr)
		}
	}
	// A body past the bound is cut on stdin, so it is no JSON, repeated
	// field or not.
	long := `{"x":1,"x":"` + strings.Repeat("a", 256<<10) + `"}`
	if code, _, stderr := runStep(home, long, "offer", "--body", "-"); code != exitUsage || !strings.Contains(stderr, "not JSON") {
		t.Errorf("a body past the bound: exit %d %q", code, stderr)
	}
}
