package agent

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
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
	"Select-String, Get-ChildItem, Get-Item, Test-Path), or run its scripts with their interpreter; " +
	"the skill directories are installed and upgraded only by the operator."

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
	// skipped, which the naming judges.
	all []string
	// binds are the variables' values the command is judged with, each
	// a whole set (skillsLineVars.bindings).
	binds []map[string]string
	// unsure is a cd whose directory depends on which value of a
	// variable is in effect.
	unsure bool
}

// skillsLineVars are the variables a line assigns, as the collection reaches
// each command: the last value of each, and every value it had.
type skillsLineVars struct {
	last map[string]string
	hist map[string][]string
}

func (v *skillsLineVars) set(name, value string) {
	v.last[name] = value
	v.hist[name] = append(v.hist[name], value)
}

// bindings are the value sets a command is judged with, as the line stands
// before it: the last values, and for each variable assigned more than
// once, each earlier value in its place. A value assigned in a subshell, a
// pipeline's part or before a program does not outlive its command in the
// shell, so an earlier value may still be the one in effect.
func (v *skillsLineVars) bindings() []map[string]string {
	out := []map[string]string{maps.Clone(v.last)}
	for name, values := range v.hist {
		for _, old := range values[:len(values)-1] {
			b := maps.Clone(v.last)
			b[name] = old
			out = append(out, b)
		}
	}
	return out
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
			norm = append(norm, systemPath(p))
		}
	}
	e.protected = norm
	vars := &skillsLineVars{last: map[string]string{}, hist: map[string][]string{}}
	var cmds []skillsCommand
	if !e.skillsCollect(shell, splitSegments(shell, line, 0), e.dir, vars, &cmds, 0) {
		return refusal{"a command nested too deep to judge", "Run the command directly, without nesting shells."}
	}
	named := false
	for _, c := range cmds {
		if e.skillsInside(c.dir) {
			named = true
		}
		for _, w := range c.all {
			for _, b := range c.binds {
				named = named || e.skillsNames(w, c.dir, b)
			}
		}
	}
	if !named {
		return refusal{}
	}
	for _, c := range cmds {
		if c.unsure {
			return refusal{"a cd whose directory depends on a variable the line assigns twice", nextSkills}
		}
		for _, b := range c.binds {
			if t := e.skillsRedirectTarget(c, b); t != "" {
				return refusal{"a write to the skill directories (a redirect to " + t + ")", nextSkills}
			}
		}
		allowed := true
		for _, b := range c.binds {
			allowed = allowed && e.skillsAllowed(c, b)
		}
		if !allowed {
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
func (e guardEnv) skillsCollect(shell string, segs []segment, dir string, vars *skillsLineVars,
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
			vars.set(name, e.skillsExpand(value, vars.last))
		}
		// PowerShell's $name = value. The command still runs as judged (a
		// value may be a command, $x = Remove-Item …); only the value is
		// recorded for the words after it.
		if shell == "powershell" && len(words) == 3 && words[1] == "=" && strings.HasPrefix(words[0], "$") &&
			shellName.MatchString(words[0][1:]) {
			vars.set(words[0][1:], e.skillsExpand(words[2], vars.last))
		}
		if expanded := e.skillsExpandWords(words, vars.last); len(expanded) > 0 {
			if d, ok := changedDir(dir, expanded); ok {
				binds := vars.bindings()
				// A cd whose directory depends on which value of a
				// variable is in effect cannot be followed.
				unsure := false
				for _, b := range binds[1:] {
					if other, _ := changedDir(dir, e.skillsExpandWords(words, b)); other != d {
						unsure = true
					}
				}
				*cmds = append(*cmds, skillsCommand{shell: shell, words: words, dir: dir, all: words, binds: binds,
					unsure: unsure})
				if d == "" {
					d = e.skillsCdTarget(expanded, dir)
				}
				if d != "" {
					// A cd it cannot follow leaves the words after it judged
					// from the directory before it.
					dir = d
				}
				continue
			}
		}
		lead := guardEnv{dir: dir}
		rest := words
		for len(rest) > 0 {
			if _, ok := leaders[program(rest[0])]; !ok {
				if n := assignments(rest); n > 0 {
					rest = rest[n:]
					continue
				}
				break
			}
			var inner string
			rest, inner = lead.skipLeader(rest)
			if lead.dir == "" {
				// A directory the leader names that cannot be told (env -C
				// $X), kept as for a cd it cannot follow.
				lead.dir = dir
			}
			if inner != "" {
				*cmds = append(*cmds, skillsCommand{shell: shell, words: words, dir: dir, all: words, binds: vars.bindings()})
				if !e.skillsCollect(shell, splitSegments(shell, inner, 0), lead.dir, vars, cmds, depth+1) {
					return false
				}
				rest = nil
			}
		}
		if len(rest) == 0 {
			if len(words) > 0 {
				*cmds = append(*cmds, skillsCommand{shell: shell, words: words, dir: dir, all: words, binds: vars.bindings()})
			}
			continue
		}
		*cmds = append(*cmds, skillsCommand{shell: shell, words: rest, dir: lead.dir, all: words, binds: vars.bindings()})
		if inner, innerShell := wrappedScript(shell, rest); innerShell != "" {
			if !e.skillsCollect(innerShell, splitSegments(innerShell, inner, 0), lead.dir, vars, cmds, depth+1) {
				return false
			}
		}
	}
	return true
}

