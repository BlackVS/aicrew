package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func same(s string) string { return s }

// fill is n bytes or a little more of list items, numbered from 1 so the
// newest is the last.
func fill(prefix string, n int) string {
	var b strings.Builder
	for i := 1; b.Len() < n; i++ {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "- %s item %d: did a step of the attempt and noted what it showed.", prefix, i)
	}
	return b.String()
}

// paragraphs is n bytes or a little more of paragraphs, numbered from 1.
func paragraphs(prefix string, n int) string {
	var b strings.Builder
	for i := 1; b.Len() < n; i++ {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "%s paragraph %d: a note the coordinator kept\nover two lines.", prefix, i)
	}
	return b.String()
}

// Acceptance criterion 3, a worker: with the whole parts fixed, a section
// whose Done is filled to 1 KiB and one filled to 32 KiB give briefs that
// differ by at most the bound; the whole parts are never cut, and the
// newest Done item is carried.
func TestWorkerHandoffBound(t *testing.T) {
	if maxBriefHandoffGrowing != 4<<10 {
		t.Fatalf("the bound is %d bytes; DESIGN-TURNS section 3 states 4 KiB", maxBriefHandoffGrowing)
	}
	e := newLoopEnv(t)
	a := &memberAttempt{ID: "att-1", Task: TaskRef{TaskID: "task-1"}}
	whole := map[string]string{
		// Large enough that a share of the bound could not hold it.
		"### Decisions":      fill("Decision", 3<<10),
		"### Next":           "- Push the fix and re-request the review.",
		"### Open questions": "- None.",
	}
	section := func(done string) string {
		return sectionMarkLine(a) + "\n\n### Done\n\n" + done + "\n\n### Decisions\n\n" + whole["### Decisions"] +
			"\n\n### Next\n\n" + whole["### Next"] + "\n\n### Open questions\n\n" + whole["### Open questions"]
	}
	brief := func(done string) string {
		in := briefInput{attempt: a, handoff: &handoffDoc{HasSection: true, Section: section(done)}}
		return e.loop.briefMemory(in, maxBriefBytes, same)
	}
	small, big := brief(fill("Done", 1<<10)), brief(fill("Done", 32<<10))
	if d := len(big) - len(small); d > maxBriefHandoffGrowing || d < -maxBriefHandoffGrowing {
		t.Fatalf("the briefs differ by %d bytes, over %d", d, maxBriefHandoffGrowing)
	}
	for _, b := range []string{small, big} {
		if !strings.Contains(b, sectionMarkLine(a)+"\n\n") {
			t.Errorf("the section's first line is not whole:\n%s", b)
		}
		for head, body := range whole {
			if !strings.Contains(b, head+"\n\n"+body) {
				t.Errorf("%s is not whole:\n%s", head, b)
			}
		}
	}
	last := fill("Done", 32<<10)
	newest := last[strings.LastIndex(last, "\n")+1:]
	if !strings.Contains(big, newest) || strings.Contains(big, "- Done item 1:") ||
		!strings.Contains(big, "earlier items left out: read them in `docs/HANDOFF.md`, CURRENT ATTEMPT, Done.)") {
		t.Fatalf("the 32 KiB Done:\n%s", big)
	}
	if strings.Contains(small, "left out") || !strings.Contains(small, "- Done item 1:") {
		t.Fatalf("the 1 KiB Done is not whole:\n%s", small)
	}
	// Text of the section outside the four parts grows with Done and
	// shares the bound with it.
	extra := sectionMarkLine(a) + "\n\n" + paragraphs("Loose", 16<<10) + "\n\n### Done\n\n" + fill("Done", 16<<10) +
		"\n\n### Next\n\n" + whole["### Next"]
	got := workerSectionInBrief(extra)
	if len(got) > len(sectionMarkLine(a))+len("\n\n### Next\n\n"+whole["### Next"])+2+maxBriefHandoffGrowing ||
		!strings.Contains(got, "CURRENT ATTEMPT.)") || !strings.Contains(got, "CURRENT ATTEMPT, Done.)") {
		t.Fatalf("the loose text and Done (%d bytes):\n%s", len(got), got)
	}
}

