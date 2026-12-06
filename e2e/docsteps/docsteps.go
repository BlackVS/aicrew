// Package docsteps reads the command lines of docs/BRING-UP.md that the
// scenarios run (task 01a1f9f5-a83e). The document is the source: a runnable
// line carries a marker with a stable step id, and the pilot simulation
// runs the line it reads here, not a copy of it.
//
// The markers are HTML comments, which a rendered page does not show:
//
//   - `<!-- run: ID [ID...] [per=WORD] -->` on the line right before a fenced
//     block names the block's command lines in order, one id each (a line
//     continued with a trailing backslash is one line);
//   - “ `LINE` <!-- run: ID [per=WORD] --> “ marks an inline code span;
//   - “ `FLAGS` <!-- run-add: ID [ID...] --> “ marks flags the document
//     names as an addition to those steps (a private CA, no terminal);
//   - “ `FLAGS` <!-- run-alt: ID [ID...] --> “ marks the document's
//     alternative for flags the steps already have: each flag it names
//     replaces the step's flag of that name, with its value, and a flag
//     the step lacks is refused.
//
// The lines read are those that run aicrew, aicrew-agent or aimem
// (Command, Tool); docs/E2E-PILOT-SIM.md names the other programs' lines.
//
// A "Check:" sentence outside a fenced block carries `<!-- check: ID -->`
// right after the word, `Check: <!-- check: ID -->`: checks.json names
// the scenario or the test that asserts it, or exempts it with a reason
// (LoadChecks).
//
// per=WORD names the step's example value that the document says to vary per
// member ("another --label for the coordinator"): Line replaces it as a word.
// A placeholder is a word in capitals the document uses for a value
// (PROJECT, HOME, HUB_URL); Line fills every one or refuses the step.
package docsteps

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Step is one marked command line.
type Step struct {
	ID   string
	Line string // the command line, continuations joined
	Per  string // the example value varied per member, if any
	At   int    // the document's line number
	adds []string
	alts []string
}

// Command is a line or an inline span of the document that runs aicrew,
// aicrew-agent or aimem, wherever the tool's name stands in it (after
// `sudo -iu USER`, a variable's assignment or shell punctuation too),
// marked or not. Other programs' lines are outside: docs/E2E-PILOT-SIM.md
// names them.
type Command struct {
	Line string
	At   int
	ID   string // empty when unmarked
	// Mention is an inline span that starts with the tool's name and has
	// no flag and no placeholder (`aicrew team setup`): it names a command
	// and needs no marker.
	Mention bool
}

// Tools are the programs whose lines the document's check covers.
var Tools = []string{"aicrew", "aicrew-agent", "aimem"}

// Tool is the index of the first word that is one of Tools (by its base
// name, so ~/aicrew/bin/aicrew too), or -1.
func Tool(words []string) int {
	for i, w := range words {
		if slices.Contains(Tools, w[strings.LastIndex(w, "/")+1:]) {
			return i
		}
	}
	return -1
}

// Invocation is the words of the first command of line that names one of
// Tools, from the tool's name to the shell punctuation that ends it, or
// nil. It over-approximates rather than parses shell, in two steps. First
// the line is cut at each unquoted `$(`, backquote, `|`, `;`, `&`, `(` and
// `)`, which keeps a quoted value whole (`--reason "a (b) c"`). Where that
// finds no tool, it is cut again with only single quotes opaque, since the
// shell runs a command substitution or backquotes inside double quotes
// (`state="$(aicrew team state ...)"`). In either step the tool's name
// counts as a word anywhere in a piece, so `command -v aicrew` asks for a
// marker too, the safe side.
func Invocation(line string) []string {
	for _, loose := range []bool{false, true} {
		for _, piece := range pieces(line, loose) {
			words := Split(piece)
			if i := Tool(words); i >= 0 {
				return words[i:]
			}
		}
	}
	return nil
}

