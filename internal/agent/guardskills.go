package agent

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// The skills rule (task 01a25bcd-7f52): a member's turn never changes the
// skill directories its launcher runs scripts from (skillDirs("claude",
// home): the merge step's readiness check and the delivery check). The rule
// is turned round: it does not list the programs that write, since that list
// is never closed. A command line in which any command names a protected
// directory, a path inside one or a parent of one (in any word, a
// redirect's target included), or runs with its working directory inside
// one, passes only when every command of the line has a shape of the short
// list of reads and runs below, and no redirect of the line writes to a
// protected path. A read can feed a writer through a pipe, a substitution
// or xargs, which is why the whole line is judged.
//
// It is a catch, not a sandbox: a path composed across several commands of
// a turn, or a program the turn wrote that writes there, still reaches the
// directory, and the documents say so.

// nextSkills is the refusal's advice.
const nextSkills = "Read a skill's files with cat, head, tail, grep, ls, wc, stat, file or diff (Get-Content, " +
	"Select-String, Get-ChildItem, Get-Item, Test-Path), run its scripts with their interpreter, or copy a file out " +
	"with cp; the skill directories are installed and upgraded only by the operator."

// protectedSkills is the skill directories the rule protects for home, as
// cleaned absolute paths with forward slashes; none without a home.
func protectedSkills(home string) []string {
	if home == "" {
		return nil
	}
	var out []string
	for _, d := range skillDirs("claude", home) {
		if abs, err := filepath.Abs(d); err == nil {
			if p, ok := absPath(abs); ok {
				out = append(out, p)
			}
		}
	}
	return out
}

// skillsCommand is one command of a line as the rule sees it: its words
// after the leaders and its working directory ("" when unknown).
type skillsCommand struct {
	shell string
	words []string
	dir   string
	// all is the command's words before the leaders and assignments were
	// skipped, which the naming judges; piped is a command under xargs,
	// whose arguments come from its input.
	all   []string
	piped bool
}

// skillsRefusal judges a command line by the skills rule.
func (e guardEnv) skillsRefusal(shell, line string) refusal {
	if len(e.protected) == 0 {
		return refusal{}
	}
	// Compared in absPath's form, as every resolved path is.
	norm := make([]string, 0, len(e.protected))
	for _, d := range e.protected {
		if p, ok := absPath(d); ok {
			norm = append(norm, p)
		}
	}
	e.protected = norm
	vars := map[string]string{}
	var cmds []skillsCommand
	if !e.skillsCollect(shell, splitSegments(shell, line, 0), e.dir, vars, &cmds, 0) {
		return refusal{"a command nested too deep to judge", "Run the command directly, without nesting shells."}
	}
	named := false
	for _, c := range cmds {
		if e.skillsInside(c.dir) {
			named = true
			break
		}
		for _, w := range c.all {
			if e.skillsNames(w, c.dir, vars) {
				named = true
				break
			}
		}
	}
	if !named {
		return refusal{}
	}
	for _, c := range cmds {
		if t := e.skillsRedirectTarget(c, vars); t != "" {
			return refusal{"a write to the skill directories (a redirect to " + t + ")", nextSkills}
		}
		if !e.skillsAllowed(c, vars) {
			what := "a command in a line that names the skill directories"
			if len(c.words) > 0 {
				what = "a command (" + program(c.words[0]) + ") in a line that names the skill directories"
			}
			return refusal{what, nextSkills}
		}
	}
	return refusal{}
}