// skillsCdTarget is the directory of a cd that changedDir cannot tell:
// `cd -` is OLDPWD and a bare `cd` the home, resolved from dir; "" for any
// other.
func (e guardEnv) skillsCdTarget(words []string, dir string) string {
	target := ""
	switch {
	case len(words) == 1 && program(words[0]) == "cd":
		target = e.home()
	case len(words) == 2 && words[1] == "-":
		target = e.getenv("OLDPWD")
	}
	if target == "" {
		return ""
	}
	p, _ := resolvePath(dir, target)
	return p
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

// skillsDefault matches bash's parameter expansion with a default:
// ${NAME:-word} and its kin, the word without a brace.
var skillsDefault = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:?)([-=+?])([^{}]*)\}`)

// skillsVar matches a variable reference: $NAME, ${NAME}, $env:NAME,
// ${env:NAME} and %NAME%.
var skillsVar = regexp.MustCompile(`(?i)\$\{env:([A-Za-z_][A-Za-z0-9_]*)\}|\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$env:([A-Za-z_][A-Za-z0-9_]*)|\$([A-Za-z_][A-Za-z0-9_]*)|%([A-Za-z_][A-Za-z0-9_]*)%`)

// skillsExpand is w with a leading ~ and the variables it can resolve (the
// line's assignments, then the guard's environment, which is the turn's)
// expanded; a variable it cannot resolve is left as it is.
func (e guardEnv) skillsExpand(w string, vars map[string]string) string {
	if strings.HasPrefix(w, "~") {
		name, rest := w[1:], ""
		if i := strings.IndexAny(name, `/\`); i >= 0 {
			name, rest = name[:i], name[i:]
		}
		switch {
		case name == "":
			if h := e.home(); h != "" {
				w = h + rest
			}
		case name == "+":
			// bash's $PWD: the current directory, followed through cd.
			w = "." + rest
		case name == "-":
			if v := e.getenv("OLDPWD"); v != "" {
				w = v + rest
			}
		case shellName.MatchString(name):
			// ~user: another account's home, beside this one's.
			if h := e.home(); h != "" {
				w = path.Join(path.Dir(slashPath(h)), name) + rest
			}
		}
	}
	// bash's ${NAME:-word}, ${NAME-word}, ${NAME:=word}, ${NAME:+word} and
	// their kin: the value, or the word, as bash chooses; a NAME the line
	// and the environment do not set is unset.
	w = skillsDefault.ReplaceAllStringFunc(w, func(m string) string {
		sub := skillsDefault.FindStringSubmatch(m)
		v, set := vars[sub[1]]
		if !set {
			v = e.getenv(sub[1])
			set = v != ""
		}
		if sub[2] == ":" && v == "" {
			set = false
		}
		switch sub[3] {
		case "+":
			if set {
				return sub[4]
			}
			return ""
		case "?":
			return v
		}
		if set {
			return v
		}
		return sub[4]
	})
	return skillsVar.ReplaceAllStringFunc(w, func(m string) string {
		sub := skillsVar.FindStringSubmatch(m)
		name := sub[1] + sub[2] + sub[3] + sub[4] + sub[5]
		if v, ok := vars[name]; ok {
			return v
		}
		switch strings.ToUpper(name) {
		case "PWD":
			// The current directory, followed through cd.
			return "."
		case "HOME":
			// PowerShell's $HOME is the profile directory where no HOME is set.
			if h := e.home(); h != "" {
				return h
			}
		}
		if v := e.getenv(name); v != "" {
			return v
		}
		return m
	})
}

// home is the turn's home directory: HOME, else USERPROFILE.
func (e guardEnv) home() string {
	if h := e.getenv("HOME"); h != "" {
		return h
	}
	return e.getenv("USERPROFILE")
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

// skillsCandidates are the paths a word may name: the text after each
// redirect operator within it (>x, 2>x, and f>x, since the splitter keeps
// an operator joined to the word before it), the word, an option's value
// after = or :, and the value of a NAME=value word.
func skillsCandidates(w string) []string {
	var out []string
	for _, t := range redirectTails(w, "<>") {
		if t.target != "" {
			out = append(out, t.target)
		}
	}
	out = append(out, w)
	if strings.HasPrefix(w, "-") {
		if _, v, ok := strings.Cut(w, "="); ok {
			out = append(out, v)
		} else if _, v, ok := strings.Cut(w, ":"); ok {
			out = append(out, v)
		}
		if !strings.HasPrefix(w, "--") && len(w) > 2 {
			// A short option's value joined to it: -o.claude/skills/x.
			out = append(out, w[2:])
		}
	} else if _, v, ok := strings.Cut(w, "::"); ok {
		// PowerShell's provider path: FileSystem::C:\x.
		out = append(out, v)
	} else if name, v, ok := strings.Cut(w, "="); ok && !strings.ContainsAny(name, `/\`) {
		out = append(out, v)
	}
	return out
}

// redirectTail is the text after one redirect operator in a word: its
// target when joined (>x), "" when the operator ends the word (the target
// is the next word); dup marks an operator that duplicates or closes a
// descriptor (>&2, >&-), which writes no file.
type redirectTail struct {
	target string
	dup    bool
}

// redirectTails are the tails of the operator characters of ops in w,
// wherever they stand: each run of operator characters with the | and &
// that may follow them (>, >>, >|, &>, *>, N>, >&N) counts once.
func redirectTails(w, ops string) []redirectTail {
	var out []redirectTail
	for k := 0; k < len(w); k++ {
		if !strings.ContainsRune(ops, rune(w[k])) {
			continue
		}
		end := k + 1
		for end < len(w) && strings.ContainsRune(ops+"|&", rune(w[end])) {
			end++
		}
		rest := w[end:]
		dup := strings.HasSuffix(w[k:end], "&") && (rest == "-" || rest != "" && strings.Trim(rest, "0123456789") == "")
		out = append(out, redirectTail{target: rest, dup: dup})
		k = end - 1
	}
	return out
}

// skillsNames reports whether word names a protected directory, a path in
// one, or a parent of one, resolved from dir. Each candidate path of the
// word is judged in each reading of its escape characters (skillsReadings).
func (e guardEnv) skillsNames(word, dir string, vars map[string]string) bool {
	if strings.HasPrefix(word, "-") && skillsText(e.skillsExpand(word, vars)) {
		// An option with a value joined to it, judged as a whole by its
		// text as well.
		return true
	}
	for _, c := range skillsCandidates(word) {
		for _, r := range skillsReadings(c) {
			if r != "" && e.skillsNamesPath(e.skillsExpand(r, vars), dir) {
				return true
			}
		}
	}
	return false
}

// skillsOpen are the characters after which the shell, not the word, gives
// the rest of a path: a variable or substitution left unexpanded, an escape,
// code's quotes and parentheses, a brace or a glob.
const skillsOpen = "$`%'\"(){}*?["

