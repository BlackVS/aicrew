// Package fakeforge is a forge for tests: one dialect's pull request API
// (GitHub, Gitea or GitLab) over TLS on 127.0.0.1, answering for one token,
// with the state the requests change. It is used only by tests.
package fakeforge

import (
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Token is the only token the fake accepts.
const Token = "forge-token-under-test"

// The repositories the fake serves: Repo may be written, ReadOnly may not.
const (
	Repo     = "team/app"
	ReadOnly = "team/docs"
)

// HeadCommit is the head commit of every pull request.
const HeadCommit = "89abcdef0123456789abcdef0123456789abcdef"

// Pull is one pull request the fake holds.
type Pull struct {
	Number      int64
	Title, Body string
	Head, Base  string
	Draft       bool
	Labels      []string
	Comments    []string
	// State is "" (open), "closed" or "merged".
	State string
	// CI is the head commit's CI as the test sets it: "" (none reported),
	// "pending", "success" or "failure", served in the dialect's own shape.
	// Checks, when set, are served instead.
	CI     string
	Checks []Check
	// Reviews are the submitted reviews, with their inline comments.
	Reviews []Review
	// SystemNotes adds a GitLab system note before each comment.
	SystemNotes bool
	// Conflict makes the forge report that the pull request does not merge
	// into its base; Unknown, that GitHub has not computed it yet.
	Conflict, Unknown bool
	// HeadSHA is the head commit; empty is HeadCommit.
	HeadSHA string
	// Files are the files the pull request changes. FileCount, when set, is
	// the count the forge reports instead of len(Files), and a negative one
	// reports none; OnFiles runs after each page of the files is served.
	Files     []File
	FileCount *int
	OnFiles   func(p *Pull)
	// Merged is every merge the forge performed, as "METHOD SHA" (GitHub's
	// merge_method, Gitea's Do, GitLab's "squash" or "merge").
	Merged []string
	// MergeLater makes the forge accept a merge and leave the pull request
	// open, as a merge it performs later would. OnMerge runs as a merge
	// request arrives, before the forge answers it.
	MergeLater bool
	OnMerge    func(p *Pull)
	// Author is the account that opened the pull request, "" for Author
	// (the package's constant); MergedBy is the account that merged it,
	// which a merge through the API sets to Merger.
	Author, MergedBy string
	// Fork is the repository the head branch is in, "" for Repo itself.
	Fork string
	// NoAuthor makes the forge name no account that opened it.
	NoAuthor bool

	// meta is each comment's author and time, by index.
	meta []meta
	seq  int
}

type meta struct {
	author string
	at     time.Time
}

// Check is one check of the head commit: a GitHub check run, a Gitea commit
// status or a GitLab job. Log is its log; NotActions marks a GitHub check
// run of another app than Actions.
type Check struct {
	Name       string
	Status     string // queued, in_progress or completed
	Conclusion string // success, failure, skipped, ...
	Log        string
	NotActions bool
	// FailureReason is GitLab's reason for a failed job, such as
	// runner_system_failure; empty reads as script_failure.
	FailureReason string
	// Run is the GitHub workflow run the job belongs to; 0 is run 1.
	Run int64
}

// File is a changed file: Status is GitHub's word (added, modified,
// removed, renamed, copied, ...), served in each dialect's shape.
type File struct {
	Path, Previous, Status string
}

// Author is the account that opens a pull request unless the test names
// another, and Merger the account a merge through the API is made as.
const (
	Author = "worker-bot"
	Merger = "coord-bot"
)

func (p *Pull) author() string {
	if p.Author == "" {
		return Author
	}
	return p.Author
}

func (p *Pull) head() string {
	if p.HeadSHA != "" {
		return p.HeadSHA
	}
	return HeadCommit
}

// Review is a submitted review.
type Review struct {
	Author, State, Body string
	Inline              []Inline
	at                  time.Time
}

// Inline is a comment on a line of the diff.
type Inline struct {
	Path string
	Line int64
	Body string
}

// Commenter is the author of a comment a test adds with Comment, and Member
// the token's account, the author of one posted through the API.
const (
	Commenter = "reviewer"
	Member    = "member"
)

// t0 is the time of the first comment; each later one is a minute after.
var t0 = time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)

func (p *Pull) tick() time.Time {
	p.seq++
	return t0.Add(time.Duration(p.seq) * time.Minute)
}

// Forge is one fake forge.
type Forge struct {
	Kind string // github, gitea or gitlab
	Host string // 127.0.0.1:PORT
	// Client trusts the fake's certificate.
	Client *http.Client

	mu    sync.Mutex
	pulls map[int64]*Pull
	// repoLabels and orgLabels are the labels the repository and its owner
	// define, by name, with their IDs.
	repoLabels, orgLabels map[string]int64
	// OpenRefusal, when set, is the message every open is refused with, at
	// OpenStatus, or when that is 0 at the status the forge refuses a second
	// pull request with. NoFilters makes the list ignore every filter it is
	// asked for, as a forge that does not know them would. ListStatus,
	// when set, is the status the list of pull requests answers; ListPage
	// caps its pages; OnList runs after each page is served.
	OpenRefusal          string
	OpenStatus           int
	NoFilters            bool
	ListStatus, ListPage int
	OnList               func(pulls map[int64]*Pull)
	// Requests is every request, as "METHOD PATH" (the escaped path, without
	// the query).
	Requests []string
	// RepoAnswer, when set, is the repository's answer instead of
	// {"default_branch":"main"}: a test of a default branch's key in another
	// spelling sets it.
	RepoAnswer string
	// Created is every label a request would have created.
	Created []string
	// Unauthorized counts requests without the token.
	Unauthorized int
	// GraphQLError, when set, is the type of the error GitHub's GraphQL
	// endpoint answers every mutation with, such as FORBIDDEN.
	GraphQLError string
	// LogHost is the host GitHub's job logs redirect to; LogAuthorized
	// counts the requests that reached it with a credential.
	LogHost       string
	LogAuthorized int
	// LogsForbidden makes every job log answer 403.
	LogsForbidden bool
	// Reruns is every re-run requested: GitHub's "run N" (its failed jobs)
	// and GitLab's "job N".
	Reruns []string
	// contents is the repository's tree entries, by ref and then path, and
	// blobs their texts by SHA; trees names a directory's tree SHA.
	contents map[string]map[string]entry
	blobs    map[string]string
	trees    map[string][2]string
	// TreeTruncated makes GitHub's tree listings say they were cut short.
	TreeTruncated bool
}