// pieces cuts a line at its shell punctuation outside quotes, or with
// loose outside single quotes only.
func pieces(s string, loose bool) []string {
	var out []string
	var cur strings.Builder
	quote := rune(0)
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"' && !loose:
			quote = r
		case strings.ContainsRune("`|;&()", r):
			out = append(out, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteRune(r)
	}
	return append(out, cur.String())
}

// Doc is the document's steps and command lines.
type Doc struct {
	Steps    map[string]*Step
	Commands []Command
	// Checks is each check marker's id and the document's line of it.
	Checks map[string]int
	// Unchecked is the line of each "Check:" without its marker.
	Unchecked []int
}

var (
	runMarker  = regexp.MustCompile(`^<!-- run: ([^>]*?) -->$`)
	inlineMark = regexp.MustCompile("`([^`]+)` <!-- (run|run-add|run-alt): ([^>]*?) -->")
	spanRe     = regexp.MustCompile("`([^`]+)`")
	placeRe    = regexp.MustCompile(`[A-Z][A-Z0-9_]+`)
	checkWord  = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])Check:`)
	checkMark  = regexp.MustCompile(`^Check: <!-- check: ([a-z0-9][a-z0-9-]*) -->`)
)

// Load reads the document at path.
func Load(path string) (*Doc, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(raw)
}

// Parse reads the document's markers and command lines.
func Parse(raw []byte) (*Doc, error) {
	d := &Doc{Steps: map[string]*Step{}, Checks: map[string]int{}}
	var mark *pending
	var fence bool
	var block []string
	var blockAt []int
	var cont string
	var contAt int
	var addAlt []struct {
		kind, text string
		ids        []string
		at         int
	}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Text()
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "```") {
			if !fence {
				fence, block, blockAt, cont = true, nil, nil, ""
				continue
			}
			fence = false
			if cont != "" {
				return nil, fmt.Errorf("line %d: a continued line ends the block", n)
			}
			if err := d.closeBlock(block, blockAt, mark); err != nil {
				return nil, err
			}
			mark = nil
			continue
		}
		if fence {
			if cont == "" {
				contAt = n
			}
			if strings.HasSuffix(trim, `\`) {
				cont += strings.TrimSpace(strings.TrimSuffix(trim, `\`)) + " "
				continue
			}
			full := strings.TrimSpace(cont + trim)
			cont = ""
			if full == "" || strings.HasPrefix(full, "#") {
				continue
			}
			block, blockAt = append(block, full), append(blockAt, contAt)
			continue
		}
		if mark != nil && trim != "" {
			return nil, fmt.Errorf("line %d: the run marker of line %d is not right before a fenced block", n, mark.at)
		}
		for _, at := range checkWord.FindAllStringIndex(line, -1) {
			m := checkMark.FindStringSubmatch(line[at[1]-len("Check:"):])
			if m == nil {
				d.Unchecked = append(d.Unchecked, n)
				continue
			}
			if prev, ok := d.Checks[m[1]]; ok {
				return nil, fmt.Errorf("line %d: check %s is already marked at line %d", n, m[1], prev)
			}
			d.Checks[m[1]] = n
		}
		if m := runMarker.FindStringSubmatch(trim); m != nil {
			ids, per := fields(m[1])
			mark = &pending{ids: ids, per: per, at: n}
			continue
		}
		marked := map[int]bool{}
		for _, m := range inlineMark.FindAllStringSubmatchIndex(line, -1) {
			text, kind := line[m[2]:m[3]], line[m[4]:m[5]]
			ids, per := fields(line[m[6]:m[7]])
			marked[m[2]] = true
			switch kind {
			case "run":
				if len(ids) != 1 {
					return nil, fmt.Errorf("line %d: an inline run marker names one id", n)
				}
				if err := d.add(&Step{ID: ids[0], Line: text, Per: per, At: n}); err != nil {
					return nil, err
				}
				d.Commands = append(d.Commands, Command{Line: text, At: n, ID: ids[0]})
			default:
				addAlt = append(addAlt, struct {
					kind, text string
					ids        []string
					at         int
				}{kind, text, ids, n})
			}
		}
		for _, m := range spanRe.FindAllStringSubmatchIndex(line, -1) {
			if marked[m[2]] {
				continue
			}
			text := line[m[2]:m[3]]
			if Invocation(text) != nil {
				d.Commands = append(d.Commands, Command{Line: text, At: n, Mention: mention(text)})
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if fence {
		return nil, fmt.Errorf("the document ends inside a fenced block")
	}
	if mark != nil {
		return nil, fmt.Errorf("line %d: a run marker without its block", mark.at)
	}
	// A command line repeated as written elsewhere in the document is the
	// marked step's line: the marker is needed once.
	ids := make([]string, 0, len(d.Steps))
	for id := range d.Steps {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for i, c := range d.Commands {
		for _, id := range ids {
			if c.ID == "" && d.Steps[id].Line == c.Line {
				d.Commands[i].ID = id
				break
			}
		}
	}
	for _, a := range addAlt {
		for _, id := range a.ids {
			s := d.Steps[id]
			if s == nil {
				return nil, fmt.Errorf("line %d: %s names step %s, which is not marked", a.at, a.kind, id)
			}
			if a.kind == "run-add" {
				s.adds = append(s.adds, a.text)
			} else {
				s.alts = append(s.alts, a.text)
			}
		}
	}
	return d, nil
}

// closeBlock records a fenced block's command lines, under its marker's ids.
func (d *Doc) closeBlock(lines []string, at []int, mark *pending) error {
	if mark == nil {
		for i, l := range lines {
			if Invocation(l) != nil {
				d.Commands = append(d.Commands, Command{Line: l, At: at[i]})
			}
		}
		return nil
	}
	if len(mark.ids) != len(lines) {
		return fmt.Errorf("line %d: the run marker names %d ids for a block of %d lines", mark.at, len(mark.ids), len(lines))
	}
	for i, l := range lines {
		if err := d.add(&Step{ID: mark.ids[i], Line: l, Per: mark.per, At: at[i]}); err != nil {
			return err
		}
		if Invocation(l) != nil {
			d.Commands = append(d.Commands, Command{Line: l, At: at[i], ID: mark.ids[i]})
		}
	}
	return nil
}

// pending is a run marker waiting for its fenced block.
type pending struct {
	ids []string
	per string
	at  int
}

func (d *Doc) add(s *Step) error {
	if prev := d.Steps[s.ID]; prev != nil {
		return fmt.Errorf("line %d: step %s is already marked at line %d", s.At, s.ID, prev.At)
	}
	d.Steps[s.ID] = s
	return nil
}

// fields splits a marker's words into its ids and its per= value.
func fields(s string) (ids []string, per string) {
	for _, f := range strings.Fields(s) {
		if v, ok := strings.CutPrefix(f, "per="); ok {
			per = v
			continue
		}
		ids = append(ids, f)
	}
	return ids, per
}

// mention says whether an inline span names a command and runs nothing: it
// is one piece that starts with the tool's name, with neither a flag nor a
// placeholder.
func mention(s string) bool {
	return len(pieces(s, true)) == 1 && Tool(Split(s)) == 0 && bare(s)
}

// bare says whether a span has neither a flag nor a placeholder.
func bare(s string) bool {
	for _, w := range Split(s) {
		if strings.HasPrefix(w, "-") || fill(w, func(p string) string { return "" }) != w {
			return false
		}
	}
	return true
}

// Options are what a scenario gives a step's line.
type Options struct {
	Values map[string]string // a value for each placeholder
	Per    string            // the member's value for the step's per= word
	Adds   []string          // additions, each the text of a run-add marker of the step
	Alt    bool              // the step's run-alt flags in place of its own
}

// Line is step id's command line as a scenario runs it.
func (d *Doc) Line(id string, o Options) (string, error) {
	s := d.Steps[id]
	if s == nil {
		return "", fmt.Errorf("step %s is not marked in the document", id)
	}
	words := splitWords(s.Line)
	if o.Alt {
		if len(s.alts) == 0 {
			return "", fmt.Errorf("step %s has no run-alt marker", id)
		}
		for _, alt := range s.alts {
			var err error
			if words, err = replaceFlags(words, splitWords(alt)); err != nil {
				return "", fmt.Errorf("step %s: its run-alt %q: %w", id, alt, err)
			}
		}
	}
	for _, a := range o.Adds {
		found := false
		for _, have := range s.adds {
			found = found || have == a
		}
		if !found {
			return "", fmt.Errorf("step %s: %q is not marked as its addition", id, a)
		}
		words = append(words, splitWords(a)...)
	}
	var per *regexp.Regexp
	if o.Per != "" {
		if s.Per == "" {
			return "", fmt.Errorf("step %s names no per= word", id)
		}
		per = regexp.MustCompile(`\b` + regexp.QuoteMeta(s.Per) + `\b`)
	}
	var missing []string
	for i, w := range words {
		words[i] = w.filled(fillPer(w.text, per, o.Per, func(p string) string {
			v, ok := o.Values[p]
			if !ok {
				missing = append(missing, p)
				return p
			}
			return v
		}))
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return "", fmt.Errorf("step %s: no value for %s", id, strings.Join(unique(missing), ", "))
	}
	return join(words), nil
}

// Text is step id's line as the document writes it, each placeholder
// replaced by its value and nothing else changed: the form for a shell
// other than sh, such as the document's PowerShell lines, which Line's
// quoting for sh would change. A value is put in unquoted, so each must be
// plain (letters, digits and -_./:=@+%), with no leading @, which
// PowerShell reads as splatting.
func (d *Doc) Text(id string, values map[string]string) (string, error) {
	s := d.Steps[id]
	if s == nil {
		return "", fmt.Errorf("step %s is not marked in the document", id)
	}
	var bad []string
	line := fill(s.Line, func(p string) string {
		v, ok := values[p]
		if !ok || v == "" || strings.Trim(v, safeChars) != "" || strings.HasPrefix(v, "@") || strings.Contains(v, ",") {
			bad = append(bad, p)
			return p
		}
		return v
	})
	if len(bad) > 0 {
		sort.Strings(bad)
		return "", fmt.Errorf("step %s: no plain value for %s", id, strings.Join(unique(bad), ", "))
	}
	return line, nil
}

// Placeholders are the capitals words of step id's line, its additions and
// alternatives included.
func (d *Doc) Placeholders(id string) []string {
	s := d.Steps[id]
	if s == nil {
		return nil
	}
	var out []string
	for _, t := range append(append([]string{s.Line}, s.adds...), s.alts...) {
		for _, w := range Split(t) {
			fill(w, func(p string) string { out = append(out, p); return p })
		}
	}
	sort.Strings(out)
	return unique(out)
}

// fillPer is fill with each match of per, when per is not nil, replaced by
// value. Only the document's text is read for placeholders: a member's
// value in capitals, or with a braced variable, is put in as it is.
func fillPer(w string, per *regexp.Regexp, value string, f func(string) string) string {
	if per == nil {
		return fill(w, f)
	}
	var b strings.Builder
	last := 0
	for _, m := range per.FindAllStringIndex(w, -1) {
		b.WriteString(fill(w[last:m[0]], f))
		b.WriteString(value)
		last = m[1]
	}
	b.WriteString(fill(w[last:], f))
	return b.String()
}

// fill replaces each placeholder of w with f's value. A word in capitals
// after `$` is a shell variable ($USER), not a placeholder.
func fill(w string, f func(string) string) string {
	var b strings.Builder
	last := 0
	for _, m := range placeRe.FindAllStringIndex(w, -1) {
		if m[0] > 0 && (w[m[0]-1] == '$' || isWord(w[m[0]-1])) || m[1] < len(w) && isWord(w[m[1]]) {
			continue
		}
		b.WriteString(w[last:m[0]])
		b.WriteString(f(w[m[0]:m[1]]))
		last = m[1]
	}
	b.WriteString(w[last:])
	return b.String()
}

func isWord(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

// replaceFlags puts each flag of alt, with its value, in place of the
// line's flag of that name. alt is pairs of a flag and its value, and each
// of its flags must be one the line has: an alternative replaces, it adds
// nothing.
func replaceFlags(line, alt []word) ([]word, error) {
	if len(alt)%2 != 0 {
		return nil, fmt.Errorf("not pairs of a flag and its value")
	}
	line = slices.Clone(line)
	for i := 0; i < len(alt); i += 2 {
		if !strings.HasPrefix(alt[i].text, "-") {
			return nil, fmt.Errorf("%q is not a flag", alt[i].text)
		}
		found := false
		for j := 0; j+1 < len(line); j++ {
			if line[j].text == alt[i].text {
				line[j+1], found = alt[i+1], true
			}
		}
		if !found {
			return nil, fmt.Errorf("the step has no flag %s", alt[i].text)
		}
	}
	return line, nil
}

func unique(s []string) []string {
	var out []string
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// word is a word of a document line: its text, and how the document
// writes it. quote is 0 for a word written without quotes, else the quote
// it is written in (the last, for a word that mixes them). literal is set
// on a word filled from a value, which is a literal whatever the document
// wrote around it.
type word struct {
	text    string
	quote   rune
	literal bool
}

// filled is w with its text replaced; a changed text came from a value.
func (w word) filled(text string) word {
	if text != w.text {
		w.text, w.literal = text, true
	}
	return w
}

// Split splits a command line into its words as sh does for the quoting
// the document uses: single and double quotes, no expansion.
func Split(s string) []string {
	ws := splitWords(s)
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = w.text
	}
	return out
}

// splitWords is Split with each word's quoting.
func splitWords(s string) []word {
	var out []word
	var cur strings.Builder
	in, quote, used := false, rune(0), rune(0)
	for _, r := range s {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			cur.WriteRune(r)
		case r == '\'' || r == '"':
			quote, used, in = r, r, true
		case r == ' ' || r == '\t':
			if in {
				out = append(out, word{text: cur.String(), quote: used})
				cur.Reset()
				in, used = false, 0
			}
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if in {
		out = append(out, word{text: cur.String(), quote: used})
	}
	return out
}

// Join quotes the words for sh, each read as a word the document writes
// without quotes: in single quotes where a word needs any.
func Join(words []string) string {
	ws := make([]word, len(words))
	for i, w := range words {
		ws[i] = word{text: w}
	}
	return join(ws)
}

// join quotes the words for sh as the document writes them. Only a word
// written without quotes and not filled from a value can be one of the
// shell's own words. A word the document quotes keeps its quotes, and a
// value is a literal, never a home path or a variable.
func join(words []word) string {
	out := make([]string, len(words))
	for i, w := range words {
		bare := w.quote == 0 && !w.literal
		switch {
		case w.text != "" && strings.Trim(w.text, safeChars) == "":
			out[i] = w.text
		case bare && (w.text == "&&" || homeWord.MatchString(w.text)):
			// The shell's own words, as a person's shell reads them: the
			// list operator, and a path from a home (~/x, ~sessiond/x).
			out[i] = w.text
		case (bare || w.quote == '"' && !w.literal) && shellVar.MatchString(w.text):
			// $USER or "$USER": the variable, expanded and kept one word.
			out[i] = `"` + w.text + `"`
		default:
			out[i] = "'" + strings.ReplaceAll(w.text, "'", `'\''`) + "'"
		}
	}
	return strings.Join(out, " ")
}

const safeChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./:=@,+%"

var (
	homeWord = regexp.MustCompile(`^~[a-z_][a-z0-9_-]*(/[A-Za-z0-9._/-]*)?$|^~(/[A-Za-z0-9._/-]*)?$`)
	shellVar = regexp.MustCompile(`^\$[A-Z_][A-Z0-9_]*$`)
)
