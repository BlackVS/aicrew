package forge

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Merging a pull request, and what a merge decision reads first: the files
// the pull request changes and a file's text at a ref (merge rule A, part 1).
// Nothing in the product calls MergePull yet; the coordinator's launcher
// will, after the readiness check and the surface decision.

// ErrHeadMoved is a pull request whose head is not the commit a merge
// named: the forge merged nothing. A forge's 409 to a merge reads as this,
// though Gitea also answers 409 to a conflict.
var ErrHeadMoved = errors.New("the pull request's head is not the commit named")

// ErrBaseChanged is a pull request whose base branch is not the one a
// merge was approved for: no merge request was sent.
var ErrBaseChanged = errors.New("the pull request's base is not the branch approved")

// ErrNotMergeable is a merge the forge refused for the pull request's state
// (GitHub's 405 and 422, GitLab's 405, 406 and 422, Gitea's 405): a draft,
// a conflict, a branch rule, a check the forge requires. Nothing was merged.
var ErrNotMergeable = errors.New("the forge refused to merge the pull request")

// MergePull merges pull request n by squash into base, only while its head
// is the commit head (a full 40-digit SHA): the request names head to the
// forge (GitHub's sha, Gitea's head_commit_id, GitLab's sha), which then
// merges nothing when the head moved. The pull request is read before and
// after: a head that is not head is ErrHeadMoved and a base that is not base
// ErrBaseChanged, both without a merge request, a pull request that is not
// open ErrNotOpen, and the result is the pull request as read back, which is
// merged or an error. Whatever the error, the
// caller reads the pull request before it does anything else: a merge
// whose answer was lost may still have happened.
func (c *Client) MergePull(ctx context.Context, host string, k Kind, token, path string, n int64, base, head string) (Pull, error) {
	if !commitShape.MatchString(head) {
		return Pull{}, fmt.Errorf("the head to merge %q is not a full commit SHA", head)
	}
	if base == "" {
		return Pull{}, errors.New("no base branch was approved for the merge")
	}
	before, err := c.GetPull(ctx, host, k, token, path, n)
	if err != nil {
		return Pull{}, err
	}
	if before.State != PullOpen {
		return Pull{}, fmt.Errorf("%w: it is %s", ErrNotOpen, before.State)
	}
	if !strings.EqualFold(before.HeadCommit, head) {
		return Pull{}, fmt.Errorf("%w: the head is %s", ErrHeadMoved, before.HeadCommit)
	}
	if before.Base != base {
		return Pull{}, fmt.Errorf("%w: it targets %s, not %s", ErrBaseChanged, before.Base, base)
	}
	var method string
	var in map[string]any
	switch k {
	case GitHub:
		method, in = http.MethodPut, map[string]any{"sha": head, "merge_method": "squash"}
	case Gitea:
		method, in = http.MethodPost, map[string]any{"Do": "squash", "head_commit_id": head}
	case GitLab:
		method, in = http.MethodPut, map[string]any{"sha": head, "squash": true}
	default:
		return Pull{}, fmt.Errorf("unknown forge dialect %q", k)
	}
	if err := c.do(ctx, method, host, k, token, pullPath(k, path, n)+"/merge", in, nil); err != nil {
		return Pull{}, mergeErr(k, err)
	}
	after, err := c.GetPull(ctx, host, k, token, path, n)
	if err != nil {
		return Pull{}, fmt.Errorf("the merge was answered, but reading the pull request back failed: %w", err)
	}
	if after.State != PullMerged {
		return after, fmt.Errorf("the merge was answered, but the pull request reads as %s", after.State)
	}
	return after, nil
}

// mergeErr names a merge's refusal by its status.
func mergeErr(k Kind, err error) error {
	var se *StatusError
	if !errors.As(err, &se) {
		return err
	}
	switch {
	case se.Code == http.StatusConflict:
		return fmt.Errorf("%w%s", ErrHeadMoved, se.Message)
	case se.Code == http.StatusMethodNotAllowed, se.Code == http.StatusUnprocessableEntity,
		se.Code == http.StatusNotAcceptable && k == GitLab:
		return fmt.Errorf("%w%s", ErrNotMergeable, se.Message)
	}
	return err
}

// The statuses of a changed file, the same in every dialect.
const (
	FileAdded    = "added"
	FileModified = "modified"
	FileRemoved  = "removed"
	FileRenamed  = "renamed"
	FileCopied   = "copied"
	// FileOther is a status the forge named that is none of the above.
	FileOther = "other"
)