// entry is one path of the repository's tree: its mode and its text.
type entry struct {
	mode, text string
}

// The tree modes a test sets with SetEntry.
const (
	ModeFile      = "100644"
	ModeLink      = "120000"
	ModeSubmodule = "160000"
)

// SetFile puts text at path of the repository at ref (a branch or a
// commit), as a regular file.
func (f *Forge) SetFile(ref, path, text string) { f.SetEntry(ref, path, ModeFile, text) }

// SetEntry puts an entry of the tree mode mode at path: a link's text is
// its target.
func (f *Forge) SetEntry(ref, path, mode, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.contents == nil {
		f.contents, f.blobs, f.trees = map[string]map[string]entry{}, map[string]string{}, map[string][2]string{}
	}
	if f.contents[ref] == nil {
		f.contents[ref] = map[string]entry{}
	}
	f.contents[ref][path] = entry{mode: mode, text: text}
	f.blobs[hash("blob", mode, text)] = text
}

func hash(parts ...string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(strings.Join(parts, "|"))))
}

// New starts a fake forge of the dialect kind. The repository defines the
// label review-this; its owner defines hands-reviewed (on GitHub, which has
// no organization labels, the repository defines both).
func New(t *testing.T, kind string) *Forge {
	t.Helper()
	f := &Forge{Kind: kind, pulls: map[int64]*Pull{},
		repoLabels: map[string]int64{"review-this": 11}, orgLabels: map[string]int64{"hands-reviewed": 21}}
	if kind == "github" {
		f.repoLabels["hands-reviewed"] = 21
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	logs := httptest.NewTLSServer(http.HandlerFunc(f.serveLog))
	t.Cleanup(logs.Close)
	f.Host, f.LogHost = strings.TrimPrefix(srv.URL, "https://"), strings.TrimPrefix(logs.URL, "https://")
	// The client trusts both: the forge and the host its logs redirect to.
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	roots.AddCert(logs.Certificate())
	f.Client = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
	return f
}

// Pull is a copy of pull request n, or nil.
func (f *Forge) Pull(n int64) *Pull {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.pulls[n]
	if !ok {
		return nil
	}
	c := *p
	c.Labels = append([]string(nil), p.Labels...)
	c.Comments = append([]string(nil), p.Comments...)
	c.Checks = append([]Check(nil), p.Checks...)
	c.Reviews = append([]Review(nil), p.Reviews...)
	c.meta = append([]meta(nil), p.meta...)
	return &c
}

// SetPull changes pull request n as another party would: its state, its
// CI, labels added, and comments posted.
func (f *Forge) SetPull(n int64, change func(p *Pull)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.pulls[n])
}

// AddLabel and Comment are the changes a reviewer makes.
func (p *Pull) AddLabel(l string)    { p.addLabel(l) }
func (p *Pull) RemoveLabel(l string) { p.removeLabel(l) }
func (p *Pull) Comment(body string)  { p.post(Commenter, body) }

// CommentAs posts body as author.
func (p *Pull) CommentAs(author, body string) { p.post(author, body) }

// Review submits r.
func (p *Pull) Review(r Review) {
	r.at = p.tick()
	p.Reviews = append(p.Reviews, r)
}

func (p *Pull) post(author, body string) {
	p.Comments = append(p.Comments, body)
	p.meta = append(p.meta, meta{author: author, at: p.tick()})
}

func (f *Forge) base() string {
	return map[string]string{"github": "/api/v3", "gitea": "/api/v1", "gitlab": "/api/v4"}[f.Kind]
}

func (f *Forge) authorized(r *http.Request) bool {
	switch f.Kind {
	case "github":
		return r.Header.Get("Authorization") == "Bearer "+Token
	case "gitea":
		return r.Header.Get("Authorization") == "token "+Token
	}
	return r.Header.Get("PRIVATE-TOKEN") == Token
}

var (
	ghRoute = regexp.MustCompile(`^/repos/([^/]+/[^/]+)(/.*)?$`)
	glRoute = regexp.MustCompile(`^/projects/([^/]+)(/.*)?$`)
	numRe   = regexp.MustCompile(`^/(\d+)(/.*)?$`)
)

