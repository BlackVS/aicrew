package mergerule

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/forge/fakeforge"
)

const (
	head = "89abcdef0123456789abcdef0123456789abcdef"
	list = "# sensitive\n\ninternal/store/\ninstall*.sh\ninternal/server/routes.txt\n" +
		"release CHANGELOG.md ^## \\[[0-9]+\\.[0-9]+\\.[0-9]+\\]\n"
	changelog = "# Changelog\n\n## [Unreleased]\n\n- a change\n\n## [0.18.0] - 2026-12-01\n\n- old\n"
)

// fakeReader is a forge for the decision: the pull request's files, and the
// repository's files by ref.
type fakeReader struct {
	files    forge.PullFiles
	filesErr error
	at       map[string]map[string]string
	atErr    map[string]error
	// kinds states a path at a ref ("ref:path") as another kind than a
	// regular file.
	kinds map[string]string
}

func (f *fakeReader) PullFiles(context.Context, int64) (forge.PullFiles, error) {
	return f.files, f.filesErr
}

func (f *fakeReader) FileAt(_ context.Context, ref, file string, limit int64) ([]byte, string, error) {
	if err := f.atErr[ref+":"+file]; err != nil {
		return nil, "", err
	}
	if k, ok := f.kinds[ref+":"+file]; ok {
		return nil, k, nil
	}
	s, ok := f.at[ref][file]
	switch {
	case !ok:
		return nil, forge.PathMissing, nil
	case int64(len(s)) > limit:
		return nil, "", errors.New("too long")
	}
	return []byte(s), forge.PathFile, nil
}

func reader(files ...forge.ChangedFile) *fakeReader {
	return &fakeReader{
		files: forge.PullFiles{Head: head, Base: "main", Files: files, Complete: true},
		at: map[string]map[string]string{
			"main": {ListFile: list, "CHANGELOG.md": changelog},
			head:   {"CHANGELOG.md": changelog},
		},
		atErr: map[string]error{},
		kinds: map[string]string{},
	}
}

func mod(p string) forge.ChangedFile { return forge.ChangedFile{Path: p, Status: forge.FileModified} }

