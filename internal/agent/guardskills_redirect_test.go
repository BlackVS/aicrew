package agent

import (
	"fmt"
	"strings"
	"testing"
)

// The closed list of redirect spellings (task 01a25bcd-7f52, external
// return 1): with the copy-out gone, a redirect is the only way an allowed
// command writes, so every spelling of a redirect in bash, PowerShell and
// cmd is tried against every allowed shape of that shell. %s is the
// command of the shape, %t the target. The description of pull request
// 329 carries the same table.
func TestGuardSkillsRedirects(t *testing.T) {
	type row struct{ spelling, form string }
	shells := []struct {
		shell, target string
		shapes        []string
		rows          []row
	}{
		{"bash", ".claude/skills/x/f",
			[]string{"cat f", "head -n 1 f", "ls", "echo x", "pwd", "cd .", "X=1", "python .claude/skills/x/f.py"},
			[]row{
				{"a separate word", "%s > %t"},
				{"joined before its target", "%s >%t"},
				{"joined after a word", "%s>%t"},
				{"appending", "%s >> %t"},
				{"appending, joined after a word", "%s>>%t"},
				{"with a descriptor number", "%s 2> %t"},
				{"with a descriptor number, joined", "%s 1>>%t"},
				{"both streams", "%s &> %t"},
				{"both streams, appending, joined", "%s&>>%t"},
				{"clobbering", "%s >| %t"},
				{"a duplication to a file", "%s >&%t"},
				{"read and write", "%s <>%t"},
				{"before the program", ">%t %s"},
				{"after a descriptor duplication", "%s 2>&1 >%t"},
				{"a process substitution", "%s > >(tee %t)"},
				{"a process substitution as a word", "%s >(tee %t)"},
				{"in a subshell", "(%s) > %t"},
			}},
		{"powershell", `.claude\skills\x\f`,
			[]string{"Get-Content f", "Get-ChildItem", "echo x", "pwd", "$x = 1", `python .claude\skills\x\f.py`},
			[]row{
				{"a separate word", "%s > %t"},
				{"joined before its target", "%s >%t"},
				{"joined after a word", "%s>%t"},
				{"appending", "%s >> %t"},
				{"a numbered stream", "%s 2> %t"},
				{"a numbered stream, joined", "%s 3>%t"},
				{"every stream", "%s *> %t"},
				{"every stream, appending, joined", "%s *>>%t"},
				{"after a stream merge", "%s 2>&1 > %t"},
			}},
		{"cmd", `.claude\skills\x\f`,
			[]string{"type f", "dir", "echo x"},
			[]row{
				{"a separate word", "%s > %t"},
				{"joined after a word", "%s>%t"},
				{"appending", "%s >> %t"},
				{"with a descriptor number", "%s 2>%t"},
				{"after a stream merge", "%s 2>&1 >%t"},
				{"before the program", ">%t %s"},
			}},
	}
	e := skillsEnv(skillsVars)
	for _, sh := range shells {
		for _, r := range sh.rows {
			for _, shape := range sh.shapes {
				line := strings.ReplaceAll(strings.ReplaceAll(r.form, "%t", sh.target), "%s", shape)
				if got := e.skillsRefusal(sh.shell, line); got.what == "" {
					t.Errorf("%s, %s: %s passed", sh.shell, r.spelling, line)
				}
			}
		}
	}
	// The same spellings to a file outside stay allowed for a read.
	for _, line := range []string{"cat .claude/skills/x/f>out", "cat .claude/skills/x/f 2>&1 >out",
		"cat .claude/skills/x/f >&2", "cat .claude/skills/x/f &>out"} {
		if got := e.skillsRefusal("bash", line); got.what != "" {
			t.Errorf("%s refused: %s", line, got.what)
		}
	}
}

// redirectTails reads every operator of a word, and tells a descriptor's
// duplication from a file.
func TestRedirectTails(t *testing.T) {
	for _, c := range []struct {
		word string
		want []redirectTail
	}{
		{"f>x", []redirectTail{{target: "x"}}},
		{"2>>x", []redirectTail{{target: "x"}}},
		{"*>", []redirectTail{{target: ""}}},
		{">&2", []redirectTail{{target: "2", dup: true}}},
		{">&-", []redirectTail{{target: "-", dup: true}}},
		{">&f", []redirectTail{{target: "f"}}},
		{"a>b>|c", []redirectTail{{target: "b>|c"}, {target: "c"}}},
	} {
		if got := redirectTails(c.word, ">"); fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s: %v, want %v", c.word, got, c.want)
		}
	}
}

