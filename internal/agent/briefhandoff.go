package agent

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// What a turn's brief carries of the member's docs/HANDOFF.md
// (docs/DESIGN-TURNS.md, section 3, "The handoff in the brief"). The parts
// that say where the member stands are carried whole; the parts that grow
// through a day share one bound, maxBriefHandoffGrowing, newest entries
// first, and each one cut ends with a line that counts what it left out and
// names where to read it. So a member late in a day starts from about as
// much text as one early in it, and the file itself is never changed.
//
//   - A worker: the CURRENT ATTEMPT section's first line and its Decisions,
//     Next and Open questions are whole; its Done, and any other text the
//     member put in the section, grow.
//   - A coordinator: the file's header, everything before its first "## "
//     heading, is whole; each "## " section grows. A file without such a
//     heading has its first paragraph as the header and the rest as one
//     section.
//
// An entry is a top-level list item, or a paragraph outside a list; the
// newest are the last, since a member appends.

const (
	// maxBriefHandoffGrowing is B: what the growing parts take of a brief
	// together, their headings and count lines included.
	maxBriefHandoffGrowing = 4 << 10
	// maxHandoffRead is the largest docs/HANDOFF.md a coordinator's brief
	// reads; a larger file is named, not read.
	maxHandoffRead = 256 << 10
)

// The worker's parts that are carried whole, by their headings.
var wholeWorkerParts = []string{"### Decisions", "### Next", "### Open questions"}

// The fixed sentences of a handoff the brief cannot carry as usual.
const (
	handoffMissing  = "(`docs/HANDOFF.md` is missing in the home: there is nothing to continue from.)\n"
	handoffEmpty    = "(`docs/HANDOFF.md` is empty: there is nothing to continue from.)\n"
	handoffOversize = "(`docs/HANDOFF.md` is over %d KiB, so this brief carries none of it: read it in the home.)\n"
	handoffUnread   = "(`docs/HANDOFF.md` could not be read for this brief: read it in the home before you act.)\n"
	sectionEmpty    = "(The CURRENT ATTEMPT section records nothing yet.)\n"
)

// handoffPart is a part of a handoff: its heading line ("" for text
// without one) and its body.
type handoffPart struct {
	head  string
	body  string
	whole bool
}

func (p handoffPart) text() string {
	switch {
	case p.head == "":
		return p.body
	case p.body == "":
		return p.head
	}
	return p.head + "\n\n" + p.body
}

// splitParts splits s at its lines that start with prefix, a heading of
// one level ("## " or "### "): the text before the first one, if any, and
// each heading with its body.
func splitParts(s, prefix string) []handoffPart {
	var parts []handoffPart
	cur := handoffPart{}
	var body []string
	flush := func() {
		cur.body = joinTrimmed(body)
		if cur.head != "" || cur.body != "" {
			parts = append(parts, cur)
		}
	}
	for _, ln := range strings.Split(s, "\n") {
		if strings.HasPrefix(ln, prefix) {
			flush()
			cur, body = handoffPart{head: strings.TrimRight(ln, " \t\r")}, nil
			continue
		}
		body = append(body, ln)
	}
	flush()
	return parts
}

// handoffEntries are body's entries in order: each top-level list item
// with its continuation lines, and each paragraph outside a list.
func handoffEntries(body string) []string {
	var out []string
	var cur []string
	flush := func() {
		if e := joinTrimmed(cur); e != "" {
			out = append(out, e)
		}
		cur = nil
	}
	for _, ln := range strings.Split(body, "\n") {
		switch {
		case blankLine(ln):
			// A blank line ends a paragraph; a list item goes on after one
			// only when the next line is indented.
			if len(cur) > 0 && !listItem(cur[0]) {
				flush()
				continue
			}
			cur = append(cur, ln)
		case listItem(ln):
			flush()
			cur = append(cur, ln)
		case len(cur) > 0 && listItem(cur[0]) && blankLine(cur[len(cur)-1]) && !indentedLine(ln):
			flush()
			cur = append(cur, ln)
		default:
			cur = append(cur, ln)
		}
	}
	flush()
	return out
}

// lf is s with its CRLF line ends as LF: a member's editor may save the
// handoff either way, and the brief reads both alike. A CR at the very end
// is a CRLF whose LF a reader trimmed, as parseHandoff does to the section.
func lf(s string) string { return strings.TrimSuffix(strings.ReplaceAll(s, "\r\n", "\n"), "\r") }