// One row of the decision per case: ordinary only when everything was read
// and nothing is on the list or adds a release heading.
func TestDecide(t *testing.T) {
	withHeading := strings.Replace(changelog, "## [Unreleased]\n\n- a change\n",
		"## [Unreleased]\n\n## [0.19.0] - 2026-12-09\n\n- a change\n", 1)
	movedHeading := "# Changelog\n\n## [0.18.0] - 2026-12-01\n\n- old\n\n## [Unreleased]\n"
	rows := []struct {
		name    string
		r       func() *fakeReader
		surface string
		reason  string
	}{
		{"ordinary: no path on the list", func() *fakeReader {
			return reader(mod("internal/agent/x.go"), mod("docs/A.md"))
		}, Ordinary, ""},
		{"ordinary: the release file changed without a heading", func() *fakeReader {
			r := reader(mod("CHANGELOG.md"))
			r.at[head]["CHANGELOG.md"] = changelog + "- another\n"
			return r
		}, Ordinary, ""},
		{"ordinary: a heading moved, none added", func() *fakeReader {
			r := reader(mod("CHANGELOG.md"))
			r.at[head]["CHANGELOG.md"] = movedHeading
			return r
		}, Ordinary, ""},
		{"ordinary: the release file removed", func() *fakeReader {
			r := reader(forge.ChangedFile{Path: "CHANGELOG.md", Status: forge.FileRemoved})
			delete(r.at[head], "CHANGELOG.md")
			return r
		}, Ordinary, ""},
		{"the files could not be read", func() *fakeReader {
			r := reader()
			r.filesErr = forge.ErrHeadMoved
			return r
		}, Sensitive, "the changed files could not be read"},
		{"the files are not complete", func() *fakeReader {
			r := reader(mod("docs/A.md"))
			r.files.Complete = false
			return r
		}, Sensitive, "not complete"},
		{"no changed file", func() *fakeReader { return reader() }, Sensitive, "no changed file"},
		{"no base", func() *fakeReader {
			r := reader(mod("docs/A.md"))
			r.files.Base = ""
			return r
		}, Sensitive, "no base branch"},
		{"the list could not be read", func() *fakeReader {
			r := reader(mod("docs/A.md"))
			r.atErr["main:"+ListFile] = forge.ErrUnreachable
			return r
		}, Sensitive, "could not be read at main"},
		{"no list", func() *fakeReader {
			r := reader(mod("docs/A.md"))
			delete(r.at["main"], ListFile)
			return r
		}, Sensitive, "main declares no " + ListFile},
		{"the list is a link", func() *fakeReader {
			r := reader(mod("docs/A.md"))
			r.kinds["main:"+ListFile] = forge.PathLink
			return r
		}, Sensitive, "is a symbolic link"},
		{"the list is a submodule", func() *fakeReader {
			r := reader(mod("docs/A.md"))
			r.kinds["main:"+ListFile] = forge.PathSubmodule
			return r
		}, Sensitive, "is a submodule"},
		{"the list is a directory", func() *fakeReader {
			r := reader(mod("docs/A.md"))
			r.kinds["main:"+ListFile] = forge.PathDir
			return r
		}, Sensitive, "is a directory"},
		{"the list's type is not stated", func() *fakeReader {
			r := reader(mod("docs/A.md"))
			r.kinds["main:"+ListFile] = forge.PathOther
			return r
		}, Sensitive, "of a type the forge did not state"},
		{"the list is read from the base, not the head", func() *fakeReader {
			r := reader(mod("internal/store/schema.go"))
			r.at[head][ListFile] = "docs/\nrelease CHANGELOG.md ^## \n"
			return r
		}, Sensitive, "internal/store/schema.go"},
		{"an invalid list line", func() *fakeReader {
			r := reader(mod("docs/A.md"))
			r.at["main"][ListFile] = list + "internal/st?re/\n"
			return r
		}, Sensitive, "line 7"},
		{"an invalid changed path", func() *fakeReader {
			return reader(mod("docs/A.md"), mod("internal\\store\\x.go"))
		}, Sensitive, "a changed path could not be read"},
		{"the list itself", func() *fakeReader { return reader(mod(ListFile)) }, Sensitive, "edits " + ListFile},
		{"the list itself in another case", func() *fakeReader {
			return reader(mod(".AICREW/Sensitive-Paths"))
		}, Sensitive, "edits " + ListFile},
		{"a path on the list", func() *fakeReader {
			return reader(mod("docs/A.md"), mod("internal/store/migrate.go"))
		}, Sensitive, "sensitive paths: internal/store/migrate.go"},
		{"a rename out of the list", func() *fakeReader {
			return reader(forge.ChangedFile{Path: "docs/old.sql", PreviousPath: "internal/store/schema.sql", Status: forge.FileRenamed})
		}, Sensitive, "internal/store/schema.sql"},
		{"a rename into the list", func() *fakeReader {
			return reader(forge.ChangedFile{Path: "internal/store/x.go", PreviousPath: "docs/x.go", Status: forge.FileRenamed})
		}, Sensitive, "internal/store/x.go"},
		{"a status the decision does not read", func() *fakeReader {
			return reader(mod("docs/A.md"), forge.ChangedFile{Path: "docs/B.md", Status: forge.FileOther})
		}, Sensitive, "a status the decision does not read"},
		{"a rename without its old path", func() *fakeReader {
			return reader(forge.ChangedFile{Path: "docs/B.md", Status: forge.FileRenamed})
		}, Sensitive, "as renamed without the path it had"},
		{"a copy without its old path", func() *fakeReader {
			return reader(forge.ChangedFile{Path: "docs/B.md", Status: forge.FileCopied})
		}, Sensitive, "as copied without the path it had"},
		{"more paths than a reason names", func() *fakeReader {
			var fs []forge.ChangedFile
			for i := range 7 {
				fs = append(fs, mod(fmt.Sprintf("internal/store/f%d.go", i)))
			}
			return reader(fs...)
		}, Sensitive, "and 2 more"},
		{"a release heading added", func() *fakeReader {
			r := reader(mod("CHANGELOG.md"))
			r.at[head]["CHANGELOG.md"] = withHeading
			return r
		}, Release, "## [0.19.0] - 2026-12-09"},
		{"a release file added with a heading", func() *fakeReader {
			r := reader(forge.ChangedFile{Path: "CHANGELOG.md", Status: forge.FileAdded})
			delete(r.at["main"], "CHANGELOG.md")
			r.at[head]["CHANGELOG.md"] = withHeading
			return r
		}, Release, "adds a release heading"},
		{"the release file renamed", func() *fakeReader {
			return reader(forge.ChangedFile{Path: "docs/CHANGELOG.md", PreviousPath: "CHANGELOG.md", Status: forge.FileRenamed})
		}, Release, "renamed or copied"},
		{"the release file in another case", func() *fakeReader { return reader(mod("changelog.md")) }, Release, "another case"},
		{"the release file with a status the decision does not read", func() *fakeReader {
			return reader(forge.ChangedFile{Path: "CHANGELOG.md", Status: forge.FileOther})
		}, Sensitive, "a status the decision does not read"},
		{"the release file unreadable at the base", func() *fakeReader {
			r := reader(mod("CHANGELOG.md"))
			r.atErr["main:CHANGELOG.md"] = forge.ErrUnreachable
			return r
		}, Release, "could not be read at main"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			d := Decide(context.Background(), row.r(), 1)
			if d.Surface != row.surface || !strings.Contains(d.Reason, row.reason) {
				t.Errorf("got %s %q, want %s with %q", d.Surface, d.Reason, row.surface, row.reason)
			}
			if d.Surface == Ordinary && (d.Head != head || d.Reason != "") {
				t.Errorf("an ordinary decision: %+v", d)
			}
		})
	}
}

