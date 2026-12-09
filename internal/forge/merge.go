package forge

import (
	"context"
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

// ErrNotMergeable is a merge the forge refused for the pull request's state
// (GitHub's 405 and 422, GitLab's 405, 406 and 422, Gitea's 405): a draft,
// a conflict, a branch rule, a check the forge requires. Nothing was merged.
var ErrNotMergeable = errors.New("the forge refused to merge the pull request")

// MergePull merges pull request n by squash, only while its head is the
// commit head (a full 40-digit SHA): the request names head to the forge
// (GitHub's sha, Gitea's head_commit_id, GitLab's sha), which then merges
// nothing when the head moved. The pull request is read before and after:
// a head that is not head is ErrHeadMoved without a merge request, a pull
// request that is not open ErrNotOpen, and the result is the pull request
// as read back, which is merged or an error. Whatever the error, the
// caller reads the pull request before it does anything else: a merge
// whose answer was lost may still have happened.
func (c *Client) MergePull(ctx context.Context, host string, k Kind, token, path string, n int64, head string) (Pull, error) {
	if !commitShape.MatchString(head) {
		return Pull{}, fmt.Errorf("the head to merge %q is not a full commit SHA", head)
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
// ErrHeadMoved, so Head is the commit the whole list belongs to. The count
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
		return PullFiles{}, fmt.Errorf("its base moved from %s to %s while its files were read", before.Base, after.Base)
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

// FileAt reads the file at path file of the repository at ref (a branch or
// a commit), at most limit bytes. A file the forge does not show at ref is
// found false with no error; one longer than limit is an error.
func (c *Client) FileAt(ctx context.Context, host string, k Kind, token, path, ref, file string, limit int64) ([]byte, bool, error) {
	if file == "" || ref == "" {
		return nil, false, errors.New("a file is read by its path at a ref, and one of them is empty")
	}
	segs := strings.Split(file, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	var u, accept string
	switch k {
	case GitHub:
		u = apiBase(host, k) + repoPath(k, path) + "/contents/" + strings.Join(segs, "/") + "?ref=" + url.QueryEscape(ref)
		accept = "application/vnd.github.raw"
	case Gitea:
		u = apiBase(host, k) + repoPath(k, path) + "/raw/" + strings.Join(segs, "/") + "?ref=" + url.QueryEscape(ref)
	case GitLab:
		u = apiBase(host, k) + repoPath(k, path) + "/repository/files/" + url.PathEscape(file) + "/raw?ref=" + url.QueryEscape(ref)
	default:
		return nil, false, fmt.Errorf("unknown forge dialect %q", k)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, false, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	switch k {
	case GitHub:
		req.Header.Set("Authorization", "Bearer "+token)
	case Gitea:
		req.Header.Set("Authorization", "token "+token)
	case GitLab:
		req.Header.Set("PRIVATE-TOKEN", token)
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %s", ErrUnreachable, reason(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, statusErr(resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, false, fmt.Errorf("%w: %s", ErrUnreachable, reason(err))
	}
	if int64(len(raw)) > limit {
		return nil, false, fmt.Errorf("%s at %s is longer than %d bytes", file, ref, limit)
	}
	return raw, true, nil
}
