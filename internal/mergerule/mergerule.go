// Package mergerule decides the surface of a pull request for merge rule A
// (docs/MERGE-RULE.md): whether the product may merge it (ordinary), or a
// person must, because it changes a path the project declares sensitive or
// prepares a release. It reads only: the pull request's changed files at
// its head, the project's declared list at the base branch, and the release
// file at both. Every answer that is not ordinary carries its reason, and
// anything it could not read is not ordinary. Nothing in the product
// merges on its answer yet.
package mergerule

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/BlackVS/aicrew/internal/forge"
)

// ListFile is the project's declared list, read from the base branch.
const ListFile = ".aicrew/sensitive-paths"

// The surfaces.
const (
	// Ordinary is a change the product may merge: every changed path was
	// read, none is on the list, and it adds no release heading.
	Ordinary = "ordinary"
	// Sensitive is a change a person merges: a path on the list, the list
	// itself, or anything that could not be read.
	Sensitive = "sensitive"
	// Release is a release preparation: a person merges it.
	Release = "release"
)

// Bounds on what is read.
const (
	maxList        = 64 << 10
	maxReleaseFile = 8 << 20
	maxPath        = 4096
	maxSegment     = 255
	// shownPaths is how many matched paths a reason names.
	shownPaths = 5
)

// Decision is the surface of a pull request at Head, the commit its files
// were read at, which is the only head a merge on this decision may name.
type Decision struct {
	Surface string   `json:"surface"`
	Reason  string   `json:"reason,omitempty"`
	Head    string   `json:"head,omitempty"`
	Base    string   `json:"base,omitempty"`
	Paths   []string `json:"paths,omitempty"`
}

// Reader is what the decision reads from the forge, for one repository.
type Reader interface {
	PullFiles(ctx context.Context, n int64) (forge.PullFiles, error)
	FileAt(ctx context.Context, ref, file string, limit int64) ([]byte, string, error)
}

// ForgeReader reads one repository through a forge client.
type ForgeReader struct {
	Client *forge.Client
	Host   string
	Kind   forge.Kind
	Token  string
	Path   string
}

func (f ForgeReader) PullFiles(ctx context.Context, n int64) (forge.PullFiles, error) {
	return f.Client.PullFiles(ctx, f.Host, f.Kind, f.Token, f.Path, n)
}

func (f ForgeReader) FileAt(ctx context.Context, ref, file string, limit int64) ([]byte, string, error) {
	return f.Client.FileAt(ctx, f.Host, f.Kind, f.Token, f.Path, ref, file, limit)
}

// Decide reads pull request n and returns its surface. Ordinary needs all
// of: the changed files read whole at one head; the list read from the base
// branch the pull request targets, as a regular file (never a link, a
// submodule or a directory), with every line valid; every changed
// file with a status the decision reads (a rename or copy with the path it
// had); every changed path (a rename's old path too) valid and on no line,
// and none the list itself; and the release file, when changed, read on
// both sides with no release heading added.
func Decide(ctx context.Context, r Reader, n int64) Decision {
	files, err := r.PullFiles(ctx, n)
	if err != nil {
		return Decision{Surface: Sensitive, Reason: "the changed files could not be read: " + err.Error()}
	}
	d := Decision{Head: files.Head, Base: files.Base}
	sensitive := func(format string, a ...any) Decision {
		d.Surface, d.Reason = Sensitive, fmt.Sprintf(format, a...)
		return d
	}
	if !files.Complete {
		return sensitive("the list of changed files is not complete")
	}
	if len(files.Files) == 0 {
		return sensitive("the forge lists no changed file")
	}
	if files.Base == "" {
		return sensitive("the pull request names no base branch")
	}
	raw, kind, err := r.FileAt(ctx, files.Base, ListFile, maxList)
	switch {
	case err != nil:
		return sensitive("%s could not be read at %s: %v", ListFile, files.Base, err)
	case kind == forge.PathMissing:
		return sensitive("%s declares no %s", files.Base, ListFile)
	case kind != forge.PathFile:
		return sensitive("%s at %s is %s, not a regular file", ListFile, files.Base, kindName(kind))
	}
	list, err := ParseList(raw)
	if err != nil {
		return sensitive("%s at %s could not be read: %v", ListFile, files.Base, err)
	}
	var matched []string
	var releaseFiles []forge.ChangedFile
	for _, f := range files.Files {
		switch {
		case f.Status == forge.FileOther:
			return sensitive("the forge names the change of %q with a status the decision does not read", bounded(f.Path))
		case (f.Status == forge.FileRenamed || f.Status == forge.FileCopied) && f.PreviousPath == "":
			return sensitive("the forge names %q as %s without the path it had", bounded(f.Path), f.Status)
		}
		for _, p := range changedPaths(f) {
			if err := ValidPath(p); err != nil {
				return sensitive("a changed path could not be read: %v", err)
			}
			if strings.EqualFold(p, ListFile) {
				return sensitive("the change edits %s", ListFile)
			}
			if list.Match(p) {
				matched = append(matched, p)
			}
			if strings.EqualFold(p, list.ReleaseFile) {
				releaseFiles = append(releaseFiles, f)
			}
		}
	}
	if len(matched) > 0 {
		d.Paths = matched
		shown := matched[:min(len(matched), shownPaths)]
		more := ""
		if len(matched) > len(shown) {
			more = fmt.Sprintf(" and %d more", len(matched)-len(shown))
		}
		return sensitive("the change touches sensitive paths: %s%s", strings.Join(shown, ", "), more)
	}
	if len(releaseFiles) > 0 {
		if reason := releaseReason(ctx, r, files, list, releaseFiles); reason != "" {
			d.Surface, d.Reason = Release, reason
			return d
		}
	}
	d.Surface = Ordinary
	return d
}