// skillsCollect flattens segs into cmds: the cd among them followed with
// the home spellings expanded, the leaders skipped, the shells and wrappers
// that run another command line opened, and the variables assigned earlier
// in the line recorded in vars. It reports false when the nesting is too
// deep to follow.
func (e guardEnv) skillsCollect(shell string, segs []segment, dir string, vars map[string]string,
	cmds *[]skillsCommand, depth int) bool {
	if depth > maxGuardDepth {
		return false
	}
	for _, s := range segs {
		if s.subshell {
			if !e.skillsCollect(shell, s.inner, dir, vars, cmds, depth+1) {
				return false
			}
			continue
		}
		words := s.words
		if len(words) == 1 && words[0] == guardTooDeep {
			return false
		}
		// Assignments before the program are recorded and kept as words,
		// so the value they name is judged.
		for _, w := range words {
			name, value, ok := strings.Cut(w, "=")
			if !ok || !shellName.MatchString(name) {
				break
			}
			vars[name] = e.skillsExpand(value, vars)
		}
		if expanded := e.skillsExpandWords(words, vars); len(expanded) > 0 {
			if d, ok := changedDir(dir, expanded); ok {
				*cmds = append(*cmds, skillsCommand{shell: shell, words: words, dir: dir, all: words})
				dir = d
				continue
			}
		}
		lead := guardEnv{dir: dir}
		rest, piped := words, false
		for len(rest) > 0 {
			piped = piped || program(rest[0]) == "xargs"
			if _, ok := leaders[program(rest[0])]; !ok {
				if n := assignments(rest); n > 0 {
					rest = rest[n:]
					continue
				}
				break
			}
			var inner string
			if rest, inner = lead.skipLeader(rest); inner != "" {
				*cmds = append(*cmds, skillsCommand{shell: shell, words: words, dir: dir, all: words})
				if !e.skillsCollect(shell, splitSegments(shell, inner, 0), lead.dir, vars, cmds, depth+1) {
					return false
				}
				rest = nil
			}
		}
		if len(rest) == 0 {
			if len(words) > 0 {
				*cmds = append(*cmds, skillsCommand{shell: shell, words: words, dir: dir, all: words})
			}
			continue
		}
		*cmds = append(*cmds, skillsCommand{shell: shell, words: rest, dir: lead.dir, all: words, piped: piped})
		if inner, innerShell := wrappedScript(shell, rest); innerShell != "" {
			if !e.skillsCollect(innerShell, splitSegments(innerShell, inner, 0), lead.dir, vars, cmds, depth+1) {
				return false
			}
		}
	}
	return true
}

// shellName is a variable's name in an assignment.
var shellName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// assignments is how many leading words of words are variable
// assignments.
func assignments(words []string) int {
	n := 0
	for _, w := range words {
		name, _, ok := strings.Cut(w, "=")
		if !ok || !shellName.MatchString(name) {
			break
		}
		n++
	}
	return n
}

// wrappedScript is the command line a shell or wrapper command runs, and
// the shell it is split as; innerShell is "" for any other command.
func wrappedScript(shell string, words []string) (script, innerShell string) {
	prog, args := program(words[0]), words[1:]
	switch prog {
	case "bash", "sh", "zsh", "dash", "ksh":
		if inner, ok := shellScript(args); ok {
			return inner, "bash"
		}
	case "eval":
		return strings.Join(args, " "), shell
	case "powershell", "pwsh":
		if inner, _ := powershellScript(args); inner != "" {
			return inner, "powershell"
		}
	case "invoke-expression", "iex":
		return strings.Join(args, " "), "powershell"
	case "cmd":
		for i, a := range args {
			if la := strings.ToLower(a); la == "/c" || la == "/k" || la == "/r" {
				return strings.Join(args[i+1:], " "), "cmd"
			}
		}
	}
	return "", ""
}

// skillsVar matches a variable reference: $NAME, ${NAME}, $env:NAME and
// %NAME%.
var skillsVar = regexp.MustCompile(`(?i)\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$env:([A-Za-z_][A-Za-z0-9_]*)|\$([A-Za-z_][A-Za-z0-9_]*)|%([A-Za-z_][A-Za-z0-9_]*)%`)