func (f *Forge) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Requests = append(f.Requests, r.Method+" "+r.URL.EscapedPath())
	if !f.authorized(r) {
		f.Unauthorized++
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if f.Kind == "github" && r.URL.EscapedPath() == "/api/graphql" && r.Method == http.MethodPost {
		f.graphql(w, r)
		return
	}
	p, ok := strings.CutPrefix(r.URL.EscapedPath(), f.base())
	if !ok {
		http.NotFound(w, r)
		return
	}
	var in map[string]any
	if r.Body != nil {
		json.NewDecoder(r.Body).Decode(&in)
	}
	if f.Kind == "gitea" && strings.HasPrefix(p, "/orgs/team/labels") {
		f.writeLabelList(w, r, f.orgLabels)
		return
	}
	var repo, rest string
	if f.Kind == "gitlab" {
		m := glRoute.FindStringSubmatch(p)
		if m == nil {
			http.NotFound(w, r)
			return
		}
		repo, _ = url.PathUnescape(m[1])
		rest = m[2]
	} else {
		m := ghRoute.FindStringSubmatch(p)
		if m == nil {
			http.NotFound(w, r)
			return
		}
		repo, rest = m[1], m[2]
	}
	if repo != Repo && repo != ReadOnly {
		http.NotFound(w, r)
		return
	}
	if repo == ReadOnly && r.Method != http.MethodGet {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"message":"Must have push access to this repository"}`))
		return
	}
	switch {
	case rest == "" && r.Method == http.MethodGet:
		if f.RepoAnswer != "" {
			w.Write([]byte(f.RepoAnswer))
			return
		}
		w.Write([]byte(`{"default_branch":"main"}`))
	case strings.HasPrefix(rest, "/labels/") && r.Method == http.MethodGet:
		name, _ := url.PathUnescape(strings.TrimPrefix(rest, "/labels/"))
		_, inRepo := f.repoLabels[name]
		_, inOrg := f.orgLabels[name]
		if !inRepo && !(inOrg && f.Kind == "gitlab") {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"name":%q}`, name)
	case rest == "/labels" && r.Method == http.MethodGet:
		f.writeLabelList(w, r, f.repoLabels)
	case (rest == "/pulls" || rest == "/merge_requests") && r.Method == http.MethodPost:
		f.open(w, in)
	case (rest == "/pulls" || rest == "/merge_requests") && r.Method == http.MethodGet:
		f.list(w, r)
	case strings.HasPrefix(rest, "/pulls/") || strings.HasPrefix(rest, "/merge_requests/"):
		f.pullRoute(w, r, numRe.FindStringSubmatch(strings.TrimPrefix(strings.TrimPrefix(rest, "/pulls"), "/merge_requests")), in)
	case strings.HasPrefix(rest, "/commits/") && r.Method == http.MethodGet && f.Kind != "gitlab":
		f.commitRoute(w, r, strings.TrimPrefix(rest, "/commits/"))
	case strings.HasPrefix(rest, "/issues/"):
		f.issueRoute(w, r, numRe.FindStringSubmatch(strings.TrimPrefix(rest, "/issues")), in)
	case r.Method == http.MethodGet && (strings.HasPrefix(rest, "/git/") || rest == "/contents" ||
		strings.HasPrefix(rest, "/contents/") || strings.HasPrefix(rest, "/repository/")):
		f.tree(w, r, rest)
	case strings.HasPrefix(rest, "/actions/") || strings.HasPrefix(rest, "/jobs/") || strings.HasPrefix(rest, "/pipelines/"):
		f.ciRoute(w, r, rest)
	default:
		http.NotFound(w, r)
	}
}

func (f *Forge) writeLabelList(w http.ResponseWriter, r *http.Request, labels map[string]int64) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	names := make([]string, 0, len(labels))
	for n := range labels {
		names = append(names, n)
	}
	sort.Strings(names)
	out := []map[string]any{}
	if page <= 1 {
		for _, n := range names {
			out = append(out, map[string]any{"id": labels[n], "name": n})
		}
	}
	json.NewEncoder(w).Encode(out)
}

func str(in map[string]any, k string) string { s, _ := in[k].(string); return s }

func (f *Forge) open(w http.ResponseWriter, in map[string]any) {
	p := &Pull{Title: str(in, "title"), Body: str(in, "body"), Head: str(in, "head"), Base: str(in, "base")}
	if f.Kind == "gitlab" {
		p.Body, p.Head, p.Base = str(in, "description"), str(in, "source_branch"), str(in, "target_branch")
	}
	p.Draft, _ = in["draft"].(bool)
	refused := map[string]int{"github": 422, "gitea": 409, "gitlab": 409}[f.Kind]
	if f.OpenRefusal != "" {
		if f.OpenStatus != 0 {
			refused = f.OpenStatus
		}
		w.WriteHeader(refused)
		fmt.Fprintf(w, `{"message":%q}`, f.OpenRefusal)
		return
	}
	for _, q := range f.pulls {
		if q.Head == p.Head && q.Base == p.Base && q.State == "" && q.Fork == "" {
			w.WriteHeader(refused)
			switch f.Kind {
			case "github":
				fmt.Fprintf(w, `{"message":"Validation Failed","errors":[{"message":"A pull request already exists for team:%s."}]}`, p.Head)
			case "gitea":
				w.Write([]byte(`{"message":"pull request already exists for these targets"}`))
			default:
				fmt.Fprintf(w, `{"message":["Another open merge request already exists for this source branch: !%d"]}`, q.Number)
			}
			return
		}
	}
	p.Number = int64(len(f.pulls) + 1)
	f.pulls[p.Number] = p
	w.WriteHeader(http.StatusCreated)
	f.writePull(w, p)
}

// list serves the pull requests, newest first, with the filters each forge
// documents: Gitea has none for the head branch.
func (f *Forge) list(w http.ResponseWriter, r *http.Request) {
	if f.ListStatus != 0 {
		w.WriteHeader(f.ListStatus)
		return
	}
	q := r.URL.Query()
	keep := func(p *Pull) bool {
		if f.NoFilters {
			return true
		}
		if st := q.Get("state"); (st == "open" || st == "opened") && p.State != "" {
			return false
		}
		owner, _, _ := strings.Cut(first(p.Fork, Repo), "/")
		for name, v := range map[string]string{"github head": owner + ":" + p.Head, "github base": p.Base,
			"gitea base_branch": p.Base, "gitlab source_branch": p.Head, "gitlab target_branch": p.Base} {
			kind, key, _ := strings.Cut(name, " ")
			if kind == f.Kind && q.Get(key) != "" && q.Get(key) != v {
				return false
			}
		}
		return true
	}
	size, _ := strconv.Atoi(first(q.Get("limit"), q.Get("per_page")))
	page, _ := strconv.Atoi(q.Get("page"))
	if f.ListPage > 0 {
		size = min(size, f.ListPage)
	}
	var kept []*Pull
	for n := int64(len(f.pulls)); n > 0; n-- {
		if p := f.pulls[n]; p != nil && keep(p) {
			kept = append(kept, p)
		}
	}
	from := min((page-1)*size, len(kept))
	out := []any{}
	for _, p := range kept[from:min(from+size, len(kept))] {
		out = append(out, f.wire(p))
	}
	json.NewEncoder(w).Encode(out)
	if f.OnList != nil {
		f.OnList(f.pulls)
	}
}

