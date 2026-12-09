package forge

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/forge/fakeforge"
)

var kinds = []Kind{GitHub, Gitea, GitLab}

func openTestPull(t *testing.T, k Kind) (*fakeforge.Forge, *Client) {
	t.Helper()
	f := fakeforge.New(t, string(k))
	c := &Client{HTTP: f.Client}
	if _, err := c.OpenPull(context.Background(), f.Host, k, fakeforge.Token, fakeforge.Repo,
		NewPull{Title: "Fix the parser", Head: "feat/parser", Base: "main"}); err != nil {
		t.Fatal(err)
	}
	return f, c
}

// Each dialect's merge sends squash and the head it was given, and the pull
// request comes back merged.
func TestMergePull(t *testing.T) {
	ctx := context.Background()
	for _, k := range kinds {
		t.Run(string(k), func(t *testing.T) {
			f, c := openTestPull(t, k)
			p, err := c.MergePull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1, "main", fakeforge.HeadCommit)
			if err != nil || p.State != PullMerged || p.MergeCommit == "" {
				t.Fatalf("merge: %+v, %v", p, err)
			}
			// The author and the merger are read in each dialect, and are
			// two accounts.
			if p.Author != fakeforge.Author || p.MergedBy != fakeforge.Merger {
				t.Errorf("author %q, merged by %q", p.Author, p.MergedBy)
			}
			if got := f.Pull(1).Merged; len(got) != 1 || got[0] != "squash "+fakeforge.HeadCommit {
				t.Errorf("the forge merged %v", got)
			}
		})
	}
}

// A moved head merges nothing, whether the client sees it before the
// request or the forge refuses the request with 409; a pull request that
// is not open, an abbreviated head and a refusal for the pull request's
// state merge nothing either.
func TestMergePullRefusals(t *testing.T) {
	ctx := context.Background()
	moved := "0123456789abcdef0123456789abcdef01234567"
	for _, k := range kinds {
		t.Run(string(k), func(t *testing.T) {
			f, c := openTestPull(t, k)
			merge := func(head string) error {
				_, err := c.MergePull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1, "main", head)
				return err
			}
			// The client read the head before the request.
			f.SetPull(1, func(p *fakeforge.Pull) { p.HeadSHA = moved })
			if err := merge(fakeforge.HeadCommit); !errors.Is(err, ErrHeadMoved) {
				t.Errorf("a moved head: %v", err)
			}
			if slicesHas(f.Requests, "/merge") {
				t.Errorf("a merge request was sent for a moved head: %v", f.Requests)
			}
			// The pull request was retargeted after the approval: no request.
			f.SetPull(1, func(p *fakeforge.Pull) { p.HeadSHA, p.Base = "", "release" })
			if err := merge(fakeforge.HeadCommit); !errors.Is(err, ErrBaseChanged) {
				t.Errorf("a retargeted pull request: %v", err)
			}
			// No approved base, against a pull request whose base reads as
			// none: still no request.
			f.SetPull(1, func(p *fakeforge.Pull) { p.Base = "" })
			if _, err := c.MergePull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1, "", fakeforge.HeadCommit); err == nil {
				t.Error("a merge with no approved base")
			}
			if slicesHas(f.Requests, "/merge") {
				t.Errorf("a merge request was sent for another base: %v", f.Requests)
			}
			f.SetPull(1, func(p *fakeforge.Pull) { p.Base = "main" })
			// The head moves between the client's read and the request: the
			// forge's match-head condition refuses it.
			f.SetPull(1, func(p *fakeforge.Pull) { p.HeadSHA = "" })
			reads := 0
			racing := *f.Client
			racing.Transport = afterGet{base: f.Client.Transport, then: func() {
				if reads++; reads == 1 {
					f.SetPull(1, func(p *fakeforge.Pull) { p.HeadSHA = moved })
				}
			}}
			c2 := &Client{HTTP: &racing}
			if _, err := c2.MergePull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1, "main", fakeforge.HeadCommit); !errors.Is(err, ErrHeadMoved) {
				t.Errorf("a head moved during the merge: %v", err)
			}
			if !slicesHas(f.Requests, "/merge") {
				t.Errorf("the forge was not asked: %v", f.Requests)
			}
			if got := f.Pull(1); got.State != "" || len(got.Merged) != 0 {
				t.Errorf("a moved head was merged: %+v", got.Merged)
			}
			f.SetPull(1, func(p *fakeforge.Pull) { p.HeadSHA = "" })
			f.SetPull(1, func(p *fakeforge.Pull) { p.Conflict = true })
			if err := merge(fakeforge.HeadCommit); !errors.Is(err, ErrNotMergeable) {
				t.Errorf("a conflict: %v", err)
			}
			if err := merge(fakeforge.HeadCommit[:12]); err == nil || !strings.Contains(err.Error(), "full commit SHA") {
				t.Errorf("an abbreviated head: %v", err)
			}
			// The forge accepts the merge and the pull request reads open: the
			// call does not report it merged.
			f.SetPull(1, func(p *fakeforge.Pull) { p.Conflict, p.MergeLater = false, true })
			if p, err := c.MergePull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1, "main", fakeforge.HeadCommit); err == nil ||
				!strings.Contains(err.Error(), "reads as open") || p.State != PullOpen {
				t.Errorf("a merge answered and not done: %+v, %v", p, err)
			}
			f.SetPull(1, func(p *fakeforge.Pull) { p.MergeLater = false; p.State = "closed" })
			if err := merge(fakeforge.HeadCommit); !errors.Is(err, ErrNotOpen) {
				t.Errorf("a closed pull request: %v", err)
			}
			if got := f.Pull(1).Merged; len(got) != 0 {
				t.Errorf("the forge merged %v", got)
			}
		})
	}
}