// ChangedFile is one file a pull request changes. PreviousPath is the path
// a renamed or copied file had at the base, else empty.
type ChangedFile struct {
	Path         string `json:"path"`
	PreviousPath string `json:"previous_path,omitempty"`
	Status       string `json:"status"`
}

// PullFiles is the files a pull request changes at Head, against the branch
// Base. Complete says the list is every file: the forge said how many files
// the pull request changes, and that many were read. A list that is not
// complete is a truncated one, and is never read as the whole change.
type PullFiles struct {
	Head     string        `json:"head"`
	Base     string        `json:"base"`
	Files    []ChangedFile `json:"files"`
	Complete bool          `json:"complete"`
}

// Bounds on reading a pull request's files: filePage a page (GitHub's and
// GitLab's largest, Gitea's own limit), maxFilePages the pages read.
// GitHub lists at most 3000 files of a pull request.
const (
	filePage      = 100
	giteaFilePage = 50
	maxFilePages  = 60
)

// PullFiles reads the files pull request n changes. The pull request is
// read before and after the list: a head that moved between the reads is
// ErrHeadMoved, so Head is the commit the whole list belongs to, and a base
// branch changed to another branch is an error. The base branch's own new
// commits are not compared: the files are the head's change against the
// merge base, which they do not move. The count
// the list is checked against is GitHub's changed_files, Gitea's
// X-Total-Count (else its changed_files) and GitLab's changes_count, which
// GitLab writes as "N+" when it stopped counting; a count the forge did not
// give leaves the list not complete.
func (c *Client) PullFiles(ctx context.Context, host string, k Kind, token, path string, n int64) (PullFiles, error) {
	var raw wirePull
	if err := c.get(ctx, host, k, token, pullPath(k, path, n), &raw); err != nil {
		return PullFiles{}, err
	}
	before, err := raw.pull(k)
	if err != nil {
		return PullFiles{}, err
	}
	want, known := raw.fileCount(k)
	list := pullPath(k, path, n) + "/files"
	size := filePage
	switch k {
	case Gitea:
		size = giteaFilePage
	case GitLab:
		list = pullPath(k, path, n) + "/diffs"
	}
	var files []ChangedFile
	full := false
	for page := 1; page <= maxFilePages; page++ {
		q := fmt.Sprintf("%s?per_page=%d&page=%d", list, size, page)
		if k == Gitea {
			q = fmt.Sprintf("%s?limit=%d&page=%d", list, size, page)
		}
		var batch []wireFile
		h, err := c.doURLHeader(ctx, http.MethodGet, apiBase(host, k)+q, k, token, nil, &batch)
		if err != nil {
			return PullFiles{}, err
		}
		if page == 1 && k == Gitea {
			if total, err := strconv.ParseInt(h.Get("X-Total-Count"), 10, 64); err == nil && total >= 0 {
				want, known = total, true
			}
		}
		for _, w := range batch {
			files = append(files, w.file(k))
		}
		if len(batch) < size {
			full = true
			break
		}
	}
	after, err := c.GetPull(ctx, host, k, token, path, n)
	if err != nil {
		return PullFiles{}, err
	}
	if after.HeadCommit != before.HeadCommit {
		return PullFiles{}, fmt.Errorf("%w: it moved from %s to %s while its files were read", ErrHeadMoved,
			before.HeadCommit, after.HeadCommit)
	}
	if files == nil {
		files = []ChangedFile{}
	}
	if after.Base != before.Base {
		return PullFiles{}, fmt.Errorf("its base branch changed from %s to %s while its files were read", before.Base, after.Base)
	}
	return PullFiles{Head: before.HeadCommit, Base: before.Base, Files: files,
		Complete: full && known && int64(len(files)) == want}, nil
}

// fileCount is how many files the forge says the pull request changes, and
// whether it said so as a whole number.
func (w wirePull) fileCount(k Kind) (int64, bool) {
	switch k {
	case GitLab:
		if w.ChangesCount == nil {
			return 0, false
		}
		v, err := strconv.ParseInt(*w.ChangesCount, 10, 64)
		return v, err == nil && v >= 0
	default:
		if w.ChangedFiles == nil {
			return 0, false
		}
		return *w.ChangedFiles, *w.ChangedFiles >= 0
	}
}