// Acceptance criterion 3, a coordinator: with the header fixed, sections
// filled to 1 KiB and to 32 KiB give briefs that differ by at most the
// bound; the header is never cut, each cut section ends with its count
// line, and a small section next to a large one stays whole.
func TestCoordinatorHandoffBound(t *testing.T) {
	e := newLoopEnv(t)
	header := "# Handoff\n\nThe coordinator of team crew; the board is the project's."
	write := func(notes, plan string) string {
		doc := header + "\n\n## Coordinator notes\n\n" + notes + "\n\n## Plan\n\n" + plan + "\n\n## Short\n\nOne line.\n"
		if err := os.MkdirAll(filepath.Dir(handoffPath(e.home)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(handoffPath(e.home), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		return e.loop.coordinatorHandoff(same, maxBriefBytes)
	}
	small := write(paragraphs("Notes", 512), paragraphs("Plan", 512))
	big := write(paragraphs("Notes", 24<<10), paragraphs("Plan", 8<<10))
	if d := len(big) - len(small); d > maxBriefHandoffGrowing || d < -maxBriefHandoffGrowing {
		t.Fatalf("the briefs differ by %d bytes, over %d", d, maxBriefHandoffGrowing)
	}
	for _, b := range []string{small, big} {
		if !strings.Contains(b, coordinatorHandoffHead+header+"\n\n## Coordinator notes\n\n") ||
			!strings.Contains(b, "## Short\n\nOne line.") {
			t.Errorf("the header or the short section is not whole:\n%s", b)
		}
	}
	notes := paragraphs("Notes", 24<<10)
	newest := notes[strings.LastIndex(notes, "\n\n")+2:]
	for _, want := range []string{newest,
		"earlier paragraphs left out: read them in `docs/HANDOFF.md`, under Coordinator notes.)",
		"earlier paragraphs left out: read them in `docs/HANDOFF.md`, under Plan.)"} {
		if !strings.Contains(big, want) {
			t.Errorf("the 32 KiB handoff lacks %q:\n%s", want, big)
		}
	}
	if strings.Contains(small, "left out") {
		t.Fatalf("the 1 KiB handoff was cut:\n%s", small)
	}
	if got, _ := os.ReadFile(handoffPath(e.home)); !strings.Contains(string(got), "Notes paragraph 1:") {
		t.Fatal("the coordinator's handoff in the home changed")
	}
}

// Very many sections: their headings alone would exceed the bound, so the
// last ones are counted in one line, and the part stays within it.
func TestCoordinatorHandoffManySections(t *testing.T) {
	var b strings.Builder
	b.WriteString("# Handoff\n\nThe header.")
	for i := range 300 {
		fmt.Fprintf(&b, "\n\n## Section %d\n\n%s", i, paragraphs(fmt.Sprintf("S%d", i), 100))
	}
	got := coordinatorHandoffInBrief(b.String())
	if len(got) > len("# Handoff\n\nThe header.")+2+maxBriefHandoffGrowing ||
		!strings.HasPrefix(got, "# Handoff\n\nThe header.\n\n## Section 0\n\n") ||
		!strings.HasSuffix(got, "more sections left out: read them in `docs/HANDOFF.md`.)") {
		t.Fatalf("300 sections (%d bytes):\n%s", len(got), got)
	}
}

// Acceptance criterion 4: a missing, empty, oversized or unread handoff
// gives the brief a fixed sentence that says so, and the turn starts.
func TestHandoffSentences(t *testing.T) {
	e := newLoopEnv(t)
	path := handoffPath(e.home)
	if got := e.loop.coordinatorHandoff(same, maxBriefBytes); got != coordinatorHandoffHead+handoffMissing {
		t.Errorf("missing: %q", got)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for content, want := range map[string]string{
		"":                                    handoffEmpty,
		"\n \n":                               handoffEmpty,
		strings.Repeat("x", maxHandoffRead+1): fmt.Sprintf(handoffOversize, maxHandoffRead>>10),
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := e.loop.coordinatorHandoff(same, maxBriefBytes); got != coordinatorHandoffHead+want {
			t.Errorf("%d bytes: %q", len(content), got)
		}
	}
	a := &memberAttempt{ID: "att-1", Task: TaskRef{TaskID: "task-1"}}
	if got := e.loop.briefMemory(briefInput{attempt: a}, maxBriefBytes, same); !strings.Contains(got, handoffUnread) {
		t.Errorf("a worker's unread handoff: %q", got)
	}
	in := briefInput{attempt: a, handoff: &handoffDoc{HasSection: true, Section: newSection(a)}}
	if got := e.loop.briefMemory(in, maxBriefBytes, same); !strings.Contains(got, sectionEmpty) {
		t.Errorf("a worker's empty section: %q", got)
	}
	if got := e.loop.briefMemory(briefInput{}, maxBriefBytes, same); got != "" {
		t.Errorf("a worker without an attempt: %q", got)
	}
}

// An entry is a top-level list item with its continuation lines, or a
// paragraph outside a list.
func TestHandoffEntries(t *testing.T) {
	body := "A paragraph\nover two lines.\n\n- an item\n  continued\n- another\n\n  still the other\n" +
		"\nA closing paragraph.\n1. numbered\n2) also"
	want := []string{"A paragraph\nover two lines.", "- an item\n  continued", "- another\n\n  still the other",
		"A closing paragraph.", "1. numbered", "2) also"}
	if got := handoffEntries(body); !slices.Equal(got, want) {
		t.Fatalf("entries:\n%q\nwant\n%q", got, want)
	}
}

// A blank line of white space, a CR of a CRLF file included, separates
// like an empty one: the coordinator's header stays its first paragraph,
// and a worker's part that holds only white space is empty.
func TestHandoffBlankLines(t *testing.T) {
	notes := paragraphs("N", 8<<10)
	for name, doc := range map[string]string{
		"CRLF":     strings.ReplaceAll("Header line.\n\n"+notes, "\n", "\r\n"),
		"spaces":   "Header line.\n   \n" + strings.ReplaceAll(notes, "\n\n", "\n \t\n"),
		"one note": "Header line.\n \n" + strings.Repeat("n", 8<<10),
	} {
		got := coordinatorHandoffInBrief(doc)
		head, rest, _ := strings.Cut(got, "\n\n")
		if strings.TrimSpace(head) != "Header line." {
			t.Errorf("%s: header %q", name, head)
		}
		if len(rest) > maxBriefHandoffGrowing || !strings.Contains(rest, "left out") {
			t.Errorf("%s: %d bytes after the header, cut=%v", name, len(rest), strings.Contains(rest, "left out"))
		}
	}
	section := "## CURRENT ATTEMPT att-1\r\n\r\n### Done\r\n \t\r\n\r\n### Next\r\n   \r\n"
	if got := workerSectionInBrief(section); !strings.HasSuffix(got, strings.TrimSuffix(sectionEmpty, "\n")) {
		t.Errorf("a white-space worker section: %q", got)
	}
}

// The newest entries are carried whole while they fit with the count line
// they need; only when not even the newest fits is its start cut.
func TestHandoffNewestWhole(t *testing.T) {
	newest := "Z" + strings.Repeat("z", 3999)
	got := coordinatorHandoffInBrief("# H\n\n## Notes\n\n" + strings.Repeat("o", 1<<10) + "\n\n" + newest)
	if !strings.Contains(got, "\n\n"+newest+"\n\n(1 earlier paragraphs left out:") {
		t.Errorf("the newest entry, which fits, was not carried whole:\n%.300s", got)
	}
	// At the edge: the heading, the newest, the count line and the joiners
	// take the share to its last byte, and one byte more cuts it.
	for n, whole := range map[int]bool{4005: true, 4006: false} {
		newest := "Z" + strings.Repeat("z", n-1)
		got := coordinatorHandoffInBrief("# H\n\n## Notes\n\n" + strings.Repeat("o", 1<<10) + "\n\n" + newest)
		if strings.Contains(got, "\n\n"+newest+"\n\n") != whole {
			t.Errorf("a newest entry of %d bytes: whole=%v, want %v", n, !whole, whole)
		}
		if !whole && (!strings.Contains(got, "and the start of the newest") || strings.Contains(got, "more sections left out")) {
			t.Errorf("a newest entry of %d bytes is not cut at its start:\n%.300s", n, got)
		}
	}
	huge := "Y" + strings.Repeat("y", 8<<10)
	got = coordinatorHandoffInBrief("# H\n\n## Notes\n\n" + huge)
	if !strings.Contains(got, "…") || !strings.Contains(got, "and the start of the newest") {
		t.Errorf("an entry over the bound was not cut at its start:\n%.300s", got)
	}
}

// A handoff saved with CRLF line ends gives the brief an LF one gives,
// through the real paths: the worker's section as parseHandoff reads it,
// the coordinator's file as the turn reads it. The worker's mark line stays
// its whole first line.
func TestHandoffCRLF(t *testing.T) {
	crlf := func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }
	a := &memberAttempt{ID: "att-1", Task: TaskRef{TaskID: "task-1"}}
	mark := sectionMarkLine(a)
	for name, section := range map[string]string{
		"fresh":      newSection(a),
		"8 KiB note": mark + "\n\n" + strings.Repeat("p", 8<<10) + "\n\n### Done\n\n### Decisions\n\n### Next\n\n### Open questions",
		"filled":     mark + "\n\n### Done\n\n" + fill("D", 8<<10) + "\n\n### Decisions\n\n- kept\n\n### Next\n\n- go on\n\n### Open questions",
		"text last":  mark + "\n\n### Done\n\n- a step\n\n### Next\n\n- the last line is text, not a heading",
	} {
		doc := handoffDoc{Header: "# Handoff\n", HasSection: true, Section: section}.render()
		want := workerSectionInBrief(parseHandoff(doc).Section)
		got := workerSectionInBrief(parseHandoff(crlf(doc)).Section)
		if got != want {
			t.Errorf("%s: CRLF gives\n%.300q\nLF gives\n%.300q", name, got, want)
		}
		if first, _, _ := strings.Cut(got, "\n"); first != mark {
			t.Errorf("%s: first line %.80q", name, first)
		}
		if empty := strings.Contains(got, strings.TrimSuffix(sectionEmpty, "\n")); empty != (name == "fresh") {
			t.Errorf("%s: empty sentence %v", name, empty)
		}
	}
	e := newLoopEnv(t)
	path := handoffPath(e.home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, doc := range map[string]string{
		"sections":   "# Coordinator\n\nHeader paragraph.\n\n## Notes\n\n" + paragraphs("N", 8<<10) + "\n\n## Log\n\n" + fill("L", 2<<10) + "\n",
		"no heading": "Header paragraph.\n\n" + paragraphs("N", 8<<10) + "\n",
	} {
		var out [2]string
		for i, text := range []string{doc, crlf(doc)} {
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			out[i] = e.loop.coordinatorHandoff(same, maxBriefBytes)
		}
		if out[0] != out[1] {
			t.Errorf("%s: CRLF gives\n%.300q\nLF gives\n%.300q", name, out[1], out[0])
		}
	}
}