// blankLine says ln holds nothing but white space, a CR of a CRLF file
// included.
func blankLine(ln string) bool { return strings.TrimSpace(ln) == "" }

// joinTrimmed joins lines without their leading and trailing blank lines.
func joinTrimmed(lines []string) string {
	for len(lines) > 0 && blankLine(lines[0]) {
		lines = lines[1:]
	}
	for len(lines) > 0 && blankLine(lines[len(lines)-1]) {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}

// firstParagraph cuts s at its first blank line.
func firstParagraph(s string) (head, rest string) {
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		if blankLine(ln) {
			return joinTrimmed(lines[:i]), joinTrimmed(lines[i+1:])
		}
	}
	return joinTrimmed(lines), ""
}

func indentedLine(ln string) bool { return strings.HasPrefix(ln, " ") || strings.HasPrefix(ln, "\t") }

// listItem says ln starts a top-level list item: "- ", "* ", "+ " or a
// number with "." or ")".
func listItem(ln string) bool {
	if strings.HasPrefix(ln, "- ") || strings.HasPrefix(ln, "* ") || strings.HasPrefix(ln, "+ ") {
		return true
	}
	i := 0
	for i < len(ln) && ln[i] >= '0' && ln[i] <= '9' {
		i++
	}
	return i > 0 && i+1 < len(ln) && (ln[i] == '.' || ln[i] == ')') && ln[i+1] == ' '
}

// countLine is the line that ends a cut part: how many of its entries the
// brief left out, whether it cut the start of the newest, and where to
// read them.
func countLine(left int, cutNewest bool, unit, where string) string {
	cut := ""
	if cutNewest {
		cut = ", and the start of the newest"
	}
	return fmt.Sprintf("(%d earlier %s left out%s: read them in `docs/HANDOFF.md`, %s.)", left, unit, cut, where)
}

// newestWithin is the newest entries that fit, joined as the body held
// them, how many it left out, and whether it kept only the end of the
// newest one, which happens when even that one does not fit. room says how
// many bytes the entries may take with left of them left out.
func newestWithin(entries []string, room func(left int, cutNewest bool) int) (body string, left int, cutNewest bool) {
	kept, size := 0, 0
	for i := len(entries) - 1; i >= 0; i-- {
		add := len(entries[i])
		if kept > 0 {
			add += 2
		}
		if size+add > room(i, false) {
			break
		}
		kept, size = kept+1, size+add
	}
	if kept == 0 && len(entries) > 0 {
		if c := cutStart(entries[len(entries)-1], room(len(entries)-1, true)); c != "" {
			return c, len(entries) - 1, true
		}
		return "", len(entries), false
	}
	return strings.Join(entries[len(entries)-kept:], "\n\n"), len(entries) - kept, false
}

// cutStart keeps the end of s within n bytes, after an ellipsis: the
// newest lines of an entry the member appends to.
func cutStart(s string, n int) string {
	const ellipsis = "…"
	if len(s) <= n {
		return s
	}
	if n <= len(ellipsis) {
		return ""
	}
	return ellipsis + strings.TrimLeft(strings.ToValidUTF8(s[len(s)-(n-len(ellipsis)):], ""), " \t\n")
}

// shareGrowing renders parts in their order, the whole ones as they are and
// the growing ones within budget together: a growing part that fits its
// share is whole, and the share of the others is what the smaller ones
// leave, divided equally. unit names an entry in a count line, and where
// names a part's place in the file.
func shareGrowing(parts []handoffPart, budget int, unit string, where func(handoffPart) string) []string {
	out := make([]string, len(parts))
	var growing []int
	for i, p := range parts {
		out[i] = p.text()
		if !p.whole {
			growing = append(growing, i)
		}
	}
	// The smaller parts first: each takes what it needs while it is within
	// an equal share of what is left.
	slices.SortStableFunc(growing, func(a, b int) int { return len(out[a]) - len(out[b]) })
	left := budget
	for k, i := range growing {
		share := left / (len(growing) - k)
		if len(out[i])+2 <= share {
			left -= len(out[i]) + 2
			continue
		}
		p := parts[i]
		entries := handoffEntries(p.body)
		fixed := 2 + 2 // before the count line, and after the part
		if p.head != "" {
			fixed += len(p.head) + 2
		}
		body, cut, cutNewest := newestWithin(entries, func(left int, cutNewest bool) int {
			return share - fixed - len(countLine(left, cutNewest, unit, where(p)))
		})
		line := countLine(cut, cutNewest, unit, where(p))
		if body == "" {
			out[i] = handoffPart{head: p.head, body: line}.text()
		} else {
			out[i] = handoffPart{head: p.head, body: body + "\n\n" + line}.text()
		}
		left -= len(out[i]) + 2
	}
	return dropOver(out, parts, budget)
}