func first(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (f *Forge) pullURL(p *Pull) string {
	if f.Kind == "gitlab" {
		return fmt.Sprintf("https://%s/%s/-/merge_requests/%d", f.Host, Repo, p.Number)
	}
	if f.Kind == "gitea" {
		return fmt.Sprintf("https://%s/%s/pulls/%d", f.Host, Repo, p.Number)
	}
	return fmt.Sprintf("https://%s/%s/pull/%d", f.Host, Repo, p.Number)
}

func (f *Forge) writePull(w http.ResponseWriter, p *Pull) { json.NewEncoder(w).Encode(f.wire(p)) }

// wire is p as the forge's dialect writes it.
func (f *Forge) wire(p *Pull) map[string]any {
	var out map[string]any
	switch f.Kind {
	case "gitlab":
		state := map[string]string{"": "opened", "closed": "closed", "merged": "merged"}[p.State]
		out = map[string]any{"iid": p.Number, "id": 9000 + p.Number, "web_url": f.pullURL(p), "title": p.Title,
			"state": state, "draft": strings.HasPrefix(p.Title, "Draft: "), "source_branch": p.Head,
			"target_branch": p.Base, "sha": p.head(), "labels": append([]string{}, p.Labels...),
			"user_notes_count": len(p.Comments), "merge_status": "can_be_merged",
			"author": map[string]any{"username": p.author()}, "source_project_id": 7, "target_project_id": 7}
		if p.Fork != "" {
			out["source_project_id"] = 8
		}
		if p.MergedBy != "" {
			out["merge_user"] = map[string]any{"username": p.MergedBy}
		}
		if p.Conflict {
			out["merge_status"] = "cannot_be_merged"
		}
		if n := p.fileCount(); n >= 0 {
			out["changes_count"] = strconv.Itoa(n)
		}
		if p.State == "merged" {
			out["merge_commit_sha"] = "fedcba9876543210fedcba9876543210fedcba98"
		}
		if ci := p.ci(); ci != "" {
			out["head_pipeline"] = map[string]any{"id": PipelineID, "status": map[string]string{"pending": "running",
				"success": "success", "failure": "failed"}[ci]}
		}
	default:
		labels := []map[string]any{}
		for _, l := range p.Labels {
			labels = append(labels, map[string]any{"id": f.labelID(l), "name": l})
		}
		state := "open"
		if p.State != "" {
			state = "closed"
		}
		out = map[string]any{"number": p.Number, "html_url": f.pullURL(p), "title": p.Title, "state": state,
			"merged": p.State == "merged", "head": map[string]any{"ref": p.Head, "sha": p.head(),
				"repo": map[string]any{"full_name": first(p.Fork, Repo)}},
			"base": map[string]any{"ref": p.Base}, "labels": labels, "comments": len(p.Comments), "mergeable": !p.Conflict,
			"user": map[string]any{"login": p.author()}}
		if p.MergedBy != "" {
			out["merged_by"] = map[string]any{"login": p.MergedBy}
		}
		if p.Unknown && f.Kind == "github" {
			out["mergeable"] = nil
		}
		if p.State == "merged" {
			out["merge_commit_sha"] = "fedcba9876543210fedcba9876543210fedcba98"
		}
		if f.Kind == "github" {
			out["draft"] = p.Draft
			out["node_id"] = fmt.Sprintf("PR_node%d", p.Number)
		}
		if n := p.fileCount(); n >= 0 {
			out["changed_files"] = n
		}
	}
	if p.NoAuthor {
		out["user"], out["author"] = nil, nil
	}
	return out
}

func (f *Forge) labelID(name string) int64 {
	if id, ok := f.repoLabels[name]; ok {
		return id
	}
	return f.orgLabels[name]
}

func (f *Forge) labelByID(id int64) string {
	for _, m := range []map[string]int64{f.repoLabels, f.orgLabels} {
		for n, v := range m {
			if v == id {
				return n
			}
		}
	}
	return ""
}

func (f *Forge) known(name string) bool {
	_, a := f.repoLabels[name]
	_, b := f.orgLabels[name]
	return a || b
}

func (p *Pull) addLabel(l string) {
	if !slices.Contains(p.Labels, l) {
		p.Labels = append(p.Labels, l)
	}
}

func (p *Pull) removeLabel(l string) bool {
	for i, x := range p.Labels {
		if x == l {
			p.Labels = append(p.Labels[:i], p.Labels[i+1:]...)
			return true
		}
	}
	return false
}

// pullRoute serves /pulls/N and /merge_requests/N[/notes].
func (f *Forge) pullRoute(w http.ResponseWriter, r *http.Request, m []string, in map[string]any) {
	if m == nil {
		http.NotFound(w, r)
		return
	}
	n, _ := strconv.ParseInt(m[1], 10, 64)
	p, ok := f.pulls[n]
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch {
	case m[2] == "" && r.Method == http.MethodGet:
		f.writePull(w, p)
	case m[2] == "" && r.Method == http.MethodPatch && f.Kind != "gitlab":
		if t, ok := in["title"].(string); ok {
			p.Title = t
		}
		w.WriteHeader(map[string]int{"github": http.StatusOK, "gitea": http.StatusCreated}[f.Kind])
		f.writePull(w, p)
	case m[2] == "" && r.Method == http.MethodPut && f.Kind == "gitlab":
		if t, ok := in["title"].(string); ok {
			p.Title = t
		}
		for l := range strings.SplitSeq(str(in, "add_labels"), ",") {
			if l != "" {
				if !f.known(l) {
					f.Created = append(f.Created, l)
				}
				p.addLabel(l)
			}
		}
		for l := range strings.SplitSeq(str(in, "remove_labels"), ",") {
			if l != "" {
				p.removeLabel(l)
			}
		}
		f.writePull(w, p)
	case m[2] == "/merge":
		f.merge(w, r, p, in)
	case r.Method == http.MethodGet && (m[2] == "/files" || m[2] == "/diffs"):
		f.files(w, r, p, m[2])
	case r.Method == http.MethodGet && m[2] != "":
		f.pullLists(w, r, p, m[2])
	case m[2] == "/notes" && r.Method == http.MethodPost && f.Kind == "gitlab":
		p.post(Member, str(in, "body"))
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"id":%d,"body":%q}`, 500+len(p.Comments), str(in, "body"))
	default:
		http.NotFound(w, r)
	}
}

// graphql serves GitHub's markPullRequestReadyForReview mutation, by the
// pull request's node ID.
func (f *Forge) graphql(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	json.NewDecoder(r.Body).Decode(&in)
	if f.GraphQLError != "" {
		fmt.Fprintf(w, `{"data":{"markPullRequestReadyForReview":null},"errors":[{"type":%q,"message":"Resource not accessible by personal access token"}]}`, f.GraphQLError)
		return
	}
	var n int64
	if !strings.Contains(in.Query, "markPullRequestReadyForReview") ||
		func() bool { _, err := fmt.Sscanf(in.Variables["id"], "PR_node%d", &n); return err != nil }() || f.pulls[n] == nil {
		w.Write([]byte(`{"errors":[{"type":"NOT_FOUND","message":"Could not resolve to a node"}]}`))
		return
	}
	f.pulls[n].Draft = false
	w.Write([]byte(`{"data":{"markPullRequestReadyForReview":{"pullRequest":{"isDraft":false}}}}`))
}

// commitRoute serves GitHub's and Gitea's /commits/SHA/status and GitHub's
// /commits/SHA/check-runs for HeadCommit: the checks of the pull request
// whose CI or checks are set, GitHub's as check runs, Gitea's as commit
// statuses.
func (f *Forge) commitRoute(w http.ResponseWriter, r *http.Request, rest string) {
	sha, what, _ := strings.Cut(rest, "/")
	if sha != HeadCommit {
		http.NotFound(w, r)
		return
	}
	checks := f.checks()
	switch {
	case what == "status":
		if f.Kind == "github" || len(checks) == 0 {
			w.Write([]byte(`{"state":"pending","total_count":0,"statuses":[]}`))
			return
		}
		statuses := []map[string]any{}
		for _, c := range checks {
			statuses = append(statuses, map[string]any{"context": c.Name, "status": giteaStatus(c),
				"target_url": "https://" + f.Host + "/team/app/actions/runs/1/jobs/" + c.Name})
		}
		json.NewEncoder(w).Encode(map[string]any{"state": combined(checks), "total_count": len(checks), "statuses": statuses})
	case what == "check-runs" && f.Kind == "github":
		runs := []any{}
		for i, c := range checks {
			app := "github-actions"
			if c.NotActions {
				app = "other-app"
			}
			var conclusion any
			if c.Status == "completed" {
				conclusion = c.Conclusion
			}
			runs = append(runs, map[string]any{"id": JobID(i), "name": c.Name, "status": c.Status, "conclusion": conclusion,
				"html_url": fmt.Sprintf("https://%s/team/app/runs/%d", f.Host, JobID(i)), "app": map[string]any{"slug": app}})
		}
		page, size := pageOf(r, 30)
		lo, hi := min(len(runs), (page-1)*size), min(len(runs), page*size)
		json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs[lo:hi]})
	default:
		http.NotFound(w, r)
	}
}

// PipelineID is GitLab's head pipeline.
const PipelineID = 77

// JobID is the ID of the i-th check's job.
func JobID(i int) int64 { return int64(5000 + i) }

// ci is the pull request's CI: as set, or the conclusion of its checks.
func (p *Pull) ci() string {
	if len(p.Checks) > 0 {
		return combined(p.Checks)
	}
	return p.CI
}

// checks is the checks of the pull request whose CI is set: its own, or
// those its CI implies (on GitHub, with a skipped run beside it).
func (f *Forge) checks() []Check {
	ci := ""
	for _, p := range f.pulls {
		if len(p.Checks) > 0 {
			return p.Checks
		}
		if p.CI != "" {
			ci = p.CI
		}
	}
	var run Check
	switch ci {
	case "":
		return nil
	case "pending":
		run = Check{Name: "build", Status: "in_progress"}
	default:
		run = Check{Name: "build", Status: "completed", Conclusion: ci}
	}
	if f.Kind == "github" {
		return []Check{{Name: "lint", Status: "completed", Conclusion: "skipped"}, run}
	}
	return []Check{run}
}

func combined(cs []Check) string {
	out := "success"
	for _, c := range cs {
		switch {
		case c.Status != "completed":
			out = "pending"
		case c.Conclusion != "success" && c.Conclusion != "skipped" && c.Conclusion != "neutral":
			return "failure"
		}
	}
	return out
}

// giteaStatus is the commit status Gitea posts for a job: a cancelled or
// timed-out run is a failure there, as Gitea's own Actions report it, so
// the status never says why.
func giteaStatus(c Check) string {
	switch {
	case c.Status != "completed":
		return "pending"
	case c.Conclusion == "skipped":
		return "success"
	case runnerWord(c.Conclusion):
		return "failure"
	}
	return c.Conclusion
}

// gitlabStatus is a GitLab job's status: failed or canceled, with the
// reason in failure_reason, never a word of GitHub's.
func gitlabStatus(c Check) string {
	switch {
	case c.Status != "completed":
		return "running"
	case c.Conclusion == "failure", c.Conclusion == "timed_out", c.Conclusion == "startup_failure", c.Conclusion == "stale":
		return "failed"
	case c.Conclusion == "cancelled":
		return "canceled"
	}
	return c.Conclusion
}

// runnerWord is a GitHub conclusion that names the runner's failure.
func runnerWord(conclusion string) bool {
	return conclusion == "cancelled" || conclusion == "timed_out" || conclusion == "startup_failure" || conclusion == "stale"
}

// ciRoute serves job logs (GitHub's redirect, GitLab's trace) and GitLab's
// pipeline jobs.
func (f *Forge) ciRoute(w http.ResponseWriter, r *http.Request, rest string) {
	checks := f.checks()
	if f.Kind == "gitlab" && rest == fmt.Sprintf("/pipelines/%d/jobs", PipelineID) {
		jobs := []any{}
		for i, c := range checks {
			reason := ""
			if c.Status == "completed" && c.Conclusion != "success" && c.Conclusion != "skipped" {
				reason = c.FailureReason
				if reason == "" {
					reason = "script_failure"
				}
			}
			jobs = append(jobs, map[string]any{"id": JobID(i), "name": c.Name, "status": gitlabStatus(c),
				"web_url": fmt.Sprintf("https://%s/team/app/-/jobs/%d", f.Host, JobID(i)), "allow_failure": false,
				"failure_reason": reason})
		}
		f.paged(w, r, jobs)
		return
	}
	if f.rerunRoute(w, r, rest, checks) {
		return
	}
	var id int64
	var err error
	switch {
	case r.Method != http.MethodGet:
		err = fmt.Errorf("no such route")
	case f.Kind == "github":
		_, err = fmt.Sscanf(rest, "/actions/jobs/%d/logs", &id)
	case f.Kind == "gitlab":
		_, err = fmt.Sscanf(rest, "/jobs/%d/trace", &id)
	default:
		err = fmt.Errorf("no job logs")
	}
	i := int(id - 5000)
	if err != nil || i < 0 || i >= len(checks) {
		http.NotFound(w, r)
		return
	}
	if f.LogsForbidden {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if f.Kind == "gitlab" {
		w.Write([]byte(checks[i].Log))
		return
	}
	http.Redirect(w, r, fmt.Sprintf("https://%s/logs/%d?sig=signed", f.LogHost, id), http.StatusFound)
}

// rerunRoute serves the re-run calls: GitHub's job read (its workflow run)
// and the re-run of a run's failed jobs, and GitLab's job retry. It reports
// whether rest was one of them.
func (f *Forge) rerunRoute(w http.ResponseWriter, r *http.Request, rest string, checks []Check) bool {
	var id int64
	switch {
	case f.Kind == "github" && r.Method == http.MethodGet && scan(rest, "/actions/jobs/%d", &id):
		i := int(id - 5000)
		if i < 0 || i >= len(checks) {
			http.NotFound(w, r)
			return true
		}
		run := checks[i].Run
		if run == 0 {
			run = 1
		}
		json.NewEncoder(w).Encode(map[string]any{"id": id, "run_id": run, "name": checks[i].Name})
	case f.Kind == "github" && r.Method == http.MethodPost && scan(rest, "/actions/runs/%d/rerun-failed-jobs", &id):
		f.Reruns = append(f.Reruns, fmt.Sprintf("run %d", id))
		w.WriteHeader(http.StatusCreated)
	case f.Kind == "gitlab" && r.Method == http.MethodPost && scan(rest, "/jobs/%d/retry", &id):
		i := int(id - 5000)
		if i < 0 || i >= len(checks) {
			http.NotFound(w, r)
			return true
		}
		f.Reruns = append(f.Reruns, fmt.Sprintf("job %d", id))
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"id": id + 1000, "name": checks[i].Name, "status": "pending"})
	default:
		return false
	}
	return true
}

// scan reports whether s is exactly format with one number, stored in id.
func scan(s, format string, id *int64) bool {
	_, err := fmt.Sscanf(s, format, id)
	return err == nil && s == fmt.Sprintf(format, *id)
}

// serveLog is the host GitHub's job logs redirect to: it serves a log to a
// request without a credential, as a signed address does.
func (f *Forge) serveLog(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "" || r.Header.Get("PRIVATE-TOKEN") != "" {
		f.LogAuthorized++
	}
	var id int64
	checks := f.checks()
	_, err := fmt.Sscanf(r.URL.Path, "/logs/%d", &id)
	i := int(id - 5000)
	if err != nil || r.URL.Query().Get("sig") != "signed" || i < 0 || i >= len(checks) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	w.Write([]byte(checks[i].Log))
}

// pullLists serves a pull request's reviews and inline comments (GitHub,
// Gitea) and its notes (GitLab).
func (f *Forge) pullLists(w http.ResponseWriter, r *http.Request, p *Pull, what string) {
	user := func(name string) map[string]any { return map[string]any{"login": name} }
	switch {
	case f.Kind == "gitlab" && what == "/notes":
		notes := []any{}
		id := 600
		note := func(author, body string, at time.Time, extra map[string]any) {
			id++
			n := map[string]any{"id": id, "body": body, "author": map[string]any{"username": author},
				"created_at": at, "system": false, "type": nil}
			for k, v := range extra {
				n[k] = v
			}
			notes = append(notes, n)
		}
		for i, body := range p.Comments {
			m := p.metaOf(i)
			if p.SystemNotes {
				note("bot", "added 1 commit", m.at.Add(-time.Second), map[string]any{"system": true})
			}
			note(m.author, body, m.at, nil)
		}
		for _, rv := range p.Reviews {
			if rv.Body != "" {
				note(rv.Author, rv.Body, rv.at, nil)
			}
			for _, in := range rv.Inline {
				note(rv.Author, in.Body, rv.at, map[string]any{"type": "DiffNote",
					"position": map[string]any{"new_path": in.Path, "new_line": in.Line}})
			}
		}
		f.paged(w, r, notes)
	case f.Kind != "gitlab" && what == "/reviews":
		out := []any{}
		for i, rv := range p.Reviews {
			out = append(out, map[string]any{"id": 300 + i, "user": user(rv.Author), "body": rv.Body, "state": rv.State,
				"submitted_at": rv.at, "html_url": fmt.Sprintf("%s#pullrequestreview-%d", f.pullURL(p), 300+i),
				"comments_count": len(rv.Inline)})
		}
		f.paged(w, r, out)
	case f.Kind == "github" && what == "/comments":
		out := []any{}
		for i, rv := range p.Reviews {
			for j, in := range rv.Inline {
				out = append(out, map[string]any{"id": 400 + 10*i + j, "user": user(rv.Author), "body": in.Body,
					"path": in.Path, "line": in.Line, "created_at": rv.at})
			}
		}
		f.paged(w, r, out)
	case f.Kind == "gitea" && strings.HasPrefix(what, "/reviews/") && strings.HasSuffix(what, "/comments"):
		var i int
		if _, err := fmt.Sscanf(what, "/reviews/%d/comments", &i); err != nil || i < 300 || i-300 >= len(p.Reviews) {
			http.NotFound(w, r)
			return
		}
		rv := p.Reviews[i-300]
		out := []any{}
		for j, in := range rv.Inline {
			out = append(out, map[string]any{"id": 400 + 10*(i-300) + j, "user": user(rv.Author), "body": in.Body,
				"path": in.Path, "position": in.Line, "created_at": rv.at})
		}
		json.NewEncoder(w).Encode(out)
	default:
		http.NotFound(w, r)
	}
}

// metaOf is comment i's author and time.
func (p *Pull) metaOf(i int) meta {
	if i < len(p.meta) {
		return p.meta[i]
	}
	return meta{author: Commenter, at: t0}
}

// issueComments is a pull request's conversation comments in GitHub's and
// Gitea's shape.
func (f *Forge) issueComments(p *Pull) []any {
	out := []any{}
	for i, body := range p.Comments {
		m := p.metaOf(i)
		out = append(out, map[string]any{"id": 701 + i, "user": map[string]any{"login": m.author}, "body": body,
			"created_at": m.at, "html_url": fmt.Sprintf("%s#issuecomment-%d", f.pullURL(p), 701+i)})
	}
	return out
}

// pageOf is the page and page size a list request asks for.
func pageOf(r *http.Request, size int) (int, int) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	n, _ := strconv.Atoi(q.Get("per_page"))
	if n <= 0 {
		n, _ = strconv.Atoi(q.Get("limit"))
	}
	if n > 0 {
		size = n
	}
	return max(page, 1), size
}

// paged writes the requested page of items.
func (f *Forge) paged(w http.ResponseWriter, r *http.Request, items []any) {
	page, size := pageOf(r, 30)
	lo, hi := min(len(items), (page-1)*size), min(len(items), page*size)
	json.NewEncoder(w).Encode(items[lo:hi])
}

// issueRoute serves GitHub's and Gitea's /issues/N/labels[/L] and
// /issues/N/comments.
func (f *Forge) issueRoute(w http.ResponseWriter, r *http.Request, m []string, in map[string]any) {
	if m == nil || f.Kind == "gitlab" {
		http.NotFound(w, r)
		return
	}
	n, _ := strconv.ParseInt(m[1], 10, 64)
	p, ok := f.pulls[n]
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch {
	case m[2] == "/labels" && r.Method == http.MethodPost:
		raw, _ := in["labels"].([]any)
		for _, v := range raw {
			switch l := v.(type) {
			case string: // GitHub: names, created when unknown
				if !f.known(l) {
					f.Created = append(f.Created, l)
				}
				p.addLabel(l)
			case float64: // Gitea: IDs
				name := f.labelByID(int64(l))
				if name == "" {
					w.WriteHeader(http.StatusUnprocessableEntity)
					return
				}
				p.addLabel(name)
			}
		}
		json.NewEncoder(w).Encode([]any{})
	case strings.HasPrefix(m[2], "/labels/") && r.Method == http.MethodDelete:
		key, _ := url.PathUnescape(strings.TrimPrefix(m[2], "/labels/"))
		if f.Kind == "gitea" {
			id, _ := strconv.ParseInt(key, 10, 64)
			key = f.labelByID(id)
		}
		if !p.removeLabel(key) {
			http.NotFound(w, r)
			return
		}
		if f.Kind == "gitea" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		json.NewEncoder(w).Encode([]any{})
	case m[2] == "/comments" && r.Method == http.MethodGet:
		f.paged(w, r, f.issueComments(p))
	case m[2] == "/comments" && r.Method == http.MethodPost:
		p.post(Member, str(in, "body"))
		id := 700 + len(p.Comments)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"id":%d,"html_url":"%s#issuecomment-%d"}`, id, f.pullURL(p), id)
	default:
		http.NotFound(w, r)
	}
}

