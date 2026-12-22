package agent

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The delivery entries of a turns home, exactly as task R5's table c states
// them for a home whose aimem is /usr/local/bin/aimem.
func TestTurnsHomeCarriesTheDeliveryEntries(t *testing.T) {
	home := t.TempDir()
	writeAgentDoc(t, home, map[string]any{"aicrew": map[string]any{"aimem_command": "/usr/local/bin/aimem"},
		"wake": map[string]any{"mode": WakeTurns}})
	var doc struct {
		Hooks map[string]json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(claudeSettings(home)), &doc); err != nil {
		t.Fatal(err)
	}
	const entry = `[{"hooks":[{"command":"'/usr/local/bin/aimem' deliver || true","timeout":10,"type":"command"}]}]`
	for _, ev := range []string{"SessionStart", "UserPromptSubmit", "Stop", "SessionEnd"} {
		var v any
		if err := json.Unmarshal(doc.Hooks[ev], &v); err != nil {
			t.Fatalf("%s: %v", ev, err)
		}
		got, _ := json.Marshal(v)
		if string(got) != entry {
			t.Errorf("%s = %s", ev, got)
		}
	}
	if _, ok := doc.Hooks["PreToolUse"]; !ok {
		t.Error("the guard's entry is gone")
	}
	if len(doc.Hooks) != 5 {
		t.Errorf("hooks %v", doc.Hooks)
	}
}

// A run home keeps its wait-inbox Stop hook and has no delivery entry, and
// a home that records no aimem names the PATH's.
func TestDeliveryEntriesOnlyInTurnsMode(t *testing.T) {
	home := t.TempDir()
	writeAgentDoc(t, home, map[string]any{"aicrew": map[string]any{"aimem_command": "/usr/local/bin/aimem"}})
	s := claudeSettings(home)
	if strings.Contains(s, "deliver") || strings.Contains(s, "SessionStart") || !strings.Contains(s, "wait-inbox") {
		t.Fatalf("a run home's settings: %s", s)
	}
	bare := t.TempDir()
	writeAgentDoc(t, bare, map[string]any{"wake": map[string]any{"mode": WakeTurns}})
	if s := claudeSettings(bare); !strings.Contains(s, `"'aimem' deliver || true"`) {
		t.Fatalf("a home without aimem_command: %s", s)
	}
}

// The written command runs the aimem at the recorded path whatever the path
// holds: sh reads it as it is, and passes `deliver` and the hook's input.
func TestDeliveryCommandTakesThePathLiterally(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on the PATH: Claude Code's hooks need one, and this host has none")
	}
	for name, dirName := range map[string]string{
		"plain": "plain", "space": "a b", "dollar": "a$b", "dollar brace": "a${HOME}b", "command": "a$(exit 3)b", "backtick": "a`b`c",
		"double quote": `a"b`, "single quote": "a'b", "two single quotes": "'a'", "backslash": `a\b`, "trailing backslash": `ab\`,
		"glob and operators": "a*?;&|<>(b)#!~",
	} {
		t.Run(name, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.ContainsAny(dirName, `"\*?|<>`) {
				t.Skip("a Windows file name cannot hold this character")
			}
			dir := filepath.Join(t.TempDir(), dirName)
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			aimem := filepath.Join(dir, "aimem")
			if err := os.WriteFile(aimem, []byte("#!/bin/sh\nprintf 'ran %s: ' \"$*\"; cat\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			writeAgentDoc(t, home, map[string]any{"aicrew": map[string]any{"aimem_command": aimem},
				"wake": map[string]any{"mode": WakeTurns}})
			var doc struct {
				Hooks map[string][]struct {
					Hooks []struct {
						Command string `json:"command"`
					} `json:"hooks"`
				} `json:"hooks"`
			}
			if err := json.Unmarshal([]byte(claudeSettings(home)), &doc); err != nil {
				t.Fatal(err)
			}
			for _, ev := range deliverEvents {
				command := doc.Hooks[ev][0].Hooks[0].Command
				cmd := exec.Command(sh, "-c", command)
				cmd.Stdin = strings.NewReader("the input")
				if out, err := cmd.Output(); err != nil || string(out) != "ran deliver: the input" {
					t.Fatalf("%s: %s: %q, %v", ev, command, out, err)
				}
			}
		})
	}
}

// The entry's command never exits other than 0 under sh, whatever aimem
// does (table c's failure ways): an absent binary, an aimem before
// `deliver` (usage on stderr, exit 2), and a failing deliver (exit 1). What
// aimem prints on stdout reaches the client unchanged.
func TestDeliveryCommandFailsOpen(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on the PATH: Claude Code's hooks need one, and this host has none")
	}
	dir := t.TempDir()
	stub := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, tc := range []struct {
		name, aimem, stdout string
	}{
		{name: "absent", aimem: filepath.Join(dir, "no-such-aimem")},
		{name: "before deliver", aimem: stub("old", `echo "usage: aimem <command>" >&2; exit 2`)},
		{name: "deliver failed", aimem: stub("fail", `exit 1`)},
		{name: "a refusal of the stop", aimem: stub("ok", `echo '{"decision":"block","reason":"a reply is owed"}'`),
			stdout: `{"decision":"block","reason":"a reply is owed"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			writeAgentDoc(t, home, map[string]any{"aicrew": map[string]any{"aimem_command": tc.aimem},
				"wake": map[string]any{"mode": WakeTurns}})
			var doc struct {
				Hooks map[string][]struct {
					Hooks []struct {
						Command string `json:"command"`
					} `json:"hooks"`
				} `json:"hooks"`
			}
			if err := json.Unmarshal([]byte(claudeSettings(home)), &doc); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(sh, "-c", doc.Hooks["Stop"][0].Hooks[0].Command)
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("the entry exited: %v", err)
			}
			if strings.TrimSpace(string(out)) != tc.stdout {
				t.Fatalf("stdout %q", out)
			}
		})
	}
}