// The release file's whole table: each status by the kind on each side.
// Only added (missing, file), removed (file, missing) and modified (file,
// file) are not a release; a side that could not be read is one too.
func TestReleaseTable(t *testing.T) {
	kinds := []string{forge.PathFile, forge.PathMissing, forge.PathLink, forge.PathSubmodule, forge.PathDir, forge.PathOther}
	ordinary := map[[3]string]bool{
		{forge.FileAdded, forge.PathMissing, forge.PathFile}:   true,
		{forge.FileRemoved, forge.PathFile, forge.PathMissing}: true,
		{forge.FileModified, forge.PathFile, forge.PathFile}:   true,
	}
	set := func(r *fakeReader, ref, kind string) {
		delete(r.at[ref], "CHANGELOG.md")
		switch kind {
		case forge.PathFile:
			r.at[ref]["CHANGELOG.md"] = "# Changelog\n"
		case forge.PathMissing:
		default:
			r.kinds[ref+":CHANGELOG.md"] = kind
		}
	}
	cells := 0
	for _, status := range []string{forge.FileAdded, forge.FileRemoved, forge.FileModified} {
		for _, bk := range kinds {
			for _, hk := range kinds {
				r := reader(forge.ChangedFile{Path: "CHANGELOG.md", Status: status})
				set(r, "main", bk)
				set(r, head, hk)
				d := Decide(context.Background(), r, 1)
				want := Release
				if ordinary[[3]string{status, bk, hk}] {
					want = Ordinary
				}
				if d.Surface != want {
					t.Errorf("%s with %s at the base and %s at the head: %s %q, want %s", status, bk, hk, d.Surface, d.Reason, want)
				}
				cells++
			}
		}
		for _, ref := range []string{"main", head} {
			// The other side as the status needs it, so only the error is wrong.
			r := reader(forge.ChangedFile{Path: "CHANGELOG.md", Status: status})
			set(r, "main", releaseKinds[status][0])
			set(r, head, releaseKinds[status][1])
			r.atErr[ref+":CHANGELOG.md"] = forge.ErrUnreachable
			if d := Decide(context.Background(), r, 1); d.Surface != Release || !strings.Contains(d.Reason, "could not be read at "+ref) {
				t.Errorf("%s unreadable at %s: %s %q", status, ref, d.Surface, d.Reason)
			}
		}
	}
	if cells != 108 {
		t.Errorf("%d cells, want 108", cells)
	}
	// The returned case: the file removed and a directory of its name added.
	r := reader(forge.ChangedFile{Path: "CHANGELOG.md", Status: forge.FileRemoved})
	set(r, head, forge.PathDir)
	if d := Decide(context.Background(), r, 1); d.Surface != Release || !strings.Contains(d.Reason, "is removed, but at "+head+" it is a directory") {
		t.Errorf("a file replaced by a directory: %s %q", d.Surface, d.Reason)
	}
}

