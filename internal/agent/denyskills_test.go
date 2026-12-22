package agent

import (
	"regexp"
	"strings"
	"testing"
)

// denyMatches reports which of the managed deny rules match a Bash or
// PowerShell command, reading a rule's pattern as Claude Code does: the
// whole command, with * matching any text. The lab smoke with the client
// itself is the real check (TestClaudeSettingsCarryTheDenyRules); this one
// keeps the patterns' intent.
func denyMatches(tool, command string) []string {
	var hit []string
	for _, r := range denyRules() {
		p, ok := strings.CutPrefix(r, tool+"(")
		if !ok {
			continue
		}
		p = strings.TrimSuffix(p, ")")
		parts := strings.Split(p, "*")
		for i := range parts {
			parts[i] = regexp.QuoteMeta(parts[i])
		}
		if regexp.MustCompile(`(?s)^` + strings.Join(parts, ".*") + `$`).MatchString(command) {
			hit = append(hit, r)
		}
	}
	return hit
}

// Each skills pattern catches its plain write (task 01a25bcd-7f52).
func TestDenySkillsPatternsCatchAPlainWrite(t *testing.T) {
	for _, c := range []struct{ rule, tool, command string }{
		{"Bash(*>*.claude/skills/*)", "Bash", "echo x > .claude/skills/x/scripts/report.py"},
		{`Bash(*>*.claude\skills\*)`, "Bash", `echo x >.claude\skills\x\scripts\report.py`},
		{"PowerShell(*>*.claude/skills/*)", "PowerShell", "'x' > .claude/skills/x/scripts/report.py"},
		{`PowerShell(*>*.claude\skills\*)`, "PowerShell", `'x' 2> .claude\skills\x\scripts\report.py`},
		{"PowerShell(*Set-Content*.claude*skills*)", "PowerShell", `Set-Content .claude\skills\x\scripts\report.py x`},
		{"PowerShell(*Out-File*.claude*skills*)", "PowerShell", `'x' | Out-File -FilePath C:\h\.claude\skills\x\f`},
		{"PowerShell(*Add-Content*.claude*skills*)", "PowerShell", "Add-Content ~/.claude/skills/x/f x"},
	} {
		if hit := denyMatches(c.tool, c.command); !strings.Contains(strings.Join(hit, "\n"), c.rule) {
			t.Errorf("%s: %q not caught (%q)", c.rule, c.command, hit)
		}
	}
}

// Reading a skill's file and running its scripts pass, from the home and
// from inside the skill's directory: no deny rule matches them, and the
// command guard passes them.
func TestSkillsReadAndRunPass(t *testing.T) {
	home, inside := "/hm", "/hm/.claude/skills/x/scripts"
	for _, c := range []struct{ tool, dir, command string }{
		{"Bash", home, "cat .claude/skills/x/SKILL.md"},
		{"Bash", home, "ls .claude/skills"},
		{"Bash", home, "python .claude/skills/x/scripts/report.py --pr o/r#1 2>/dev/null"},
		{"Bash", home, "python -X utf8 ~/.claude/skills/forge-gates/scripts/forge_gates.py gates --pr o/r#1 > /tmp/g.json"},
		{"Bash", inside, "cat ../SKILL.md"},
		{"Bash", inside, "python report.py"},
		{"Bash", inside, "python report.py 2>&1 | tail -1"},
		{"Bash", inside, "bash run.sh > /tmp/out"},
		{"PowerShell", home, `Get-Content .claude\skills\x\SKILL.md`},
		{"PowerShell", home, `python .claude\skills\x\scripts\report.py > $null`},
		{"PowerShell", inside, "python report.py"},
	} {
		if hit := denyMatches(c.tool, c.command); len(hit) > 0 {
			t.Errorf("%s from %s: %q denied by %q", c.tool, c.dir, c.command, hit)
		}
		g := testGuard("feature", nil)
		g.dir, g.root = c.dir, c.dir
		shell := map[string]string{"Bash": "bash", "PowerShell": "powershell"}[c.tool]
		if r := g.refusal(shell, c.command); r.what != "" {
			t.Errorf("%s from %s: %q refused by the guard: %s", c.tool, c.dir, c.command, r.what)
		}
	}
}

// The hub names' key files: a shell command whose text names the path is
// denied, as hub.json's is (task R5). The patterns read the text only: a
// command that does not spell the path passes, which is their named limit.
func TestDenyNameKeyPatternsCatchAShellRead(t *testing.T) {
	for _, c := range []struct{ rule, tool, command string }{
		{"Bash(*aimem/names/*)", "Bash", "git diff --no-index /dev/null aimem/names/aicrew/worker.crew.key"},
		{"Bash(*aimem/names/*)", "Bash", "cat ./aimem/names/aicrew/worker.crew.key"},
		{`Bash(*aimem\names\*)`, "Bash", `type C:\h\aimem\names\aicrew\worker.crew.key`},
		{"PowerShell(*aimem/names/*)", "PowerShell", "Get-Content aimem/names/aicrew/worker.crew.key"},
		{`PowerShell(*aimem\names\*)`, "PowerShell", `Get-Content .\aimem\names\aicrew\worker.crew.key`},
	} {
		if hit := denyMatches(c.tool, c.command); !strings.Contains(strings.Join(hit, "\n"), c.rule) {
			t.Errorf("%s: %q not caught (%q)", c.rule, c.command, hit)
		}
	}
	// The limit, held so that a change of it is seen: the path not spelled.
	if hit := denyMatches("Bash", "cd aimem && cat names/aicrew/worker.crew.key"); len(hit) != 0 {
		t.Errorf("the named limit changed: %q", hit)
	}
}