// fileCount is the count of changed files the forge reports, or -1 for none.
func (p *Pull) fileCount() int {
	if p.FileCount != nil {
		return *p.FileCount
	}
	return len(p.Files)
}

// merge serves a merge in the dialect's shape: the method and the head the
// request names must be the dialect's, and a head that is not the pull
// request's is 409 with nothing merged.
func (f *Forge) merge(w http.ResponseWriter, r *http.Request, p *Pull, in map[string]any) {
	if p.OnMerge != nil {
		p.OnMerge(p)
	}
	var sha, how string
	switch f.Kind {
	case "github":
		if r.Method != http.MethodPut {
			http.NotFound(w, r)
			return
		}
		sha, how = str(in, "sha"), str(in, "merge_method")
	case "gitea":
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		sha, how = str(in, "head_commit_id"), str(in, "Do")
	default:
		if r.Method != http.MethodPut {
			http.NotFound(w, r)
			return
		}
		sha, how = str(in, "sha"), "merge"
		if sq, _ := in["squash"].(bool); sq {
			how = "squash"
		}
	}
	switch {
	case p.State != "":
		w.WriteHeader(http.StatusMethodNotAllowed)
		w.Write([]byte(`{"message":"Pull Request is not mergeable"}`))
	case sha != "" && sha != p.head():
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"message":"Head branch was modified. Review and try the merge again."}`))
	case p.Conflict || p.Draft:
		w.WriteHeader(http.StatusMethodNotAllowed)
		w.Write([]byte(`{"message":"Pull Request is not mergeable"}`))
	case p.MergeLater:
		w.Write([]byte(`{}`))
	default:
		p.State, p.MergedBy = "merged", Merger
		p.Merged = append(p.Merged, how+" "+sha)
		switch f.Kind {
		case "github":
			w.Write([]byte(`{"sha":"fedcba9876543210fedcba9876543210fedcba98","merged":true,"message":"Pull Request successfully merged"}`))
		case "gitea":
		default:
			f.writePull(w, p)
		}
	}
}

// files serves the changed files: GitHub's and Gitea's /files, GitLab's
// /diffs, in pages, with Gitea's X-Total-Count.
func (f *Forge) files(w http.ResponseWriter, r *http.Request, p *Pull, what string) {
	if (f.Kind == "gitlab") != (what == "/diffs") {
		http.NotFound(w, r)
		return
	}
	items := []any{}
	for _, fl := range p.Files {
		if f.Kind == "gitlab" {
			old := fl.Path
			if fl.Previous != "" {
				old = fl.Previous
			}
			items = append(items, map[string]any{"old_path": old, "new_path": fl.Path, "new_file": fl.Status == "added",
				"renamed_file": fl.Status == "renamed", "deleted_file": fl.Status == "removed"})
			continue
		}
		status := fl.Status
		if f.Kind == "gitea" && status == "removed" {
			status = "deleted"
		}
		item := map[string]any{"filename": fl.Path, "status": status}
		if fl.Previous != "" {
			item["previous_filename"] = fl.Previous
		}
		items = append(items, item)
	}
	if n := p.fileCount(); f.Kind == "gitea" && n >= 0 {
		w.Header().Set("X-Total-Count", strconv.Itoa(n))
	}
	f.paged(w, r, items)
	if p.OnFiles != nil {
		p.OnFiles(p)
	}
}

// tree serves the repository's tree: GitHub's /git/trees/ID and
// /git/blobs/SHA (raw), Gitea's /contents[/DIR] listings and /git/blobs/SHA
// (base64), GitLab's /repository/tree and /repository/blobs/SHA/raw.
func (f *Forge) tree(w http.ResponseWriter, r *http.Request, rest string) {
	q := r.URL.Query()
	switch {
	case f.Kind == "github" && strings.HasPrefix(rest, "/git/trees/"):
		id, _ := url.PathUnescape(strings.TrimPrefix(rest, "/git/trees/"))
		ref, dir := id, ""
		if t, ok := f.trees[id]; ok {
			ref, dir = t[0], t[1]
		}
		es, ok := f.listing(ref, dir)
		if !ok {
			http.NotFound(w, r)
			return
		}
		out := []map[string]any{}
		for _, e := range es {
			out = append(out, map[string]any{"path": e[0], "mode": e[1], "sha": e[2]})
		}
		json.NewEncoder(w).Encode(map[string]any{"tree": out, "truncated": f.TreeTruncated})
	case f.Kind != "gitlab" && strings.HasPrefix(rest, "/git/blobs/"):
		text, ok := f.blobs[strings.TrimPrefix(rest, "/git/blobs/")]
		switch {
		case !ok:
			http.NotFound(w, r)
		case f.Kind == "github" && r.Header.Get("Accept") != "application/vnd.github.raw":
			w.WriteHeader(http.StatusUnsupportedMediaType)
		case f.Kind == "github":
			w.Write([]byte(text))
		default:
			json.NewEncoder(w).Encode(map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(text)),
				"encoding": "base64", "size": len(text)})
		}
	case f.Kind == "gitea" && (rest == "/contents" || strings.HasPrefix(rest, "/contents/")):
		dir, _ := url.PathUnescape(strings.TrimPrefix(strings.TrimPrefix(rest, "/contents"), "/"))
		es, ok := f.listing(q.Get("ref"), dir)
		if !ok {
			http.NotFound(w, r)
			return
		}
		out := []map[string]any{}
		for _, e := range es {
			t := map[string]string{ModeFile: "file", ModeLink: "symlink", ModeSubmodule: "submodule", "040000": "dir"}[e[1]]
			out = append(out, map[string]any{"name": e[0], "type": t, "sha": e[2]})
		}
		json.NewEncoder(w).Encode(out)
	case f.Kind == "gitlab" && rest == "/repository/tree":
		es, ok := f.listing(q.Get("ref"), q.Get("path"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		items := []any{}
		for _, e := range es {
			items = append(items, map[string]any{"id": e[2], "name": e[0], "mode": e[1]})
		}
		f.paged(w, r, items)
	case f.Kind == "gitlab" && strings.HasPrefix(rest, "/repository/blobs/") && strings.HasSuffix(rest, "/raw"):
		text, ok := f.blobs[strings.TrimSuffix(strings.TrimPrefix(rest, "/repository/blobs/"), "/raw")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(text))
	default:
		http.NotFound(w, r)
	}
}

// listing is directory dir of the tree at ref, as name, mode and SHA, in
// name order; false when the ref or the directory is not there.
func (f *Forge) listing(ref, dir string) ([][3]string, bool) {
	paths, ok := f.contents[ref]
	if !ok {
		return nil, false
	}
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	seen := map[string][3]string{}
	for p, e := range paths {
		rest, ok := strings.CutPrefix(p, prefix)
		if !ok {
			continue
		}
		name, below, sub := strings.Cut(rest, "/")
		if sub && below != "" {
			sha := hash("tree", ref, prefix+name)
			f.trees[sha] = [2]string{ref, prefix + name}
			seen[name] = [3]string{name, "040000", sha}
			continue
		}
		seen[name] = [3]string{name, e.mode, hash("blob", e.mode, e.text)}
	}
	if dir != "" && len(seen) == 0 {
		return nil, false
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([][3]string, 0, len(names))
	for _, n := range names {
		out = append(out, seen[n])
	}
	return out, true
}