// PullFiles reads every page, normalizes each dialect's statuses and keeps
// a rename's old path; a count the forge reports that the list does not
// reach and a count it does not report are never a complete list, and a
// head that moves, or a base branch changed to another branch, while the
// list is read is an error.
func TestPullFiles(t *testing.T) {
	ctx := context.Background()
	for _, k := range kinds {
		t.Run(string(k), func(t *testing.T) {
			f, c := openTestPull(t, k)
			var files []fakeforge.File
			for i := range 230 {
				files = append(files, fakeforge.File{Path: fmt.Sprintf("docs/f%03d.md", i), Status: "modified"})
			}
			files = append(files,
				fakeforge.File{Path: "internal/new.go", Status: "added"},
				fakeforge.File{Path: "internal/gone.go", Status: "removed"},
				fakeforge.File{Path: "docs/moved.md", Previous: "internal/store/schema.sql", Status: "renamed"})
			f.SetPull(1, func(p *fakeforge.Pull) { p.Files = files })
			read := func() (PullFiles, error) {
				return c.PullFiles(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1)
			}
			got, err := read()
			if err != nil || !got.Complete || got.Head != fakeforge.HeadCommit || len(got.Files) != len(files) {
				t.Fatalf("files: complete %v, head %s, %d files, %v", got.Complete, got.Head, len(got.Files), err)
			}
			// The whole returned set is the seeded one: a missing, doubled or
			// changed row fails.
			want := map[ChangedFile]int{}
			for _, fl := range files {
				status := map[string]string{"added": FileAdded, "removed": FileRemoved, "renamed": FileRenamed,
					"modified": FileModified}[fl.Status]
				want[ChangedFile{Path: fl.Path, PreviousPath: fl.Previous, Status: status}]++
			}
			for _, cf := range got.Files {
				if want[cf] == 0 {
					t.Errorf("a file not seeded, or more than once: %+v", cf)
				}
				want[cf]--
			}
			for cf, n := range want {
				if n != 0 {
					t.Errorf("a seeded file not returned: %+v", cf)
				}
			}
			more := len(files) + 1
			f.SetPull(1, func(p *fakeforge.Pull) { p.FileCount = &more })
			if got, err := read(); err != nil || got.Complete {
				t.Errorf("a count the list does not reach: complete %v, %v", got.Complete, err)
			}
			none := -1
			f.SetPull(1, func(p *fakeforge.Pull) { p.FileCount = &none })
			if got, err := read(); err != nil || got.Complete {
				t.Errorf("no count: complete %v, %v", got.Complete, err)
			}
			f.SetPull(1, func(p *fakeforge.Pull) {
				p.FileCount = nil
				p.OnFiles = func(p *fakeforge.Pull) { p.HeadSHA = "0123456789abcdef0123456789abcdef01234567" }
			})
			if _, err := read(); !errors.Is(err, ErrHeadMoved) {
				t.Errorf("a head moved during the read: %v", err)
			}
			f.SetPull(1, func(p *fakeforge.Pull) {
				p.HeadSHA = ""
				p.OnFiles = func(p *fakeforge.Pull) { p.Base = "release" }
			})
			if _, err := read(); err == nil || !strings.Contains(err.Error(), "base branch changed from main to release") {
				t.Errorf("a base branch changed to another during the read: %v", err)
			}
		})
	}
}

