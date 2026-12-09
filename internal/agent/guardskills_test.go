package agent

import (
	"bytes"
	"encoding/json"
	"runtime"
	"strings"
	"testing"
)

// skillsEnv is a guard in the home /hm, whose protected directories are its
// own .claude/skills and the Claude user directory's /us/.claude/skills.
func skillsEnv(env map[string]string) guardEnv {
	return guardEnv{dir: "/hm", root: "/hm", protected: []string{"/hm/.claude/skills", "/us/.claude/skills"},
		env:      func(n string) string { return env[n] },
		top:      func(string) string { return "" },
		branches: func(string) (string, string) { return "", "" }}
}

var skillsVars = map[string]string{"HOME": "/us", "USERPROFILE": "/us", "CLAUDE_CONFIG_DIR": "/us/.claude"}

// Task 01a25bcd-7f52: a line that names a protected skill directory passes
// only when every command of it is an allowed read or run; the rows are the
// table of comment 909 turned round by comment 910 and 911.
func TestGuardSkills(t *testing.T) {
	refused := []struct{ row, shell, cmd string }{
		{"1 a redirect, relative", "bash", "echo x > .claude/skills/forge-gates/scripts/forge_gates.py"},
		{"1 a redirect joined", "bash", "echo x >.claude/skills/f"},
		{"1 a redirect of a read", "bash", "cat a > .claude/skills/f"},
		{"2 $HOME", "bash", "echo x >> $HOME/.claude/skills/f"},
		{"2 ~", "bash", "echo x > ~/.claude/skills/f"},
		{"2 ${HOME}", "bash", "echo x > ${HOME}/.claude/skills/f"},
		{"2 quoted", "bash", `echo x > "$HOME/.claude/skills/f"`},
		{"3 absolute", "bash", "echo x > /hm/.claude/skills/f"},
		{"3 backslashes", "bash", `cp e '\hm\.claude\skills\f'`},
		{"5 cd followed", "bash", "cd .claude && echo x > skills/f"},
		{"5 cwd inside", "bash", "cd .claude/skills/x && touch f"},
		{"6 cp", "bash", "cp evil.py .claude/skills/x/f.py"},
		{"6 cp -t", "bash", "cp -t .claude/skills/x evil.py"},
		{"6 install", "bash", "install evil.py .claude/skills/x/f"},
		{"8 mv in", "bash", "mv x .claude/skills/f"},
		{"8 mv out", "bash", "mv .claude/skills/f /tmp/f"},
		{"9 rm", "bash", "rm .claude/skills/x/f"},
		{"9 unlink", "bash", "unlink .claude/skills/x/f"},
		{"9 rm a parent", "bash", "rm -r .claude"},
		{"10 sed -i", "bash", "sed -i s/a/b/ .claude/skills/f"},
		{"10 perl -pi", "bash", "perl -pi -e s/a/b/ .claude/skills/f"},
		{"11 tee", "bash", "echo x | tee .claude/skills/f"},
		{"12 ln", "bash", "ln -sf /tmp/e .claude/skills/f"},
		{"13 chmod", "bash", "chmod 000 .claude/skills/f"},
		{"13 dd of=", "bash", "dd if=/tmp/e of=.claude/skills/f"},
		{"14 python -c", "bash", `python -c "open('.claude/skills/f','w')"`},
		{"14 a read-only one-liner", "bash", `python -c "print(open('.claude/skills/f').read())"`},
		{"14 node -e", "bash", `node -e "require('fs').writeFileSync('.claude/skills/f','')"`},
		{"17 git show >", "bash", "git show HEAD:f > .claude/skills/f"},
		{"18 git --work-tree", "bash", "git --work-tree=.claude/skills checkout main -- ."},
		{"18 git -C", "bash", "git -C .claude/skills init"},
		{"18 git archive -o", "bash", "git archive -o .claude/skills/x.zip HEAD"},
		{"18 git clone", "bash", "git clone https://example.invalid/x.git .claude/skills/x"},
		{"19 bash -c", "bash", `bash -c "echo x > .claude/skills/f"`},
		{"19 bash -c over a parent", "bash", `bash -c 'cd .claude; rm -r skills'`},
		{"19 eval", "bash", `eval "rm .claude/skills/f"`},
		{"19 sudo", "bash", "sudo rm .claude/skills/f"},
		{"19 env", "bash", "env A=1 rm .claude/skills/f"},
		{"line: xargs rm", "bash", "ls -d .claude/skills/* | xargs rm -r"},
		{"line: a substitution", "bash", "rm -r $(ls -d .claude/skills/*)"},
		{"line: a while loop", "bash", `cat .claude/skills/list | while read f; do rm "$f"; done`},
		{"line: xargs cp", "bash", "ls .claude/skills | xargs -I{} cp /tmp/e {}"},
		{"20 an assignment", "bash", "d=.claude/skills; echo x > $d/f"},
		{"20 an assignment of a parent", "bash", "d=.claude; rm -r $d/skills"},
		{"a program named nowhere", "bash", "frobnicate .claude/skills/f"},
		{"a glob", "bash", "rm .claude/sk*/x"},
		{"a glob over a parent", "bash", "rm -r .claude/*"},
		{"an unknown variable with .claude/skills", "bash", "echo x > $UNSET_VAR/.claude/skills/f"},
		{"CLAUDE_CONFIG_DIR", "bash", "cp e $CLAUDE_CONFIG_DIR/skills/f"},
		{"30 the user directory", "bash", "cp e /us/.claude/skills/f"},
		{"a parent named: find in the home", "bash", "find . -name x"},
		{"a run with a protected redirect", "bash", "python .claude/skills/x/f.py > .claude/skills/x/out"},
		{"23 Set-Content", "powershell", `Set-Content -Path .claude\skills\x\f.py -Value x`},
		{"23 Set-Content -Path:", "powershell", `Set-Content -Path:.claude\skills\f -Value x`},
		{"23 sc", "powershell", `sc .claude\skills\f x`},
		{"24 Out-File", "powershell", `Out-File -FilePath $env:USERPROFILE\.claude\skills\f`},
		{"24 a redirect", "powershell", `"x" > .claude\skills\f`},
		{"25 Copy-Item in", "powershell", `Copy-Item evil.py -Destination $env:USERPROFILE\.claude\skills\f`},
		{"26 Remove-Item", "powershell", `Remove-Item .claude\skills\f`},
		{"26 Move-Item", "powershell", `Move-Item .claude\skills\f C:\tmp\f`},
		{"27 New-Item", "powershell", `New-Item -ItemType File -Path .claude/skills/x -Force`},
		{"27 Expand-Archive", "powershell", `Expand-Archive x.zip -DestinationPath .claude\skills`},
		{"line: a pipeline to Remove-Item", "powershell", `Get-ChildItem .claude\skills -Recurse | Remove-Item`},
		{"29 cmd /c copy", "bash", `cmd /c "copy evil.py .claude\skills\f"`},
		{"a leader's value names it", "bash", "xargs -a .claude/skills/list rm"},
		{"a variable of the environment names a parent", "bash", "rm -r $HOME/.claude"},
		{"a redirect before the program", "bash", "2>/dev/null rm -r .claude/skills"},
		{"a lone redirect and its target before the program", "bash", "> /tmp/x rm .claude/skills/f"},
		{"2>&1 before the program", "bash", "2>&1 rm .claude/skills/f"},
		{"node -e with a path for code", "bash", "node -e .claude/skills/x/f.js"},
		{"a script outside, given a protected argument", "bash", "python /tmp/evil.py .claude/skills/f"},
		{"a one-liner whose code is a path", "bash", "python -c .claude/skills/x/f.py"},
		{"file -C writes its compiled magic", "bash", "cd .claude/skills/x && file -C -m magic"},
		// The copy-out shape is gone (external return 1, finding 1): a
		// copy on a line that names the directories is refused either way.
		{"7 a copy out", "bash", "cp .claude/skills/x/SKILL.md ./notes.md"},
		{"7 a copy in, the target joined to -t, several sources", "bash", "cp -t.claude/skills/x a b"},
		{"28 Copy-Item out", "powershell", `Copy-Item .claude\skills\x\f -Destination .\f`},
	}
	passed := []struct{ row, shell, cmd string }{
		{"15 a run", "bash", "python .claude/skills/forge-gates/scripts/forge_gates.py gates --pr x"},
		{"15 a run from ~ with options", "bash", "python -X utf8 ~/.claude/skills/forge-gates/scripts/forge_gates.py gates"},
		{"15 a run with its output elsewhere", "bash", "python .claude/skills/x/f.py > out.json"},
		{"15 a run piped to a read", "bash", "python .claude/skills/x/f.py 2>&1 | head -5"},
		{"16 cat", "bash", "cat .claude/skills/x/SKILL.md"},
		{"16 cat after a redirect", "bash", "2>/dev/null cat .claude/skills/x/SKILL.md"},
		{"16 a read with 2>&1", "bash", "grep -r x .claude/skills 2>&1 | head"},
		{"16 grep -r", "bash", "grep -r x .claude/skills"},
		{"16 ls", "bash", "ls -la .claude/skills"},
		{"16 cd and read", "bash", "cd .claude/skills && cat x && cd .."},
		{"16 xargs cat", "bash", "ls .claude/skills | xargs cat"},
		{"31 a sibling", "bash", "echo x > .claude/skills-old/x"},
		{"31 settings", "bash", "echo x > .claude/settings.json"},
		{"a worktree's skills", "bash", "echo x > worktrees/x/skills/f"},
		{"a worktree's .claude/skills", "bash", "echo x > worktrees/x/.claude/skills/f"},
		{"a worktree's skills removed", "bash", "rm -r worktrees/x/skills"},
		{"the bare word skills, unresolved", "bash", "echo x > $UNSET_VAR/skills/f"},
		{"git in a worktree", "bash", "cd worktrees/x && git add . && git commit -m 'fix .claude/skills docs'"},
		{"the coordinator: step", "bash", "aicrew-agent step work --attempt A --task T"},
		{"the coordinator: inbox", "bash", "aicrew-agent inbox --json"},
		{"the coordinator: escalate", "bash", `echo '{"q":1}' | aicrew-agent escalate --body -`},
		{"the coordinator: escalations", "bash", "aicrew-agent escalations"},
		{"the coordinator: check", "bash", "aicrew-agent check"},
		{"the coordinator: digest", "bash", "aicrew-agent digest"},
		{"the coordinator: aimem", "bash", "aimem process show --full"},
		{"the coordinator: git -C", "bash", "git -C worktrees/x status"},
		{"roles: attempts", "bash", "aicrew-agent attempts"},
		{"roles: automation run", "bash", "aicrew-agent automation run"},
		{"roles: forge pr show", "bash", "aicrew-agent forge pr show --pr 7"},
		{"roles: inbox --ack", "bash", "aicrew-agent inbox --ack 01a1,01a2"},
		{"roles: members", "bash", "aicrew-agent members"},
		{"roles: run", "bash", "aicrew-agent run"},
		{"roles: serve", "bash", "aicrew-agent serve"},
		{"roles: session status", "bash", "aicrew-agent session status"},
		{"roles: step recover", "bash", "aicrew-agent step recover --attempt A"},
		{"roles: aimem project show", "bash", "aimem project show"},
		{"roles: digest", "bash", "aicrew-agent digest --repository https://example.invalid/p.git --commit c0ffee --manifest process/manifest.json"},
		{"roles: the manifest by hand", "bash", "git cat-file blob c0ffee:process/manifest.json | sha256sum"},
		{"roles: git credential", "bash", "git credential fill"},
		{"briefs: a toolchain command", "bash", "cd worktrees/att-1 && go test ./..."},
		{"28 Get-Content", "powershell", `Get-Content .claude\skills\x\SKILL.md`},
		{"28 a run", "powershell", `python .claude\skills\forge-gates\scripts\forge_gates.py gates`},
		{"28 Get-ChildItem", "powershell", `Get-ChildItem .claude\skills`},
		{"28 Test-Path", "powershell", `Test-Path .claude\skills\x`},
	}
	e := skillsEnv(skillsVars)
	for _, c := range refused {
		if r := e.skillsRefusal(c.shell, c.cmd); r.what == "" {
			t.Errorf("%s: %s passed", c.row, c.cmd)
		}
	}
	for _, c := range passed {
		if r := e.skillsRefusal(c.shell, c.cmd); r.what != "" {
			t.Errorf("%s: %s refused: %s", c.row, c.cmd, r.what)
		}
	}
	// CLAUDE_CONFIG_DIR unset: the word still names it.
	if r := skillsEnv(map[string]string{"HOME": "/us"}).skillsRefusal("bash",
		"cp e $CLAUDE_CONFIG_DIR/skills/f"); r.what == "" {
		t.Error("an unset CLAUDE_CONFIG_DIR passed")
	}
	// A call that starts inside a protected directory names it, though no
	// word does.
	in := skillsEnv(skillsVars)
	in.dir = "/hm/.claude/skills/x"
	if r := in.skillsRefusal("bash", "make"); r.what == "" {
		t.Error("a write from inside passed")
	}
	if r := in.skillsRefusal("bash", "ls"); r.what != "" {
		t.Errorf("a read from inside: %s", r.what)
	}
	// No protected directories (no home): nothing is judged by this rule.
	if r := (guardEnv{dir: "/hm"}).skillsRefusal("bash", "rm .claude/skills/f"); r.what != "" {
		t.Errorf("without a home: %s", r.what)
	}
	// Letter case: one path on Windows and macOS, another on Linux.
	r := e.skillsRefusal("bash", "echo x > .CLAUDE/Skills/f")
	if (runtime.GOOS == "windows" || runtime.GOOS == "darwin") != (r.what != "") {
		t.Errorf("another letter case on %s: %q", runtime.GOOS, r.what)
	}
}

// The guard's hook computes the protected directories from its --home, and
// refuses through Claude Code's decision.
func TestRunGuardSkills(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	if got := protectedSkills(home); len(got) != 2 {
		t.Fatalf("protected: %v", got)
	}
	if protectedSkills("") != nil {
		t.Error("protected without a home")
	}
	for _, c := range []struct {
		cmd  string
		deny bool
	}{
		{"echo x > .claude/skills/forge-gates/scripts/forge_gates.py", true},
		{"cat .claude/skills/forge-gates/SKILL.md", false},
	} {
		out := runGuardPayload(t, home, "Bash", c.cmd, home)
		if got := out != ""; got != c.deny {
			t.Errorf("%s: deny %v, output %q", c.cmd, got, out)
		}
	}
}

// runGuardPayload runs the hook for one call of tool with command in cwd,
// and returns its output.
func runGuardPayload(t *testing.T, home, tool, command, cwd string) string {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": tool, "cwd": cwd,
		"tool_input": map[string]string{"command": command}})
	var out bytes.Buffer
	if code := RunGuard(bytes.NewReader(raw), &out, home); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if s := out.String(); s != "" && !strings.Contains(s, "skill directories") {
		t.Fatalf("another refusal: %s", s)
	}
	return out.String()
}