// changedPaths is a changed file's paths: its own and, for a rename or a
// copy, the one it had.
func changedPaths(f forge.ChangedFile) []string {
	if f.PreviousPath != "" && f.PreviousPath != f.Path {
		return []string{f.Path, f.PreviousPath}
	}
	return []string{f.Path}
}

// releaseReason is why a change of the release file prepares a release, or
// "" when it adds no release heading. A rename or copy of it, another
// file whose name differs from it only in case, and a side that could not
// be read are a release. The path is read on both sides whatever the
// status says, and only three pairs of kinds are not a release: added
// (missing at the base, a regular file at the head), removed (a regular
// file at the base, missing at the head) and modified (a regular file on
// both).
func releaseReason(ctx context.Context, r Reader, files forge.PullFiles, list List, changed []forge.ChangedFile) string {
	if len(changed) > 1 {
		return "more than one changed file is named like the release file " + list.ReleaseFile
	}
	f := changed[0]
	switch {
	case f.PreviousPath != "":
		return "the release file " + list.ReleaseFile + " is renamed or copied"
	case f.Path != list.ReleaseFile:
		return "a file named like the release file in another case changed: " + f.Path
	}
	// Decide has read every other status as sensitive; one it did not
	// would want no kind, and every pair would be a release.
	want := releaseKinds[f.Status]
	var text [2][]byte
	for i, ref := range [2]string{files.Base, files.Head} {
		b, kind, err := r.FileAt(ctx, ref, f.Path, maxReleaseFile)
		if reason := releaseSide(list.ReleaseFile, f.Status, ref, want[i], kind, err); reason != "" {
			return reason
		}
		text[i] = b
	}
	if added := addedHeadings(list.Release, text[0], text[1]); len(added) > 0 {
		return "the change adds a release heading to " + list.ReleaseFile + ": " + added[0]
	}
	return ""
}

// releaseKinds is, for each status of the release file, the kind it must
// have at the base and at the head for the change not to be a release.
var releaseKinds = map[string][2]string{
	forge.FileAdded:    {forge.PathMissing, forge.PathFile},
	forge.FileRemoved:  {forge.PathFile, forge.PathMissing},
	forge.FileModified: {forge.PathFile, forge.PathFile},
}

// releaseSide is why one side of the release file makes the change a
// release, or "" when that side has the kind the status needs.
func releaseSide(file, status, ref, want, kind string, err error) string {
	switch {
	case err != nil:
		return "the release file " + file + " could not be read at " + ref + ": " + err.Error()
	case kind == want:
		return ""
	case kind == forge.PathMissing:
		return "the release file " + file + " is missing at " + ref
	case want == forge.PathMissing:
		return "the release file " + file + " is " + status + ", but at " + ref + " it is " + kindName(kind)
	}
	return "the release file " + file + " at " + ref + " is " + kindName(kind) + ", not a regular file"
}

// kindName is a path's kind in a reason.
func kindName(kind string) string {
	switch kind {
	case forge.PathLink:
		return "a symbolic link (or below one)"
	case forge.PathSubmodule:
		return "a submodule (or below one)"
	case forge.PathDir:
		return "a directory"
	case forge.PathFile:
		return "a regular file"
	}
	return "an entry of a type the forge did not state"
}

// addedHeadings is the lines of head that match re and are not in base, as
// many times as head has more of them.
func addedHeadings(re *regexp.Regexp, base, head []byte) []string {
	count := map[string]int{}
	for _, l := range lines(base) {
		if re.MatchString(l) {
			count[l]++
		}
	}
	var added []string
	for _, l := range lines(head) {
		if !re.MatchString(l) {
			continue
		}
		if count[l] > 0 {
			count[l]--
			continue
		}
		added = append(added, l)
	}
	return added
}

func lines(b []byte) []string {
	out := strings.Split(string(b), "\n")
	for i, l := range out {
		out[i] = strings.TrimSuffix(l, "\r")
	}
	return out
}

