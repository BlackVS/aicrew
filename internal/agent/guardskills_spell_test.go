package agent

import "testing"

// The closed list of spellings (task 01a25bcd-7f52, comment 912): every
// mechanism of bash, PowerShell and cmd that changes a word between the
// command line and the program, by what the skills rule does with it. One
// row per mechanism; the description of pull request 329 carries the same
// table.
func TestGuardSkillsSpellings(t *testing.T) {
	type row struct{ mech, shell, cmd string }
	refused := []row{
		// Resolved.
		{"single quotes", "bash", "rm -r '.claude/skills'"},
		{"double quotes, joined", "bash", `rm -r ".cla""ude/skills"`},
		{"bash backslash before a special character", "bash", `rm -r .claude/skills/a\ b`},
		{"bash backslash before an ordinary character", "bash", `echo x > .claude/skil\ls/f`},
		{"PowerShell backquote", "powershell", "Remove-Item .claude\\sk`ills -Recurse"},
		{"PowerShell backquote in the first name", "powershell", "Remove-Item .cl`aude -Recurse"},
		{"cmd caret", "bash", `cmd /c "del .claude\sk^ills\f"`},
		{"a brace with a comma", "bash", "rm -r .claude/skill{s,}"},
		{"a brace with a comma, at the start", "bash", "rm -r {.claude,x}"},
		{"~", "bash", "rm -r ~/.claude/skills"},
		{"~+", "bash", "rm -r ~+/.claude"},
		{"~user, a home directly under the root", "bash", "rm -r ~us/.claude"},
		{"a leading double slash", "bash", "rm -r //hm/.claude"},
		{"a variable set on the line", "bash", "d=.claude; rm -r $d/skills"},
		{"a variable of the environment", "bash", "rm -r $HOME/.claude"},
		{"${NAME}", "bash", "rm -r ${HOME}/.claude"},
		{"$PWD", "bash", "rm -r $PWD/.claude"},
		{"$env:NAME", "powershell", `Remove-Item $env:USERPROFILE\.claude -Recurse`},
		{"${NAME:-word}, NAME unset", "bash", "rm -r ${UNSET:-.claude}"},
		{"${NAME=word}, NAME unset", "bash", "rm -r ${UNSET=.claude}"},
		{"${NAME:+word}, NAME set", "bash", "rm -r ${HOME:+.cla}ude"},
		{"${NAME:-word}, NAME set", "bash", "rm -r ${HOME:-x}/.claude"},
		{"a PowerShell variable set on the line", "powershell", `$d = '.cl'; Remove-Item ${d}aude -Recurse`},
		{"bash's $'...' giving the whole word", "bash", "rm -r $'.claude'"},
		{`bash's $"..." giving the whole word`, "bash", `rm -r $".claude"`},
		{"${env:NAME}", "powershell", `Remove-Item ${env:USERPROFILE}\.claude -Recurse`},
		{"%NAME%", "bash", `cmd /c "rd /s /q %USERPROFILE%\.claude"`},
		{"a short option's value joined: git archive -o", "bash", "git archive -o.claude/skills/x.zip HEAD"},
		{"a short option's value joined: git format-patch -o", "bash", "git format-patch -o.claude/skills/x HEAD~1"},
		{"a short option's value joined: cp -t", "bash", "cp -t.claude/skills/x evil.py"},
		{"a short option's value joined: tar -C. in the home", "bash", "tar xf a.tar -C."},
		{"an option cluster with a value, by text", "bash", "tar -xfo.claude/skills/x a.tar"},
		{"--option=value", "bash", "git --work-tree=.claude/skills checkout ."},
		{"-Option:value", "powershell", `Set-Content -Path:.claude\skills\f -Value x`},
		{"-Option:value naming a parent", "powershell", `Remove-Item -Path:.claude -Recurse`},
		{"NAME=value", "bash", "dd if=/tmp/e of=.claude/skills/f"},
		{"a redirect joined to its target", "bash", "echo x >.claude/skills/f"},
		{"PowerShell's provider path", "powershell", `Remove-Item FileSystem::.claude\skills -Recurse`},
		// By prefix.
		{"a glob", "bash", "rm -r .claude/sk*"},
		{"a glob over the call's directory", "bash", "rm -r *"},
		{"a brace without a comma (bash does not expand it)", "bash", "touch .claude/{skills}/x"},
		{"an unknown variable after a separator", "bash", "rm -r .claude/$UNSET"},
		{"a command substitution after a separator", "bash", "rm -r .claude/$(echo skills)"},
		// By text.
		{"an unknown variable before .claude/skills", "bash", "rm -r $UNSET/.claude/skills"},
		{"$CLAUDE_CONFIG_DIR unset", "bash", "rm -r $CLAUDE_CONFIG_DIR_X/x/.claude/skills"},
		{"bash's $'...' without escapes", "bash", "rm -r $'.claude/skills'"},
		{"an interpreter's code", "bash", `python -c "import shutil; shutil.rmtree('.claude/skills')"`},
	}
	// The named residue: the shell gives the whole path, and no part of the
	// word names the directories.
	residue := []row{
		{"a command substitution that gives the whole path", "bash", "rm -r $(cat list)"},
		{"an unknown variable that gives the whole path", "bash", "rm -r $UNSET"},
		{"bash's $'...' with escapes", "bash", `rm -r $'.claude/sk\x69lls'`},
	}
	passed := []row{
		{"a JSON body in the home", "bash", `echo '{"q":1,"r":"x"}' | aicrew-agent escalate --body -`},
		{"echo $(date) in the home", "bash", "echo $(date)"},
		{"an expansion to nothing in the home", "bash", "rm -r ${UNSET:+x} worktrees/x/build"},
		{"a short option in the home", "bash", "ls -la"},
		{"a brace in a worktree", "bash", "rm -r worktrees/x/{a,b}"},
		{"PowerShell's backquote elsewhere", "powershell", "Write-Output a`tb"},
	}
	env := map[string]string{"HOME": "/us", "USERPROFILE": "/us"}
	e := skillsEnv(env)
	for _, c := range refused {
		if r := e.skillsRefusal(c.shell, c.cmd); r.what == "" {
			t.Errorf("%s: %s passed", c.mech, c.cmd)
		}
	}
	for _, c := range append(residue, passed...) {
		if r := e.skillsRefusal(c.shell, c.cmd); r.what != "" {
			t.Errorf("%s: %s refused: %s", c.mech, c.cmd, r.what)
		}
	}
	// A cd the guard cannot follow: cd - is OLDPWD, a bare cd the home, and
	// any other leaves the directory before it.
	for _, c := range []struct {
		env map[string]string
		cmd string
	}{
		{map[string]string{"OLDPWD": "/hm"}, "cd /tmp && cd - && rm -r .claude"},
		{map[string]string{"HOME": "/hm"}, "cd /tmp && cd && rm -r .claude"},
		{nil, "cd $UNSET && rm -r .claude"},
		{nil, "env -C $UNSET rm -r .claude"},
		{nil, "sudo -D $UNSET rm -r .claude"},
	} {
		if r := skillsEnv(c.env).skillsRefusal("bash", c.cmd); r.what == "" {
			t.Errorf("%s passed", c.cmd)
		}
	}
	// ~user beside a home deeper than the root.
	deep := skillsEnv(map[string]string{"HOME": "/home/me"})
	deep.protected = []string{"/home/us/.claude/skills"}
	if r := deep.skillsRefusal("bash", "rm -r ~us/.claude"); r.what == "" {
		t.Error("~user beside /home/me passed")
	}
	// ~- is OLDPWD; PowerShell's $HOME is the profile directory where no
	// HOME is set.
	if r := skillsEnv(map[string]string{"OLDPWD": "/hm"}).skillsRefusal("bash", "rm -r ~-/.claude"); r.what == "" {
		t.Error("~- passed")
	}
	if r := skillsEnv(map[string]string{"USERPROFILE": "/us"}).skillsRefusal("powershell",
		`Remove-Item $HOME\.claude -Recurse`); r.what == "" {
		t.Error("PowerShell's $HOME passed")
	}
}