// wireFile is a changed file in any dialect's answer: GitHub's and Gitea's
// files, GitLab's diffs.
type wireFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
	Status           string `json:"status"`
	OldPath          string `json:"old_path"`
	NewPath          string `json:"new_path"`
	NewFile          bool   `json:"new_file"`
	RenamedFile      bool   `json:"renamed_file"`
	DeletedFile      bool   `json:"deleted_file"`
}

func (w wireFile) file(k Kind) ChangedFile {
	if k == GitLab {
		f := ChangedFile{Path: w.NewPath, Status: FileModified}
		switch {
		case w.NewFile:
			f.Status = FileAdded
		case w.DeletedFile:
			f.Status = FileRemoved
		case w.RenamedFile:
			f.Status, f.PreviousPath = FileRenamed, w.OldPath
		}
		if f.Status != FileRenamed && w.OldPath != w.NewPath {
			// A file GitLab names by two paths without calling it renamed:
			// both are kept, so neither goes unread.
			f.Status, f.PreviousPath = FileOther, w.OldPath
		}
		return f
	}
	f := ChangedFile{Path: w.Filename, PreviousPath: w.PreviousFilename}
	switch w.Status {
	case "added":
		f.Status = FileAdded
	case "modified", "changed":
		f.Status = FileModified
	case "removed", "deleted":
		f.Status = FileRemoved
	case "renamed":
		f.Status = FileRenamed
	case "copied":
		f.Status = FileCopied
	default:
		f.Status = FileOther
	}
	return f
}

// The kinds of a path at a ref, as the repository's tree states them.
const (
	PathFile      = "file"      // a regular file (mode 100644 or 100755)
	PathMissing   = "missing"   // no entry at the path
	PathLink      = "link"      // a symbolic link, at the path or on the way to it
	PathSubmodule = "submodule" // a submodule, at the path or on the way to it
	PathDir       = "dir"       // a directory
	PathOther     = "other"     // a type the forge did not state as one of these
)

// maxFileLimit bounds the limit FileAt takes, so limit+1 never overflows.
const maxFileLimit = 1 << 30

// maxTreePages bounds the pages of one directory's listing on GitLab.
const maxTreePages = 50

// FileAt reads the file at path file of the repository at ref (a branch or
// a commit), at most limit bytes, and says what kind of entry the path is.
// The path is walked through the repository's tree a directory at a time,
// and the file's text is its blob's, read by the blob's SHA from that same
// listing: a symbolic link is never followed, and its text is never read.
// Data is returned only for PathFile. A path with no entry is PathMissing
// with no error; a ref the forge does not show, a listing it cut short, a
// blob longer than limit and every other failure are errors.
func (c *Client) FileAt(ctx context.Context, host string, k Kind, token, path, ref, file string, limit int64) ([]byte, string, error) {
	if file == "" || ref == "" {
		return nil, "", errors.New("a file is read by its path at a ref, and one of them is empty")
	}
	if limit <= 0 || limit > maxFileLimit {
		return nil, "", fmt.Errorf("a file's bound of %d bytes is not between 1 and %d", limit, int64(maxFileLimit))
	}
	if !k.Valid() {
		return nil, "", fmt.Errorf("unknown forge dialect %q", k)
	}
	segs := strings.Split(file, "/")
	dir, dirSHA := "", ""
	for i, seg := range segs {
		entries, err := c.listDir(ctx, host, k, token, path, ref, dir, dirSHA)
		if err != nil {
			return nil, "", err
		}
		e, ok := entries[seg]
		if !ok {
			return nil, PathMissing, nil
		}
		if i < len(segs)-1 {
			switch e.kind {
			case PathDir:
				dir, dirSHA = strings.TrimPrefix(dir+"/"+seg, "/"), e.sha
				continue
			case PathFile:
				return nil, PathMissing, nil // a file where a directory would be
			}
			return nil, e.kind, nil
		}
		if e.kind != PathFile {
			return nil, e.kind, nil
		}
		data, err := c.blob(ctx, host, k, token, path, e.sha, limit)
		if err != nil {
			return nil, "", fmt.Errorf("%s at %s: %w", file, ref, err)
		}
		return data, PathFile, nil
	}
	return nil, "", errors.New("unreachable")
}

// treeEntry is one entry of a directory's listing: its kind and its SHA
// (a blob's, or on GitHub a directory's tree).
type treeEntry struct {
	kind, sha string
}