// The shapes of a list line: what it matches, and what makes the list
// unreadable.
func TestListLines(t *testing.T) {
	l, err := ParseList([]byte("\xef\xbb\xbf  # a comment\r\n\r\ninternal/store/\r\ninternal/server/routes.txt\n" +
		"cmd/aicrew-agent/install*\nscripts\nrelease CHANGELOG.md ^## \\[\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		on   bool
	}{
		{"internal/store/schema.go", true},
		{"internal/store", true},               // a file where the directory is
		{"internal/store/sub/deep/x.go", true}, // everything below
		{"INTERNAL/Store/x.go", true},          // another case
		{"internal/storex/x.go", false},
		{"internal/store.go", false},
		{"internal/server/routes.txt", true},
		{"internal/server/routes.txt.orig", false},
		{"internal/server/routes.go", false},
		{"cmd/aicrew-agent/install.go", true},
		{"cmd/aicrew-agent/installer/x.go", true},
		{"cmd/aicrew-agent/join.go", false},
		{"scripts", true},
		{"scripts/a.sh", true},
		{"docs/scripts/a.sh", false}, // a line is anchored at the root
		{"CHANGELOG.md", false},
	} {
		if got := l.Match(tc.path); got != tc.on {
			t.Errorf("%s: on the list %v, want %v", tc.path, got, tc.on)
		}
	}
	tail := "\nrelease CHANGELOG.md ^## \n"
	for _, bad := range []string{
		"/internal/store/", "internal//store", "internal/../store", "./internal", "internal/.", "internal\\store",
		"internal/st?re", "internal/[a-z]*", "**/store", "internal/**", "in ternal/x", "internal/store./",
		"internal/{a,b}", "internal/ünï", "/", "//", "internal/x # note",
	} {
		if _, err := ParseList([]byte(bad + tail)); err == nil {
			t.Errorf("%q was read as a line", bad)
		}
	}
	for name, text := range map[string]string{
		"no release line":            "internal/\n",
		"two release lines":          "internal/" + tail + tail,
		"a release line without one": "internal/\nrelease CHANGELOG.md\n",
		"a release regex invalid":    "internal/\nrelease CHANGELOG.md ^## [\n",
		"a release file invalid":     "internal/\nrelease ../CHANGELOG.md ^## \n",
		"no path line":               "# only\n" + tail,
		"not UTF-8":                  "internal/\xff\n" + tail,
		"too long":                   strings.Repeat("internal/\n", maxList/10+1) + tail,
	} {
		if _, err := ParseList([]byte(text)); err == nil {
			t.Errorf("%s: the list was read", name)
		}
	}
}

// The shapes of a changed path the decision refuses to read as ordinary.
func TestValidPath(t *testing.T) {
	for _, ok := range []string{"internal/store/x.go", ".github/workflows/ci.yml", "a/b@c+d-e_f.g", "Makefile"} {
		if err := ValidPath(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "/internal/x.go", "internal/../x.go", "../x.go", "./x.go", "internal//x.go", "internal/x.go/",
		"internal\\x.go", "internal/x .go", "internal/x\x00.go", "internal/x\n.go", "internal./x.go",
		"internal/x.go.", "internal/\u212Aey.go", "internal/\ufffd.go", "internal/ä.go",
		strings.Repeat("a/", maxPath/2) + "b", strings.Repeat("a", maxSegment+1),
	} {
		if err := ValidPath(bad); err == nil {
			t.Errorf("%q was read as a path", bad)
		}
	}
}

// Through the forge client: the decision reads a fake forge's pull request,
// list and release file in each dialect.
func TestDecideThroughForge(t *testing.T) {
	ctx := context.Background()
	for _, k := range []forge.Kind{forge.GitHub, forge.Gitea, forge.GitLab} {
		t.Run(string(k), func(t *testing.T) {
			f := fakeforge.New(t, string(k))
			c := &forge.Client{HTTP: f.Client}
			if _, err := c.OpenPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo,
				forge.NewPull{Title: "x", Head: "feat/x", Base: "main"}); err != nil {
				t.Fatal(err)
			}
			f.SetFile("main", ListFile, list)
			f.SetFile("main", "CHANGELOG.md", changelog)
			f.SetFile(fakeforge.HeadCommit, "CHANGELOG.md", changelog+"- more\n")
			r := ForgeReader{Client: c, Host: f.Host, Kind: k, Token: fakeforge.Token, Path: fakeforge.Repo}
			f.SetPull(1, func(p *fakeforge.Pull) {
				p.Files = []fakeforge.File{{Path: "docs/A.md", Status: "modified"}, {Path: "CHANGELOG.md", Status: "modified"}}
			})
			if d := Decide(ctx, r, 1); d.Surface != Ordinary || d.Head != fakeforge.HeadCommit || d.Base != "main" {
				t.Errorf("ordinary: %+v", d)
			}
			f.SetPull(1, func(p *fakeforge.Pull) {
				p.Files = append(p.Files, fakeforge.File{Path: "docs/y.sql", Previous: "internal/store/y.sql", Status: "renamed"})
			})
			if d := Decide(ctx, r, 1); d.Surface != Sensitive || !strings.Contains(d.Reason, "internal/store/y.sql") {
				t.Errorf("a rename out of the list: %+v", d)
			}
			// The list a link to a file the change edits: never followed.
			f.SetPull(1, func(p *fakeforge.Pull) { p.Files = []fakeforge.File{{Path: "docs/policy", Status: "modified"}} })
			f.SetEntry("main", ListFile, fakeforge.ModeLink, "../docs/policy")
			f.SetFile("main", "docs/policy", list)
			if d := Decide(ctx, r, 1); d.Surface != Sensitive || !strings.Contains(d.Reason, "is a symbolic link") {
				t.Errorf("a linked list: %+v", d)
			}
		})
	}
}

// This repository's own list is valid and covers its sensitive surfaces
// (AGENTS.md, "Delivery"), and leaves the ordinary ones.
func TestRepositoryList(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(ListFile)))
	if err != nil {
		t.Fatal(err)
	}
	l, err := ParseList(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		"internal/agent/guard.go", "install-aicrewd.sh", "boot.ps1", "internal/server/routes.txt",
		"internal/store/migrate.go", "internal/forge/merge.go", "internal/mergerule/mergerule.go",
		"internal/agent/delivery.go", ".github/workflows/ci.yml", "cmd/aicrewd/main.go",
		".agents/skills/custom-codereview-guide/SKILL.md", "AGENTS.md", "CLAUDE.md", ".aicrew/other", "go.mod", "go.sum",
		"scripts/ci-gate.sh", "LICENSE", ".mcp.json", ".gitattributes", "internal/privatefile/check_other.go",
		"internal/managedfiles/x.go", "internal/automation/automation.go", "defaults/automations/gates-green.star",
		"internal/agent/forgecred.go", "internal/agent/redact.go", "internal/agent/stepserver.go",
		"internal/agent/turnclaude.go", "internal/agent/homeaimem.go", "internal/agent/launch_linux.go",
		"cmd/aicrew/secretout.go", "internal/agent/forgepr.go", "internal/agent/clone.go", "cmd/aicrew-agent/forge.go",
	} {
		if !l.Match(p) {
			t.Errorf("%s is not on the list", p)
		}
	}
	for _, p := range []string{"internal/agent/dispatch.go", "internal/version/version.go", "docs/DEVELOPMENT.md",
		"README.md", "CHANGELOG.md", "e2e/pilotsim/cycle_test.py", "cmd/aicrew/merges.go"} {
		if l.Match(p) {
			t.Errorf("%s is on the list", p)
		}
	}
	if l.ReleaseFile != "CHANGELOG.md" || !l.Release.MatchString("## [0.11.9] - 2026-12-08") || l.Release.MatchString("## [Unreleased]") {
		t.Errorf("the release line: %s %v", l.ReleaseFile, l.Release)
	}
}