// skillsNamesPath judges one expanded reading x. A literal path is resolved.
// A brace with a comma is expanded as bash expands it, and each
// alternative judged. Any other word is judged by its text, and by the
// literal directory before its first open character: a glob counts from
// the directory it starts in (the call's own, with no separator before
// it), anything else only when a separator stands before it, so that
// echo $(date) or a JSON body in the home does not name the home.
func (e guardEnv) skillsNamesPath(x, dir string) bool {
	return e.skillsNamesDepth(x, dir, 0)
}

func (e guardEnv) skillsNamesDepth(x, dir string, depth int) bool {
	x = skillsDevicePath(x, dir)
	if x == "" {
		// An expansion to nothing: the shell drops the word.
		return false
	}
	i := strings.IndexAny(x, skillsOpen)
	if i < 0 && !strings.HasPrefix(x, "~") {
		p, ok := resolvePath(dir, x)
		return ok && (e.skillsInside(p) || e.skillsParent(p))
	}
	if skillsText(x) {
		return true
	}
	if alts, whole := braceAlternatives(x); alts != nil {
		if !whole || depth >= 4 {
			// More alternatives than the rule expands: counted as naming.
			return true
		}
		for _, a := range alts {
			if e.skillsNamesDepth(a, dir, depth+1) {
				return true
			}
		}
		return false
	}
	if i < 0 || strings.HasPrefix(x, "~") {
		return false
	}
	prefix := x[:i]
	j := strings.LastIndexAny(prefix, `/\`)
	if j < 0 && !strings.ContainsRune("*?[", rune(x[i])) {
		return false
	}
	base := "."
	if j == 0 {
		base = prefix[:1]
	} else if j > 0 {
		base = prefix[:j]
	}
	p, ok := resolvePath(dir, base)
	return ok && (e.skillsInside(p) || e.skillsParent(p))
}

// braceAlternatives is x with its first brace group that holds a comma at
// its own level expanded, as bash does (a{b,c}d gives abd and acd); nil
// when x has none. Nested groups are left to the next call. whole is false
// when the group has more alternatives than maxBraceAlternatives, of which
// only the first are given.
func braceAlternatives(x string) (alts []string, whole bool) {
	for start := 0; start < len(x); start++ {
		if x[start] != '{' {
			continue
		}
		level, cuts := 0, []int{start}
		for k := start; k < len(x); k++ {
			switch x[k] {
			case '{':
				level++
			case '}':
				level--
			case ',':
				if level == 1 {
					cuts = append(cuts, k)
				}
			}
			if level == 0 {
				if len(cuts) < 2 {
					break
				}
				cuts = append(cuts, k)
				var out []string
				for c := 0; c+1 < len(cuts) && len(out) < maxBraceAlternatives; c++ {
					out = append(out, x[:start]+x[cuts[c]+1:cuts[c+1]]+x[k+1:])
				}
				return out, len(cuts)-1 <= maxBraceAlternatives
			}
		}
	}
	return nil, true
}

// maxBraceAlternatives is how many alternatives of one brace group the
// rule expands.
const maxBraceAlternatives = 64

// skillsDevicePath is x with Windows' other spellings of a local path made
// plain: a local administrative share as its drive (also behind \\?\UNC\),
// then the device prefixes \\?\ and \\.\, which name the path after them.
func skillsDevicePath(x, dir string) string {
	x = windowsDrivePath(x, dir)
	for _, pre := range []string{"//?/", "//./"} {
		if strings.HasPrefix(slashPath(x), pre) {
			x = x[len(pre):]
		}
	}
	return windowsDrivePath(x, dir)
}

// skillsReadings are the readings of a word whose escape character the
// splitter kept because it precedes an ordinary character: the word as it
// is (a backslash then reads as a separator) and with bash's backslash,
// PowerShell's backquote or cmd's caret removed, as the shell removes it.
func skillsReadings(w string) []string {
	out := []string{w}
	for _, esc := range []string{`\`, "`", "^"} {
		if strings.Contains(w, esc) {
			out = append(out, strings.ReplaceAll(w, esc, ""))
		}
	}
	// bash's $'…' and $"…": the splitter removed the quotes and left the $
	// before text that is no variable's name.
	if len(w) > 1 && w[0] == '$' && !strings.ContainsRune("{(@*#?$!-_0123456789", rune(w[1])) && !isLetter(w[1]) {
		out = append(out, w[1:])
	}
	return out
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
	p = systemPath(p)
	for _, d := range e.protected {
		if skillsSamePath(p, d) || hasPathPrefix(p, d) {
			return true
		}
	}
	return false
}