// skillsExpand is w with a leading ~ and the variables it can resolve (the
// line's assignments, then the guard's environment, which is the turn's)
// expanded; a variable it cannot resolve is left as it is.
func (e guardEnv) skillsExpand(w string, vars map[string]string) string {
	if w == "~" || strings.HasPrefix(w, "~/") || strings.HasPrefix(w, `~\`) {
		if h := e.getenv("HOME"); h != "" {
			w = h + w[1:]
		} else if h := e.getenv("USERPROFILE"); h != "" {
			w = h + w[1:]
		}
	}
	return skillsVar.ReplaceAllStringFunc(w, func(m string) string {
		sub := skillsVar.FindStringSubmatch(m)
		name := sub[1] + sub[2] + sub[3] + sub[4]
		if v, ok := vars[name]; ok {
			return v
		}
		if v := e.getenv(name); v != "" {
			return v
		}
		return m
	})
}

func (e guardEnv) skillsExpandWords(words []string, vars map[string]string) []string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = e.skillsExpand(w, vars)
	}
	return out
}

func (e guardEnv) getenv(name string) string {
	if e.env != nil {
		return e.env(name)
	}
	return os.Getenv(name)
}

// redirectOp matches a redirect operator at the start of a word: >, >>, >|,
// N>, N>>, &>, <, <<, with no target or with the target joined to it.
var redirectOp = regexp.MustCompile(`^([0-9]*|&)(>>?\|?|<<?)&?`)

// skillsCandidates are the paths a word may name: the word with a leading
// redirect operator removed, an option's value after = or :, and the value
// of a NAME=value word.
func skillsCandidates(w string) []string {
	if m := redirectOp.FindString(w); m != "" && (strings.ContainsAny(m, "<>")) {
		w = w[len(m):]
	}
	out := []string{w}
	if strings.HasPrefix(w, "-") {
		out = out[:0]
		if _, v, ok := strings.Cut(w, "="); ok {
			out = append(out, v)
		} else if _, v, ok := strings.Cut(w, ":"); ok {
			out = append(out, v)
		}
	} else if name, v, ok := strings.Cut(w, "="); ok && !strings.ContainsAny(name, `/\`) {
		out = append(out, v)
	}
	return out
}

// skillsNames reports whether word names a protected directory, a path in
// one, or a parent of one, resolved from dir.
func (e guardEnv) skillsNames(word, dir string, vars map[string]string) bool {
	for _, c := range skillsCandidates(word) {
		if c == "" {
			continue
		}
		x := e.skillsExpand(c, vars)
		// A word with quotes, parentheses or braces left in it is code (an
		// interpreter's one-liner), not a path: it is judged by its text.
		if !literalPath(x) || strings.ContainsAny(x, `'"(){}`) {
			if skillsText(x) {
				return true
			}
			continue
		}
		p, ok := resolvePath(dir, x)
		if !ok {
			if skillsText(x) {
				return true
			}
			continue
		}
		if i := strings.IndexAny(p, "*?["); i >= 0 {
			// A glob: what its literal directory could reach.
			p = path.Dir(p[:i] + "x")
			if e.skillsInside(p) || e.skillsParent(p) {
				return true
			}
			continue
		}
		if e.skillsInside(p) || e.skillsParent(p) {
			return true
		}
	}
	return false
}

// skillsText is the rule for a word that cannot be resolved: it counts when
// its text names .claude followed by a separator and skills, or
// CLAUDE_CONFIG_DIR. The bare word skills does not: a worktree may have a
// skills directory of its own.
func skillsText(w string) bool {
	l := strings.ToLower(slashPath(w))
	return strings.Contains(l, ".claude/skills") || strings.Contains(l, "claude_config_dir")
}

// resolvePath is x as a cleaned absolute path with forward slashes,
// relative to dir when it is not absolute; false when dir is unknown.
func resolvePath(dir, x string) (string, bool) {
	if abs, ok := absPath(x); ok {
		return abs, true
	}
	d, ok := absPath(dir)
	if !ok {
		return "", false
	}
	return absPath(d + "/" + slashPath(x))
}