// GitLab's "N+" count, written when it stopped counting, is never a
// complete list.
func TestPullFilesGitLabOverflow(t *testing.T) {
	w := wirePull{}
	for _, tc := range []struct {
		count string
		ok    bool
	}{{"3", true}, {"1000+", false}, {"", false}, {"-1", false}} {
		v := tc.count
		w.ChangesCount = &v
		if _, ok := w.fileCount(GitLab); ok != tc.ok {
			t.Errorf("changes_count %q: %v", tc.count, ok)
		}
	}
	w.ChangesCount = nil
	if _, ok := w.fileCount(GitLab); ok {
		t.Error("no changes_count is a count")
	}
}

// FileAt walks the tree in each dialect: a regular file is read by its
// blob, a link (at the path or on the way to it), a submodule, a directory
// and a type the forge does not state are named and never read, a path
// with no entry is missing, and an unknown ref, a cut listing, a file over
// the bound and a bound that is not between 1 and the maximum are errors.
func TestFileAt(t *testing.T) {
	ctx := context.Background()
	for _, k := range kinds {
		t.Run(string(k), func(t *testing.T) {
			f, c := openTestPull(t, k)
			f.SetFile("main", ".aicrew/sensitive-paths", "internal/store/\n")
			f.SetFile("main", "CHANGELOG.md", "# Changelog\n")
			f.SetEntry("main", "docs/policy-link", fakeforge.ModeLink, "../.aicrew/sensitive-paths")
			f.SetEntry("main", "vendor/lib", fakeforge.ModeSubmodule, "")
			f.SetEntry("main", "docs/odd", "100664", "x")
			f.SetEntry(fakeforge.HeadCommit, ".aicrew", fakeforge.ModeLink, "docs")
			f.SetFile(fakeforge.HeadCommit, "docs/a.md", "x")
			at := func(ref, file string, limit int64) ([]byte, string, error) {
				return c.FileAt(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, ref, file, limit)
			}
			if b, kind, err := at("main", ".aicrew/sensitive-paths", 100); err != nil || kind != PathFile || string(b) != "internal/store/\n" {
				t.Errorf("the list: %q %s %v", b, kind, err)
			}
			if b, kind, err := at("main", "CHANGELOG.md", 100); err != nil || kind != PathFile || string(b) != "# Changelog\n" {
				t.Errorf("a file at the root: %q %s %v", b, kind, err)
			}
			for _, tc := range []struct{ ref, file, kind string }{
				{"main", "docs/policy-link", PathLink},
				{fakeforge.HeadCommit, ".aicrew/sensitive-paths", PathLink}, // below a link
				{"main", "vendor/lib", PathSubmodule},
				{"main", "vendor/lib/x.go", PathSubmodule}, // below a submodule
				{"main", ".aicrew", PathDir},
				{"main", "docs/odd", PathOther},
				{"main", "docs/none.md", PathMissing},
				{"main", "CHANGELOG.md/x", PathMissing}, // below a file
			} {
				if b, kind, err := at(tc.ref, tc.file, 100); err != nil || kind != tc.kind || b != nil {
					t.Errorf("%s at %s: %q %s %v, want %s", tc.file, tc.ref, b, kind, err, tc.kind)
				}
			}
			before := len(f.Requests)
			at("main", "docs/policy-link", 100)
			for _, r := range f.Requests[before:] {
				if strings.Contains(r, "blobs") {
					t.Errorf("a link's text was read: %s", r)
				}
			}
			if _, _, err := at("no-such-ref", "CHANGELOG.md", 100); err == nil {
				t.Error("an unknown ref read as a path")
			}
			if _, _, err := at("main", ".aicrew/sensitive-paths", 4); err == nil {
				t.Error("a file over the bound was read")
			}
			for _, limit := range []int64{0, -1, math.MaxInt64} {
				if _, _, err := at("main", "CHANGELOG.md", limit); err == nil {
					t.Errorf("the bound %d was taken", limit)
				}
			}
			if k == GitHub {
				f.TreeTruncated = true
				if _, _, err := at("main", "CHANGELOG.md", 100); err == nil {
					t.Error("a cut listing was read whole")
				}
			}
		})
	}
}

// afterGet runs then after each GET the forge answered.
type afterGet struct {
	base http.RoundTripper
	then func()
}

func (a afterGet) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := a.base.RoundTrip(r)
	if err == nil && r.Method == http.MethodGet {
		a.then()
	}
	return resp, err
}

func slicesHas(reqs []string, suffix string) bool {
	for _, r := range reqs {
		if strings.HasSuffix(r, suffix) {
			return true
		}
	}
	return false
}