// skillsParent reports whether p is a parent of a protected directory.
func (e guardEnv) skillsParent(p string) bool {
	p = systemPath(p)
	for _, d := range e.protected {
		if hasPathPrefix(d, p) {
			return true
		}
	}
	return false
}

// skillsSamePath compares two cleaned paths, without letter case on
// Windows and macOS, whose file systems ignore it by default.
func skillsSamePath(a, b string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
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
// "" when none: in every word, the text after each > wherever it stands,
// or the word after one that ends its word. A quoted > is judged too,
// which only refuses more.
func (e guardEnv) skillsRedirectTarget(c skillsCommand, vars map[string]string) string {
	for i, w := range c.all {
		for _, t := range redirectTails(w, ">") {
			if t.dup {
				continue
			}
			target := t.target
			if target == "" && i+1 < len(c.all) {
				target = c.all[i+1]
			}
			if target != "" && e.skillsNames(target, c.dir, vars) {
				return target
			}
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

// skillsAllowed reports whether c has a shape of the allowed list: an
// assignment, a cd, a redirect's own word, a read, a script run with its
// interpreter.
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
	}
	if _, ok := skillsInterpreterOptions[skillsInterpreterKind(prog)]; ok {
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

// skillsInterpreterOptions is the closed table of each interpreter's
// options before its script. A code option makes the run something other
// than the script file (a one-liner, a module, standard input, code loaded
// before the script, another working directory for its path) and refuses
// it; a value option takes the next word, or the rest of its cluster; a
// plain option is a flag; file names the script next. An option in none of
// them is refused. short holds the one-letter options that cluster after a
// single - (and +, for bash), by kind.
type skillsInterpreter struct {
	shortCode, shortValue, shortPlain string
	plus                              bool
	code, value, plain, file          []string
	// fold: options are matched in any letter case (PowerShell).
	fold bool
	// launcher: py's version selectors (-3, -3.12-64, -V:3.12).
	launcher *regexp.Regexp
}

var skillsInterpreterOptions = map[string]skillsInterpreter{
	"python": {
		shortCode: "cm", shortValue: "WX", shortPlain: "bBdEhiIOPqsSuvVx",
		launcher: regexp.MustCompile(`^-(?:[23](?:\.[0-9]+)?(?:-(?:32|64))?|V:\S+)$`),
	},
	"bash": {
		shortCode: "cs", shortValue: "oO", shortPlain: "abefhkmnptuvxBCEHPTlri", plus: true,
		code:  []string{"--rcfile", "--init-file"},
		plain: []string{"--norc", "--noprofile", "--posix", "--login", "--verbose"},
	},
	"node": {
		code: []string{"-e", "--eval", "-p", "--print", "-r", "--require", "--import", "--loader",
			"--experimental-loader", "-i", "--interactive"},
		plain: []string{"--no-warnings", "--no-deprecation", "--trace-warnings", "--trace-deprecation",
			"--trace-uncaught", "--enable-source-maps", "--preserve-symlinks", "--throw-deprecation"},
	},
	"powershell": {
		fold: true,
		code: []string{"-command", "-c", "-encodedcommand", "-e", "-ec", "-commandwithargs", "-cwa",
			"-workingdirectory", "-wd"},
		value: []string{"-executionpolicy", "-ex", "-ep", "-outputformat", "-of", "-o", "-inputformat", "-if",
			"-inp", "-windowstyle", "-w"},
		plain: []string{"-noprofile", "-nop", "-noninteractive", "-noni", "-nologo", "-nol"},
		file:  []string{"-file", "-f"},
	},
}

// skillsInterpreterKind is the table's key for an interpreter program.
func skillsInterpreterKind(prog string) string {
	switch {
	case prog == "python" || prog == "python3" || prog == "py" || strings.HasPrefix(prog, "python3."):
		return "python"
	case prog == "bash" || prog == "sh":
		return "bash"
	case prog == "pwsh" || prog == "powershell":
		return "powershell"
	}
	return prog
}

// skillsRun reports whether c runs a script file inside a protected
// directory with its interpreter: every option before the script is in the
// interpreter's table and none of them is a code option, and the first word
// that is not an option is the script.
func (e guardEnv) skillsRun(c skillsCommand, vars map[string]string) bool {
	o, ok := skillsInterpreterOptions[skillsInterpreterKind(program(c.words[0]))]
	if !ok {
		return false
	}
	args := c.words[1:]
	for i := 0; i < len(args); i++ {
		a := args[i]
		if o.fold {
			a = strings.ToLower(a)
		}
		option := strings.HasPrefix(a, "-") || o.plus && strings.HasPrefix(a, "+")
		switch {
		case !option:
			return e.skillsScriptRun(args, i, c.dir, vars)
		case a == "--" && !o.fold || slices.Contains(o.file, a):
			return i+1 < len(args) && e.skillsScriptRun(args, i+1, c.dir, vars)
		case slices.Contains(o.code, a):
			return false
		case slices.Contains(o.value, a):
			i++
		case slices.Contains(o.plain, a), o.launcher != nil && o.launcher.MatchString(a):
		case o.shortPlain != "" && len(a) > 1 && a[1] != '-':
			skip, ok := o.cluster(a[1:])
			if !ok {
				return false
			}
			i += skip
		default:
			return false
		}
	}
	return false
}

// skillsScriptRun reports whether args[script] is a script inside a
// protected directory and it is the only word of args that names a
// protected path: a script may take an output path as an argument, and
// the rule does not know the scripts.
func (e guardEnv) skillsScriptRun(args []string, script int, dir string, vars map[string]string) bool {
	if !e.skillsScript(args[script], dir, vars) {
		return false
	}
	for k, w := range args {
		if k != script && e.skillsNames(w, dir, vars) {
			return false
		}
	}
	return true
}

// cluster judges a cluster of one-letter options (ex of -ex): false when
// one is a code option or not in the table, and how many words after it a
// value option at its end takes.
func (o skillsInterpreter) cluster(letters string) (skip int, ok bool) {
	for k, ch := range letters {
		switch {
		case strings.ContainsRune(o.shortCode, ch):
			return 0, false
		case strings.ContainsRune(o.shortValue, ch):
			if k+1 < len(letters) {
				return 0, true
			}
			return 1, true
		case !strings.ContainsRune(o.shortPlain, ch):
			return 0, false
		}
	}
	return 0, true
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
	p = systemPath(p)
	for _, d := range e.protected {
		if hasPathPrefix(p, d) {
			return true
		}
	}
	return false
}