// External return 1, findings 3, 4 and 6: the variables in effect at each
// command, the brace limit, and the interpreters' options.
func TestGuardSkillsReturn1(t *testing.T) {
	e := skillsEnv(skillsVars)
	many := make([]string, maxBraceAlternatives+1)
	for i := range many {
		many[i] = fmt.Sprintf("a%d", i)
	}
	many[len(many)-1] = "skills"
	refused := []string{
		// Finding 3: a value assigned later does not hide an earlier write,
		// nor does one that does not outlive its command.
		"d=.claude/skills; echo x > $d/f; d=/tmp",
		"d=.claude/skills; (d=/tmp); echo x > $d/f",
		"d=.claude/skills; d=/tmp true; echo x > $d/f",
		"d=.claude/skills; d=/tmp | true; echo x > $d/f",
		"d=.claude/skills; (d=/tmp); cd $d; echo x > f",
		// Finding 4: a word past the brace limit counts as naming.
		"rm -r .claude/{" + strings.Join(many, ",") + "}",
		// Finding 6: options that run other code than the script.
		"node -r ./evil.js .claude/skills/x/f.js",
		"node --import ./evil.js .claude/skills/x/f.js",
		"bash -s .claude/skills/x/f.sh",
		"bash -ec 'rm -r .claude/skills' .claude/skills/x/f.sh",
		"bash --rcfile ./evil .claude/skills/x/f.sh",
		"python -Bc 'import os' .claude/skills/x/f.py",
		"python -m evil .claude/skills/x/f.py",
		"python -Z .claude/skills/x/f.py",
		"pwsh -wd /tmp -File .claude/skills/x/f.ps1",
		"pwsh -c x .claude/skills/x/f.ps1",
		"pwsh -SettingsFile ./evil.json -File .claude/skills/x/f.ps1",
		"node --inspect .claude/skills/x/f.js",
		"python --unknown .claude/skills/x/f.py",
		// The script is the only word of a run that may name a protected
		// path: a script may write to an argument.
		"python .claude/skills/x/f.py --out .claude/skills/forge-gates/scripts",
		"python .claude/skills/x/f.py --out=.claude/skills/y",
		"python .claude/skills/x/f.py -o.claude/skills/y",
		"python .claude/skills/x/f.py .claude/skills/y",
		"python -X utf8 .claude/skills/x/f.py ~/.claude",
		// A script outside on a line another command names.
		"cat .claude/skills/x/SKILL.md; python /tmp/evil.py",
		// Finding 7 (rejected as a blocker): the indirect read stays
		// refused, a stated false refusal.
	}
	for _, line := range refused {
		if got := e.skillsRefusal("bash", line); got.what == "" {
			t.Errorf("%s passed", line)
		}
	}
	if got := e.skillsRefusal("powershell", `$p = '.claude\skills\x\SKILL.md'; Get-Content $p`); got.what == "" {
		t.Error("the PowerShell variable read passed; the documents name it a false refusal")
	}
	passed := []string{
		// Finding 3: a value assigned after the write is not the write's.
		"d=/tmp; echo x > $d/f; d=.claude/skills",
		// Finding 6: plain flags and values before the script.
		"bash -e .claude/skills/x/f.sh",
		"bash -x .claude/skills/x/f.sh a b",
		"bash -ex .claude/skills/x/f.sh",
		"bash -o pipefail .claude/skills/x/f.sh",
		"sh +x .claude/skills/x/f.sh",
		"bash --noprofile -- .claude/skills/x/f.sh",
		"python -B -X utf8 .claude/skills/x/f.py -c x",
		"python -IuW ignore .claude/skills/x/f.py",
		"py -3 .claude/skills/x/f.py",
		"py -3.12-64 .claude/skills/x/f.py",
		"node --no-warnings .claude/skills/x/f.js",
		"pwsh -NoProfile -ExecutionPolicy Bypass -File .claude/skills/x/f.ps1",
	}
	for _, line := range passed {
		if got := e.skillsRefusal("bash", line); got.what != "" {
			t.Errorf("%s refused: %s", line, got.what)
		}
	}
}