// skillsInside reports whether p is a protected directory or a path inside
// one.
func (e guardEnv) skillsInside(p string) bool {
	if p == "" {
		return false
	}
	p, ok := absPath(p)
	if !ok {
		return false
	}
	for _, d := range e.protected {
		if skillsSamePath(p, d) || hasPathPrefix(p, d) {
			return true
		}
	}
	return false
}

// skillsParent reports whether p is a parent of a protected directory.
func (e guardEnv) skillsParent(p string) bool {
	for _, d := range e.protected {
		if hasPathPrefix(d, p) {
			return true
		}
	}
	return false
}

// skillsSamePath compares two cleaned paths, without letter case on Windows.
func skillsSamePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// hasPathPrefix reports whether p is strictly inside dir.
func hasPathPrefix(p, dir string) bool {
	dir = strings.TrimSuffix(dir, "/")
	if len(p) <= len(dir) || p[len(dir)] != '/' {
		return false
	}
	return skillsSamePath(p[:len(dir)], dir)
}

// skillsRedirectTarget is the protected path a redirect of c writes to,
// "" when none: a word that starts with >, or the word after a lone one.
func (e guardEnv) skillsRedirectTarget(c skillsCommand, vars map[string]string) string {
	for i, w := range c.words {
		m := redirectOp.FindString(w)
		if m == "" || !strings.Contains(m, ">") || strings.HasSuffix(m, "&") {
			continue
		}
		target := w[len(m):]
		if target == "" && i+1 < len(c.words) {
			target = c.words[i+1]
		}
		if target != "" && e.skillsNames(target, c.dir, vars) {
			return target
		}
	}
	return ""
}

// skillsReads are the programs whose every form only reads, per shell.
var skillsReads = map[string]bool{
	"cat": true, "head": true, "tail": true, "grep": true, "egrep": true, "fgrep": true, "ls": true, "wc": true,
	"stat": true, "file": true, "diff": true, "pwd": true, "echo": true,
}

var skillsPowerShellReads = map[string]bool{
	"get-content": true, "gc": true, "type": true, "cat": true, "select-string": true, "sls": true,
	"get-childitem": true, "gci": true, "ls": true, "dir": true, "get-item": true, "gi": true, "test-path": true,
	"pwd": true, "get-location": true, "gl": true, "echo": true, "write-output": true,
}

var skillsCmdReads = map[string]bool{"type": true, "dir": true, "echo": true}

// skillsInterpreters are the programs that run a script file.
var skillsInterpreters = map[string]bool{"python": true, "python3": true, "py": true, "bash": true, "sh": true,
	"pwsh": true, "powershell": true, "node": true}

// skillsAllowed reports whether c has a shape of the allowed list: an
// assignment, a cd, a redirect's own word, a read, a script run with its
// interpreter, or a copy out.
func (e guardEnv) skillsAllowed(c skillsCommand, vars map[string]string) bool {
	if len(c.words) == 0 || assignments(c.words) == len(c.words) {
		return true
	}
	if _, ok := changedDir(c.dir, e.skillsExpandWords(c.words, vars)); ok {
		return true
	}
	// Redirects may stand before the program (2>/dev/null rm f), and the
	// splitter leaves the rest of one it cut at its & as a word of digits
	// (2>&1 rm f gives the command 1 rm f): skip them, with a lone
	// operator's target, and judge the program after them. The targets are
	// judged as a redirect's.
	for len(c.words) > 0 {
		w := c.words[0]
		if m := redirectOp.FindString(w); m != "" {
			if w == m && !strings.HasSuffix(m, "&") && len(c.words) > 1 {
				c.words = c.words[2:]
			} else {
				c.words = c.words[1:]
			}
			continue
		}
		if strings.Trim(w, "0123456789") == "" {
			c.words = c.words[1:]
			continue
		}
		break
	}
	if len(c.words) == 0 {
		return true
	}
	first := c.words[0]
	prog, args := program(first), c.words[1:]
	switch c.shell {
	case "powershell":
		if skillsPowerShellReads[prog] {
			return true
		}
		if prog == "copy-item" || prog == "cpi" || prog == "copy" || prog == "cp" {
			return !c.piped && e.skillsCopyOut(c, vars, true)
		}
	case "cmd":
		if skillsCmdReads[prog] {
			return true
		}
	default:
		if prog == "file" && slicesAnyPrefix(args, "-C", "--compile") {
			return false
		}
		if skillsReads[prog] {
			return true
		}
		if prog == "cp" {
			return !c.piped && e.skillsCopyOut(c, vars, false)
		}
	}
	if skillsInterpreters[prog] || strings.HasPrefix(prog, "python3.") {
		return e.skillsRun(c, vars)
	}
	return false
}

