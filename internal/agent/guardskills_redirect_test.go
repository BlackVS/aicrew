package agent

import (
	"fmt"
	"maps"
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
		// Order is not read (external return 2): a value assigned after
		// the write is among the possible ones too, the rule's stated cost.
		"d=/tmp; echo x > $d/f; d=.claude/skills",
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

// External return 2, finding 1: a variable has every value an assignment of
// the line gives it, in any scope, and its value in the environment; a word
// is judged in every combination. One row per scope.
func TestGuardSkillsVariableScopes(t *testing.T) {
	e := skillsEnv(skillsVars)
	refused := []struct{ scope, line string }{
		{"plain", "d=.claude/skills; echo x > $d/f"},
		{"plain, reassigned", "d=.claude/skills; d=/tmp; echo x > $d/f"},
		{"subshell", "d=.claude/skills; (d=/tmp); echo x > $d/f"},
		{"pipeline part", "d=.claude/skills; d=/tmp | true; echo x > $d/f"},
		{"prefix assignment", "d=.claude/skills; d=/tmp true; echo x > $d/f"},
		{"environment set, shadowed in a subshell", "(HOME=/tmp); echo x > $HOME/.claude/skills/f"},
		{"environment unset, assigned in a subshell", "(NEW=.claude); echo x > $NEW/skills/f"},
		{"two variables restored together", "a=.claude; b=skills; (a=x; b=y); echo x > $a/$b/f"},
		{"a value built from another", "a=.claude; b=$a/skills; (a=x); echo x > $b/f"},
		{"a value built from itself", "d=x; d=$d/x; d=$d/x; d=$d/x; d=$d/x; d=$d/x; echo x > $d/f"},
		{"a script word that differs", "s=.claude/skills/x/f.py; (s=/tmp/evil.py); python $s"},
		{"a cd that differs", "d=.claude/skills; (d=/tmp); cd $d; echo x > f"},
		// The environment's value (here none) is always possible, so a run
		// through a variable has no one script word: a stated false refusal.
		{"a run through a variable assigned once", "s=.claude/skills/x/f.py; python $s"},
		// The architect's read of e3fd936: a run after a leader whose
		// directory the rule cannot tell, a program named by digits, and a
		// run whose environment names a protected path.
		{"a run after a leader whose directory is unknown", "cat .claude/skills/x/SKILL.md; env -C $X python .claude/skills/x/f.py"},
		{"a program named by digits, not a remainder", "cat .claude/skills/x/f; 2 cat"},
		{"a run's own assignment names a protected path", "OUT=.claude/skills/forge-gates/scripts python .claude/skills/x/f.py"},
		{"a leader's NAME=value names a protected path", "env OUT=.claude/skills/y python .claude/skills/x/f.py"},
	}
	for _, c := range refused {
		if got := e.skillsRefusal("bash", c.line); got.what == "" {
			t.Errorf("%s: %s passed", c.scope, c.line)
		}
	}
	passed := []struct{ scope, line string }{
		{"a variable assigned twice on a line that names nothing", "F=a; echo x; F=b; go test > $F"},
		{"one value, a read", "d=.claude/skills; cat $d/x/SKILL.md"},
		{"a value built from itself, a read", "PATH=$PATH:/x; cat .claude/skills/x/SKILL.md"},
		{"one-letter variables, past the bound if a letter were a use",
			"c=1; l=2; a=3; u=4; d=5; e=6; s=7; cat .claude/skills/x/SKILL.md; echo $c$l"},
	}
	for _, c := range passed {
		if got := e.skillsRefusal("bash", c.line); got.what != "" {
			t.Errorf("%s: %s refused: %s", c.scope, c.line, got.what)
		}
	}
}

// External return 2, finding 2: a redirect is opened from the shell's
// directory, a leader moves only the program.
func TestGuardSkillsLeaderDirectory(t *testing.T) {
	in := skillsEnv(skillsVars)
	in.dir = "/hm/.claude/skills/x"
	if got := in.skillsRefusal("bash", "env -C /tmp cat f > out"); got.what == "" {
		t.Error("a redirect from inside, the program moved out: passed")
	}
	if got := skillsEnv(skillsVars).skillsRefusal("bash", "env -C .claude/skills/x cat f > out"); got.what != "" {
		t.Errorf("a read moved inside, its output in the home: %s", got.what)
	}
}

// External return 2, finding 3, and the closed list: every character the
// splitter cuts a line on, by the redirect operators of the three shells
// that contain it, and what the rule answers. T is a target named like an
// allowed read, so that a refusal can only come from the redirect.
func TestGuardSkillsCutOperators(t *testing.T) {
	const tgt = ".claude/skills/x/cat"
	e := skillsEnv(skillsVars)
	rows := []struct {
		char, op, shell, line string
		refused               bool
	}{
		{"|", ">|", "bash", "cat .claude/skills/x/f >| " + tgt, true},
		{"|", ">| joined", "bash", "cat .claude/skills/x/f >|" + tgt, true},
		{"|", "|&", "bash", "cat .claude/skills/x/f |& cat", false},
		{"&", ">& to a file", "bash", "cat .claude/skills/x/f >&" + tgt, true},
		{"&", ">& to a descriptor", "bash", "cat .claude/skills/x/f >&2", false},
		{"&", ">&- (a close)", "bash", "cat .claude/skills/x/f 2>&-", false},
		{"&", "N>&M", "bash", "cat .claude/skills/x/f 2>&1", false},
		{"&", "&> to the target", "bash", "cat f &>" + tgt, true},
		{"&", "&>> to the target", "bash", "cat f &>> " + tgt, true},
		{"&", "&> elsewhere", "bash", "cat .claude/skills/x/f &>out", false},
		{"&", "<& (an input duplication)", "bash", "cat .claude/skills/x/f <&0", false},
		{"&", "2>&1 merged", "powershell", `Get-Content .claude\skills\x\f 2>&1`, false},
		{"&", "*>&1 merged", "powershell", `Get-Content .claude\skills\x\f *>&1`, false},
		{"&", "3>&1 then a redirect", "powershell", `Get-Content f 3>&1 > ` + tgt, true},
		{"&", "2>&1 merged", "cmd", `type .claude\skills\x\f 2>&1`, false},
		{"&", "1>&2 merged", "cmd", `type .claude\skills\x\f 1>&2`, false},
		{"(", "a process substitution to the target", "bash", "cat f > >(cat > " + tgt + ")", true},
		{"(", "a process substitution read", "bash", "diff <(cat .claude/skills/x/f) b", false},
		{";", "(no redirect operator holds it)", "bash", "cat .claude/skills/x/f; echo x", false},
		{"newline", "(no redirect operator holds it)", "bash", "cat .claude/skills/x/f\necho x", false},
	}
	for _, r := range rows {
		got := e.skillsRefusal(r.shell, r.line)
		switch {
		case r.refused && !strings.Contains(got.what, "redirect"):
			t.Errorf("%s %s (%s): %q gave %q, not a redirect refusal", r.char, r.op, r.shell, r.line, got.what)
		case !r.refused && got.what != "":
			t.Errorf("%s %s (%s): %q refused: %s", r.char, r.op, r.shell, r.line, got.what)
		}
	}
}

// The architect's read of c029821: on a named line, what the rule cannot
// read is refused, not let through.
func TestGuardSkillsUnread(t *testing.T) {
	env := maps.Clone(skillsVars)
	env["TEMP"] = "/tmp"
	e := skillsEnv(env)
	in := skillsEnv(env)
	in.dir = "/hm/.claude/skills/x"
	refused := []struct {
		e    guardEnv
		line string
	}{
		// >| before a file named like a descriptor.
		{in, "cat f >| 2"},
		{in, "cat f >|2"},
		{in, "cat f >| -"},
		{e, "cd .claude/skills/x; cat f >| 2"},
		// A redirect target left unexpanded.
		{e, "d=.claude/skills; p=d; echo x > ${!p}/f"},
		{e, "a=.claude/skills; echo x > ${a[0]}/f"},
		{e, "d=.claude/skills; echo x > ${d/x/y}/f"},
		{e, "d=.claude/skills; echo x > ${d#x}/f"},
		{e, "cat .claude/skills/x/f > $UNSET/out"},
		{e, "cat .claude/skills/x/f > $(mktemp)"},
		{e, "cat .claude/skills/x/f > ~1/f"},
		// A cd the rule cannot follow.
		{e, "d=.claude/skills; p=d; cd ${!p}; echo x > f"},
		{e, "cd $(pwd)/.claude/skills; echo x > f"},
		{e, "cd $(git rev-parse --show-toplevel); cat .claude/skills/x/SKILL.md"},
	}
	for _, c := range refused {
		if got := c.e.skillsRefusal("bash", c.line); got.what == "" {
			t.Errorf("%s (from %s) passed", c.line, c.e.dir)
		}
	}
	passed := []struct {
		e           guardEnv
		shell, line string
	}{
		{in, "bash", "cat f 2>&1"},
		{in, "bash", "cat f >&2"},
		{in, "bash", "cat f 2>&-"},
		{e, "bash", "cat .claude/skills/x/f > /dev/null"},
		{e, "bash", "cat .claude/skills/x/f 2>/dev/null"},
		{e, "bash", "cat .claude/skills/x/f > out.txt"},
		{e, "bash", "cat .claude/skills/x/f > $TEMP/out"},
		{e, "powershell", `Get-Content .claude\skills\x\f > $null`},
	}
	for _, c := range passed {
		if got := c.e.skillsRefusal(c.shell, c.line); got.what != "" {
			t.Errorf("%s (from %s) refused: %s", c.line, c.e.dir, got.what)
		}
	}
}