// dropOver keeps the growing parts within budget when their headings and
// count lines alone exceed it, as with very many sections: the last ones
// in the file's order are left out, and one line counts them.
func dropOver(out []string, parts []handoffPart, budget int) []string {
	size := func() int {
		n := 0
		for i, p := range parts {
			if !p.whole && out[i] != "" {
				n += len(out[i]) + 2
			}
		}
		return n
	}
	dropped := 0
	line := func() string {
		return fmt.Sprintf("(%d more sections left out: read them in `docs/HANDOFF.md`.)", dropped)
	}
	over := func() bool {
		n := size()
		if dropped > 0 {
			n += len(line()) + 2
		}
		return n > budget
	}
	for i := len(parts) - 1; i >= 0 && over(); i-- {
		if !parts[i].whole {
			out[i], dropped = "", dropped+1
		}
	}
	kept := out[:0]
	for _, s := range out {
		if s != "" {
			kept = append(kept, s)
		}
	}
	if dropped > 0 {
		kept = append(kept, line())
	}
	return kept
}

// workerSectionInBrief is the CURRENT ATTEMPT section as the brief carries
// it: its first line and its whole parts as they are, and the rest within
// maxBriefHandoffGrowing.
func workerSectionInBrief(section string) string {
	section = joinTrimmed(strings.Split(lf(section), "\n"))
	first, rest, _ := strings.Cut(section, "\n")
	parts := splitParts(strings.Trim(rest, "\n"), "### ")
	empty := true
	for i, p := range parts {
		parts[i].whole = p.head != "" && slices.Contains(wholeWorkerParts, p.head)
		empty = empty && p.body == ""
	}
	out := shareGrowing(parts, maxBriefHandoffGrowing, "items", func(p handoffPart) string {
		if p.head == "" {
			return "CURRENT ATTEMPT"
		}
		return "CURRENT ATTEMPT, " + strings.TrimPrefix(p.head, "### ")
	})
	s := strings.TrimRight(first, " \t\r")
	if len(out) > 0 {
		s += "\n\n" + strings.Join(out, "\n\n")
	}
	if empty {
		s += "\n\n" + strings.TrimSuffix(sectionEmpty, "\n")
	}
	return s
}

// coordinatorHandoffInBrief is the coordinator's docs/HANDOFF.md as the
// brief carries it: its header whole, its sections within
// maxBriefHandoffGrowing.
func coordinatorHandoffInBrief(doc string) string {
	parts := splitParts(strings.Trim(lf(doc), "\n"), "## ")
	if len(parts) > 0 && parts[0].head == "" {
		parts[0].whole = true
	}
	if len(parts) == 1 && parts[0].whole {
		// No "## " heading: the first paragraph is the header.
		head, rest := firstParagraph(parts[0].body)
		parts = []handoffPart{{body: head, whole: true}}
		if rest != "" {
			parts = append(parts, handoffPart{body: rest})
		}
	}
	out := shareGrowing(parts, maxBriefHandoffGrowing, "paragraphs", func(p handoffPart) string {
		if p.head == "" {
			return "after its first paragraph"
		}
		return "under " + strings.TrimPrefix(p.head, "## ")
	})
	return strings.Join(out, "\n\n")
}

// readHandoffForBrief reads the home's docs/HANDOFF.md up to
// maxHandoffRead; the sentence says why there is no text to carry.
func readHandoffForBrief(path string) (doc, sentence string, err error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return "", handoffMissing, nil
	}
	if err != nil {
		return "", handoffUnread, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxHandoffRead+1))
	switch {
	case err != nil:
		return "", handoffUnread, err
	case len(raw) > maxHandoffRead:
		return "", fmt.Sprintf(handoffOversize, maxHandoffRead>>10), nil
	case strings.TrimSpace(string(raw)) == "":
		return "", handoffEmpty, nil
	}
	return string(raw), "", nil
}