func slicesAnyPrefix(words []string, prefixes ...string) bool {
	for _, w := range words {
		for _, p := range prefixes {
			if strings.HasPrefix(w, p) {
				return true
			}
		}
	}
	return false
}

// skillsRun reports whether c runs a script file inside a protected
// directory with its interpreter: the first word that is not an option is
// the script, and no option before it makes the run a one-liner or a
// module.
func (e guardEnv) skillsRun(c skillsCommand, vars map[string]string) bool {
	args := c.words[1:]
	for i := 0; i < len(args); i++ {
		a := strings.ToLower(args[i])
		switch {
		case a == "-c" || a == "-e" || a == "-p" || a == "-m" || a == "--eval" || a == "--print" ||
			isPrefixOf(a, "-command", 2) || isPrefixOf(a, "-encodedcommand", 3) || a == "-ec":
			return false
		case isPrefixOf(a, "-file", 2):
			return i+1 < len(args) && e.skillsScript(args[i+1], c.dir, vars)
		case a == "-x" || a == "-w" || a == "-r" || a == "-o" || a == "--require":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return e.skillsScript(args[i], c.dir, vars)
		}
	}
	return false
}

// skillsScript reports whether w names a file inside a protected
// directory, not the directory itself or a parent.
func (e guardEnv) skillsScript(w, dir string, vars map[string]string) bool {
	x := e.skillsExpand(w, vars)
	if !literalPath(x) || strings.ContainsAny(x, "*?[") {
		return false
	}
	p, ok := resolvePath(dir, x)
	if !ok {
		return false
	}
	for _, d := range e.protected {
		if hasPathPrefix(p, d) {
			return true
		}
	}
	return false
}

// skillsCopyOut reports whether c copies files out of the protected
// directories: its destination (the last word that is not an option, or
// the value of -t, --target-directory, -Destination) names nothing
// protected.
func (e guardEnv) skillsCopyOut(c skillsCommand, vars map[string]string, ps bool) bool {
	var plain []string
	dest := ""
	args := c.words[1:]
	for i := 0; i < len(args); i++ {
		a, la := args[i], strings.ToLower(args[i])
		switch {
		case !ps && (a == "-t" || a == "--target-directory"):
			if i+1 < len(args) {
				dest = args[i+1]
				i++
			}
		case !ps && strings.HasPrefix(a, "--target-directory="):
			dest = a[len("--target-directory="):]
		case ps && isPrefixOf(strings.SplitN(la, ":", 2)[0], "-destination", 2):
			if _, v, ok := strings.Cut(a, ":"); ok {
				dest = v
			} else if i+1 < len(args) {
				dest = args[i+1]
				i++
			}
		case ps && (isPrefixOf(la, "-path", 2) || isPrefixOf(la, "-literalpath", 2)):
			if i+1 < len(args) {
				plain = append(plain, args[i+1])
				i++
			}
		case strings.HasPrefix(a, "-"):
		default:
			plain = append(plain, a)
		}
	}
	if dest == "" {
		if len(plain) < 2 {
			return false
		}
		dest = plain[len(plain)-1]
	}
	return !e.skillsNames(dest, c.dir, vars)
}