// listDir lists directory dir ("" for the root) of the repository at ref,
// by name. GitHub's is the git tree (the root by ref, a directory by the
// tree SHA its parent gave); Gitea's is the contents listing, which states
// each entry's type; GitLab's the repository tree, in pages.
func (c *Client) listDir(ctx context.Context, host string, k Kind, token, path, ref, dir, dirSHA string) (map[string]treeEntry, error) {
	out := map[string]treeEntry{}
	switch k {
	case GitHub:
		id := ref
		if dirSHA != "" {
			id = dirSHA
		}
		var t struct {
			Tree []struct {
				Path string `json:"path"`
				Mode string `json:"mode"`
				SHA  string `json:"sha"`
			} `json:"tree"`
			Truncated bool `json:"truncated"`
		}
		if err := c.get(ctx, host, k, token, repoPath(k, path)+"/git/trees/"+url.PathEscape(id), &t); err != nil {
			return nil, err
		}
		if t.Truncated {
			return nil, fmt.Errorf("the forge cut the listing of %q short", dir)
		}
		for _, e := range t.Tree {
			out[e.Path] = treeEntry{kind: modeKind(e.Mode), sha: e.SHA}
		}
	case Gitea:
		p := repoPath(k, path) + "/contents"
		if dir != "" {
			p += "/" + escapePath(dir)
		}
		var es []struct {
			Name string `json:"name"`
			Type string `json:"type"`
			SHA  string `json:"sha"`
		}
		if err := c.get(ctx, host, k, token, p+"?ref="+url.QueryEscape(ref), &es); err != nil {
			return nil, err
		}
		for _, e := range es {
			kind := map[string]string{"file": PathFile, "dir": PathDir, "symlink": PathLink, "submodule": PathSubmodule}[e.Type]
			if kind == "" {
				kind = PathOther
			}
			out[e.Name] = treeEntry{kind: kind, sha: e.SHA}
		}
	case GitLab:
		for page := 1; ; page++ {
			if page > maxTreePages {
				return nil, fmt.Errorf("the listing of %q is longer than %d pages", dir, maxTreePages)
			}
			var es []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
				Mode string `json:"mode"`
			}
			q := fmt.Sprintf("%s/repository/tree?ref=%s&per_page=%d&page=%d", repoPath(k, path), url.QueryEscape(ref), filePage, page)
			if dir != "" {
				q += "&path=" + url.QueryEscape(dir)
			}
			if err := c.get(ctx, host, k, token, q, &es); err != nil {
				return nil, err
			}
			for _, e := range es {
				out[e.Name] = treeEntry{kind: modeKind(e.Mode), sha: e.ID}
			}
			if len(es) < filePage {
				break
			}
		}
	}
	return out, nil
}

// modeKind is the kind a git tree mode states.
func modeKind(mode string) string {
	switch mode {
	case "100644", "100755":
		return PathFile
	case "120000":
		return PathLink
	case "160000":
		return PathSubmodule
	case "040000", "40000":
		return PathDir
	}
	return PathOther
}

func escapePath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// blob reads the blob sha, at most limit bytes: GitHub's and GitLab's raw,
// Gitea's base64 in JSON.
func (c *Client) blob(ctx context.Context, host string, k Kind, token, path, sha string, limit int64) ([]byte, error) {
	if !commitShape.MatchString(sha) {
		return nil, fmt.Errorf("the listing names no blob SHA (%q)", sha)
	}
	if k == Gitea {
		var b struct {
			Content  string `json:"content"`
			Encoding string `json:"encoding"`
		}
		if err := c.get(ctx, host, k, token, repoPath(k, path)+"/git/blobs/"+sha, &b); err != nil {
			return nil, err
		}
		if b.Encoding != "base64" {
			return nil, fmt.Errorf("the blob's encoding is %q, not base64", b.Encoding)
		}
		raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(b.Content, "\n", ""))
		if err != nil {
			return nil, fmt.Errorf("the blob is not base64: %w", err)
		}
		if int64(len(raw)) > limit {
			return nil, fmt.Errorf("it is longer than %d bytes", limit)
		}
		return raw, nil
	}
	u := apiBase(host, k) + repoPath(k, path) + "/git/blobs/" + sha
	accept := "application/vnd.github.raw"
	if k == GitLab {
		u, accept = apiBase(host, k)+repoPath(k, path)+"/repository/blobs/"+sha+"/raw", ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	switch k {
	case GitHub:
		req.Header.Set("Authorization", "Bearer "+token)
	case GitLab:
		req.Header.Set("PRIVATE-TOKEN", token)
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrUnreachable, reason(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, statusErr(resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrUnreachable, reason(err))
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("it is longer than %d bytes", limit)
	}
	return raw, nil
}
