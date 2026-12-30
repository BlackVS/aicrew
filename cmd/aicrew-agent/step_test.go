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
	"github.com/BlackVS/aicrew/internal/forge"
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
}

// A body on stdin past the bound is refused, never cut: what stands behind
// the bound may be a second value, and what stands before it one whole
// value. Neither the forge nor the hub is asked, and no launcher is looked
// for. A body as an argument is not cut, so what follows its value is seen.
func TestStepCutsNoBody(t *testing.T) {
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
	const bound = 256 << 10
	const a = `{"task":{"project_id":"p","task_id":"A"}}`
	spaces := strings.Repeat(" ", bound)
	long := map[string]string{
		"a second object behind the bound": a + spaces + `{"task":{"project_id":"p","task_id":"B"}}`,
		"text behind the bound":            a + spaces + "and more",
		"spaces behind the bound":          a + spaces,
		"one byte past the bound":          a + spaces[len(a)-1:],
		"one value":                        `{"x":1,"x":"` + strings.Repeat("a", bound) + `"}`,
	}
	flags := [][]string{nil, {"--process"}, {"--repository", "https://github.com/team/app"},
		{"--process", "--repository", "https://github.com/team/app"}}
	for name, body := range long {
		for _, f := range flags {
			code, stdout, stderr := runStep(home, body, append([]string{"offer", "--body", "-"}, f...)...)
			if code != exitUsage || stdout != "" || strings.TrimSpace(stderr) != "the body is longer than 256 KiB" {
				t.Errorf("%s, %q: exit %d %s %.200s", name, f, code, stdout, stderr)
			}
			if name != "a second object behind the bound" && name != "text behind the bound" {
				continue
			}
			code, stdout, stderr = runStep(home, "", append([]string{"offer", "--body", body}, f...)...)
			if code != exitUsage || stdout != "" || strings.TrimSpace(stderr) != "the body is not JSON" {
				t.Errorf("%s, as an argument, %q: exit %d %s %.200s", name, f, code, stdout, stderr)
			}
		}
	}
	// At the bound the body goes on to the launcher.
	if code, _, stderr := runStep(home, a+spaces[len(a):], "offer", "--body", "-"); code != stepFailed ||
		!strings.Contains(stderr, "no launcher serves") {
		t.Errorf("a body at the bound: exit %d %.200s", code, stderr)
	}
}

// No body whose keys were not all read is filled by --repository or
// --process: neither the forge nor the hub is asked, and no launcher is
// looked for.
func TestStepFillsOnlyABodyItReadWhole(t *testing.T) {
	home := shortHome(t)
	savedPin, savedForge := readPin, newForge
	t.Cleanup(func() { readPin, newForge = savedPin, savedForge })
	readPin = func(string) (func(context.Context, string) (agent.HubPin, error), error) {
		return func(context.Context, string) (agent.HubPin, error) {
			t.Error("the hub was asked for a process pin")
			return agent.HubPin{}, errors.New("asked")
		}, nil
	}
	newForge = func() agent.BaseAPI { return askedForge{t} }
	const task = `"task":{"project_id":"p","task_id":"A"}`
	const twice = task + `,"task":{"project_id":"p","task_id":"B"}}`
	nested := func(n int) string { return `{"x":` + strings.Repeat("[", n) + strings.Repeat("]", n) + `,` }
	for name, c := range map[string]struct {
		body string
		code int
	}{
		"1 a second object":               {`{` + task + `} {` + task + `}`, exitUsage},
		"1 text after":                    {`{` + task + `} and more`, exitUsage},
		"2 nested past the bound, repeat": {nested(10001) + twice, exitUsage},
		"2 nested below it, repeat":       {nested(9000) + twice, stepRefused},
		"3 keys of two bad bytes":         {"{\"t\xffsk\":1,\"t\xfesk\":2," + task + "}", stepRefused},
		"3 a bad byte beside task":        {"{\"t\xffsk\":1," + task + "}", stepRefused},
		"4 a byte order mark":             {"\ufeff{" + task + "}", exitUsage},
		"4 a raw NUL in a key, repeat":    {"{\"x\x00\":1," + twice, exitUsage},
		"4 an escaped NUL in a key":       {`{"x\u0000":1,` + task + `}`, stepRefused},
		"5 a number of 400 digits":        {`{"x":` + strings.Repeat("9", 400) + `,` + twice, stepRefused},
		"5 minus zero":                    {`{"x":-0,` + twice, stepRefused},
		"6 a list with a repeat":          {`[{` + twice + `]`, stepRefused},
		"6 a list":                        {`[{` + task + `}]`, stepFailed},
		"6 a string":                      {`"task"`, stepFailed},
	} {
		for _, args := range [][]string{{"--repository", "https://github.com/team/app"}, {"--process"}} {
			code, stdout, stderr := runStep(home, c.body, append([]string{"offer", "--body", "-"}, args...)...)
			if code != c.code || strings.Contains(stderr, "no launcher serves") {
				t.Errorf("%s, %s: exit %d, want %d: %s %s", name, args[0], code, c.code, stdout, stderr)
			}
		}
	}
}

// askedForge fails the test when a repository is read.
type askedForge struct{ t *testing.T }

func (f askedForge) DefaultBranch(context.Context, string, forge.Kind, string, string) (string, error) {
	f.t.Error("the forge was asked for the default branch")
	return "", errors.New("asked")
}

func (f askedForge) BranchHead(context.Context, string, forge.Kind, string, string, string) (string, error) {
	f.t.Error("the forge was asked for the branch's head")
	return "", errors.New("asked")
}