// List is a parsed declared list.
type List struct {
	// patterns are the path lines, lowercased and split into segments.
	patterns [][]string
	// ReleaseFile and Release are the release line's file and heading.
	ReleaseFile string
	Release     *regexp.Regexp
}

// ParseList reads the declared list. Its format (docs/MERGE-RULE.md): UTF-8
// lines; blank lines and lines starting with "#" are skipped; one line
// "release FILE REGEX" names the release file and the heading a release
// adds to it; every other line is a path pattern. A line that is none of
// these, a second release line, no release line or no path line makes the
// whole list unreadable.
func ParseList(raw []byte) (List, error) {
	var l List
	if len(raw) > maxList {
		return List{}, fmt.Errorf("it is longer than %d bytes", maxList)
	}
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(raw) {
		return List{}, fmt.Errorf("it is not UTF-8")
	}
	for i, line := range strings.Split(string(raw), "\n") {
		n := i + 1
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "release "); ok {
			if l.Release != nil {
				return List{}, fmt.Errorf("line %d: a second release line", n)
			}
			file, expr, _ := strings.Cut(strings.TrimSpace(rest), " ")
			expr = strings.TrimSpace(expr)
			if err := ValidPath(file); err != nil || expr == "" {
				return List{}, fmt.Errorf("line %d: a release line is \"release FILE REGEX\"", n)
			}
			re, err := regexp.Compile(expr)
			if err != nil {
				return List{}, fmt.Errorf("line %d: the release heading is not a regular expression: %v", n, err)
			}
			l.ReleaseFile, l.Release = file, re
			continue
		}
		p, err := parsePattern(line)
		if err != nil {
			return List{}, fmt.Errorf("line %d: %v", n, err)
		}
		l.patterns = append(l.patterns, p)
	}
	if l.Release == nil {
		return List{}, fmt.Errorf("it has no release line")
	}
	if len(l.patterns) == 0 {
		return List{}, fmt.Errorf("it declares no path")
	}
	return l, nil
}

// parsePattern reads a path line: segments of the characters a valid path
// has, with "*" for any run of them inside one segment. One trailing "/"
// is allowed and changes nothing.
func parsePattern(line string) ([]string, error) {
	trimmed := strings.TrimSuffix(line, "/")
	if trimmed == "" || strings.HasPrefix(trimmed, "/") {
		return nil, fmt.Errorf("%q is not a path relative to the repository's root", line)
	}
	var segs []string
	for seg := range strings.SplitSeq(trimmed, "/") {
		if strings.Contains(seg, "**") {
			return nil, fmt.Errorf("%q: \"**\" is not a pattern here; a line covers everything below it", line)
		}
		if err := validSegment(strings.ReplaceAll(seg, "*", "x")); err != nil {
			return nil, fmt.Errorf("%q: %v", line, err)
		}
		segs = append(segs, strings.ToLower(seg))
	}
	return segs, nil
}

// Match reports whether path p is on the list: some line's segments match
// p's first segments, in any case. A line matches the file it names and,
// when it names a directory, everything below it.
func (l List) Match(p string) bool {
	segs := strings.Split(strings.ToLower(p), "/")
	for _, pt := range l.patterns {
		if len(segs) < len(pt) {
			continue
		}
		ok := true
		for i, s := range pt {
			if m, err := path.Match(s, segs[i]); err != nil || !m {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// ValidPath accepts a changed path the decision can compare: relative,
// "/"-separated segments of ASCII letters, digits and "._@+-", none of
// them "." or "..", none ending in "." (which some file systems drop),
// bounded in length. Any other path is not read as ordinary: a space, a
// backslash, a character outside ASCII, an empty segment.
func ValidPath(p string) error {
	if p == "" || len(p) > maxPath {
		return fmt.Errorf("%q: empty or longer than %d bytes", bounded(p), maxPath)
	}
	for seg := range strings.SplitSeq(p, "/") {
		if err := validSegment(seg); err != nil {
			return fmt.Errorf("%q: %v", bounded(p), err)
		}
	}
	return nil
}

func validSegment(seg string) error {
	switch {
	case seg == "":
		return fmt.Errorf("an empty segment")
	case seg == "." || seg == "..":
		return fmt.Errorf("a segment %q", seg)
	case len(seg) > maxSegment:
		return fmt.Errorf("a segment longer than %d bytes", maxSegment)
	case strings.HasSuffix(seg, "."):
		return fmt.Errorf("a segment ending in \".\"")
	}
	for _, c := range []byte(seg) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("._@+-", c) >= 0) {
			return fmt.Errorf("the character %q", rune(c))
		}
	}
	return nil
}

func bounded(s string) string {
	if len(s) > 120 {
		return s[:120] + "..."
	}
	return s
}
