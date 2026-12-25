package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/BlackVS/aicrew/internal/forge"
)

// Pull requests with the home's own forge credential (pilot finding
// 2026-10-11). A member pushes its branch with the clone's credential
// helper; `aicrew-agent forge pr` opens, reads, labels and comments on the
// pull request with the same credential, read through agent.json as the
// helper reads it. The token is read in this process only: it never
// appears in an argument, the output or an error, and the forge client
// never sends it to another host. No other forge client is a member's.

// PullAPI is what `forge pr` asks of a forge; forge.Client is the real one.
type PullAPI interface {
	DefaultBranch(ctx context.Context, host string, k forge.Kind, token, path string) (string, error)
	OpenPull(ctx context.Context, host string, k forge.Kind, token, path string, p forge.NewPull) (forge.Pull, error)
	FindOpenPull(ctx context.Context, host string, k forge.Kind, token, path, head, base, account string) (forge.Pull, bool, error)
	GetPull(ctx context.Context, host string, k forge.Kind, token, path string, n int64) (forge.Pull, error)
	AddLabels(ctx context.Context, host string, k forge.Kind, token, path string, n int64, labels []string) error
	RemoveLabels(ctx context.Context, host string, k forge.Kind, token, path string, n int64, labels []string) error
	CommentPull(ctx context.Context, host string, k forge.Kind, token, path string, n int64, body string) (forge.Comment, error)
	ReadyPull(ctx context.Context, host string, k forge.Kind, token, path string, n int64) (forge.Pull, error)
	GetPullStatus(ctx context.Context, host string, k forge.Kind, token, path string, n int64) (forge.PullStatus, error)
	GetPullContent(ctx context.Context, host string, k forge.Kind, token, path string, n int64) (forge.Pull, forge.PullContent, error)
}

// ForgePR is the home and repository one `forge pr` command acts in.
type ForgePR struct {
	Home string
	// Repository is the repository's clone URL; empty means the `origin`
	// of the git checkout in Dir.
	Repository string
	// Dir is the checkout the command runs in: its origin names the
	// repository and its branch the head of a new pull request. Empty means
	// the working directory.
	Dir string
	API PullAPI
	// Git runs git; nil means the git on PATH.
	Git GitRunner
	// Step calls the home's launcher; nil means CallStep.
	Step func(ctx context.Context, home string, call StepCall) (StepAnswer, error)
}

// PullReport is what a `forge pr` command did. It never carries a secret.
type PullReport struct {
	Host       string     `json:"host"`
	Repository string     `json:"repository"`
	Account    string     `json:"account"`
	Pull       forge.Pull `json:"pull"`
	// Existing says that open opened nothing: Pull was open already, from
	// the same branch into the same base and by the home's own account.
	Existing bool           `json:"existing,omitempty"`
	Comment  *forge.Comment `json:"comment,omitempty"`
	// Content is the pull request's checks and comments, which show reads.
	Content *forge.PullContent `json:"content,omitempty"`
	// Watch says whether the launcher watches the pull request for forge
	// events, or why not.
	Watch string `json:"watch,omitempty"`
}

// MaxPullText bounds a pull request's body or a comment read from a file.
const MaxPullText = 256 << 10

// ReadPullText reads a body file, or standard input for "-": UTF-8 text of
// at most MaxPullText bytes. A file in home's creds/, by any path or link,
// is refused unread: what this command reads, it posts.
func ReadPullText(home, name string, stdin io.Reader) (string, error) {
	r := stdin
	if name != "-" {
		if inCreds(home, name) {
			return "", errors.New("the body file is in this home's creds/: a credential is never posted")
		}
		f, err := os.Open(name)
		if err != nil {
			return "", err
		}
		defer f.Close()
		r = f
	}
	raw, err := io.ReadAll(io.LimitReader(r, MaxPullText+1))
	if err != nil {
		return "", err
	}
	if len(raw) > MaxPullText {
		return "", fmt.Errorf("the text is larger than %d KiB", MaxPullText>>10)
	}
	s := string(raw)
	if !utf8.ValidString(s) {
		return "", errors.New("the text is not UTF-8")
	}
	return s, nil
}

// inCreds reports whether name, with its links resolved, is inside home's
// creds/.
func inCreds(home, name string) bool {
	resolve := func(p string) (string, bool) {
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", false
		}
		r, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return "", false
		}
		return r, true
	}
	// A path that does not resolve names no file: the open that follows
	// fails on its own.
	file, ok := resolve(name)
	creds, credsOK := resolve(filepath.Join(home, "creds"))
	if !ok || !credsOK {
		return false
	}
	rel, err := filepath.Rel(creds, file)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// redacted replaces a forge token in what RedactForgeTokens returns.
const redacted = "[a forge credential]"

// RedactForgeTokens replaces in s every forge token home records, for any
// host. `forge pr` passes everything it prints through it, so an input that
// carried a token and was quoted before any check could refuse it (a file
// name, a host) still never shows the token. A text it cannot redact is
// WithheldNotice (loadRedactor).
func RedactForgeTokens(home, s string) string { return homeRedactor(home).forge(s) }

// RedactForgeOutput is RedactForgeTokens, and false when s was withheld.
func RedactForgeOutput(home, s string) (string, bool) {
	r := homeRedactor(home)
	return r.forge(s), !r.withheld
}

// errHoldsToken refuses a text that carries the host's token.
var errHoldsToken = errors.New("the text contains this home's forge credential: a credential is never posted")

// pullTarget is the repository a command acts on and the home's credential
// for its host, held only in memory.
type pullTarget struct {
	host, path string
	entry      forgeEntry
	token      string
}

func (f *ForgePR) git(ctx context.Context, args ...string) (string, error) {
	run := f.Git
	if run == nil {
		run = execGit
	}
	dir := f.Dir
	if dir == "" {
		dir = "."
	}
	out, err := run(ctx, dir, gitEnv, args...)
	return strings.TrimSpace(out), err
}

// target resolves the repository and reads the home's credential for its
// host.
func (f *ForgePR) target(ctx context.Context) (pullTarget, error) {
	repo := f.Repository
	if repo == "" {
		var err error
		if repo, err = f.git(ctx, "remote", "get-url", "origin"); err != nil || repo == "" {
			return pullTarget{}, errors.New("this directory is not a checkout with an origin: run the command in your " +
				"worktree, or pass --repository REPO_URL")
		}
	}
	host, path, err := forge.Repository(repo)
	if err != nil {
		return pullTarget{}, err
	}
	doc, _, err := readAgentDoc(f.Home)
	if err != nil {
		return pullTarget{}, err
	}
	e, tok, err := forgeTokenFor(f.Home, doc, host)
	if err != nil {
		return pullTarget{}, err
	}
	if !forge.Kind(e.Kind).Valid() {
		return pullTarget{}, fmt.Errorf("agent.json records no forge dialect for %s: provision the credential again "+
			"with `aicrew-agent join --cred %s=FILE` for the home %s", host, host, f.Home)
	}
	t := pullTarget{host: host, path: path, entry: e, token: tok}
	if t.holds(path) {
		return pullTarget{}, errHoldsToken
	}
	return t, nil
}

// holds reports whether any of texts contains the token. Every input a
// command takes is checked with it as soon as the token is read, before an
// error could quote the input or a request could send it.
func (t pullTarget) holds(texts ...string) bool {
	for _, s := range texts {
		if strings.Contains(s, t.token) {
			return true
		}
	}
	return false
}

func (t pullTarget) report(p forge.Pull) PullReport {
	return PullReport{Host: t.host, Repository: t.path, Account: t.entry.Account, Pull: p}
}

func (t pullTarget) kind() forge.Kind { return forge.Kind(t.entry.Kind) }

// OpenPull is the options of `forge pr open`.
type OpenPull struct {
	Title, Body string
	// Head is the branch to merge; empty means the checkout's branch.
	Head string
	// Base is the branch to merge into; empty means the repository's
	// default branch.
	Base  string
	Draft bool
}

// openedAnyway is what an open whose outcome is not known adds to its error.
const openedAnyway = "; the forge may have opened it all the same: run the same command again, and it answers with that pull request"

// Open opens a pull request from the head branch, which the member pushed,
// into the base branch. When the forge refuses it because one exists, as
// after an open whose answer came too late, the member's own open pull
// request from that branch into that base is the answer, unchanged.
func (f *ForgePR) Open(ctx context.Context, o OpenPull) (PullReport, error) {
	if strings.TrimSpace(o.Title) == "" {
		return PullReport{}, errors.New("--title must not be empty")
	}
	if strings.ContainsAny(o.Title, "\r\n") {
		return PullReport{}, errors.New("--title must be one line")
	}
	t, err := f.target(ctx)
	if err != nil {
		return PullReport{}, err
	}
	if t.holds(o.Title, o.Body, o.Head, o.Base) {
		return PullReport{}, errHoldsToken
	}
	if o.Head == "" {
		if o.Head, err = f.git(ctx, "symbolic-ref", "--quiet", "--short", "HEAD"); err != nil || o.Head == "" {
			return PullReport{}, errors.New("this checkout is on no branch: pass --head BRANCH")
		}
		if t.holds(o.Head) {
			return PullReport{}, errHoldsToken
		}
	}
	if o.Base == "" {
		if o.Base, err = f.API.DefaultBranch(ctx, t.host, t.kind(), t.token, t.path); err != nil {
			return PullReport{}, fmt.Errorf("read %s's default branch on %s: %w", t.path, t.host, err)
		}
	}
	for _, b := range []string{o.Head, o.Base} {
		if !branchShape.MatchString(b) || strings.Contains(b, "..") {
			return PullReport{}, fmt.Errorf("%q is not a branch name", b)
		}
	}
	if o.Head == o.Base {
		return PullReport{}, fmt.Errorf("the head and the base are both %s: open the pull request from your own branch", o.Head)
	}
	p, err := f.API.OpenPull(ctx, t.host, t.kind(), t.token, t.path,
		forge.NewPull{Title: o.Title, Body: o.Body, Head: o.Head, Base: o.Base, Draft: o.Draft})
	existing := false
	if err != nil {
		err = fmt.Errorf("open a pull request from %s into %s on %s: %w", o.Head, o.Base, t.host, err)
		var se *forge.StatusError
		switch {
		case errors.Is(err, forge.ErrUnreachable) || errors.Is(err, forge.ErrNotJSON):
			return PullReport{}, fmt.Errorf("%w%s", err, openedAnyway)
		case !errors.As(err, &se) || (se.Code != http.StatusConflict && se.Code != http.StatusUnprocessableEntity):
			return PullReport{}, err
		}
		var lookErr error
		if p, existing, lookErr = f.API.FindOpenPull(ctx, t.host, t.kind(), t.token, t.path, o.Head, o.Base, t.entry.Account); lookErr != nil {
			return PullReport{}, fmt.Errorf("%w; whether your own is open already was not found out: %v", err, lookErr)
		}
		if !existing {
			return PullReport{}, err
		}
	}
	rep := t.report(p)
	rep.Existing = existing
	rep.Watch = f.watch(ctx, t, p.Number)
	return rep, nil
}

// Show reads pull request n with its content: the checks of its head
// commit, a failed job's log excerpt, and its comments with their bodies
// (docs/DESIGN-TURNS.md, section 4.1).
func (f *ForgePR) Show(ctx context.Context, n int64) (PullReport, error) {
	t, err := f.target(ctx)
	if err != nil {
		return PullReport{}, err
	}
	if n <= 0 {
		return PullReport{}, errors.New("--pr must be a pull request number")
	}
	p, content, err := f.API.GetPullContent(ctx, t.host, t.kind(), t.token, t.path, n)
	if err != nil {
		return PullReport{}, fmt.Errorf("read pull request %d of %s on %s: %w", n, t.path, t.host, err)
	}
	rep := t.report(p)
	rep.Content = &content
	rep.Watch = f.watch(ctx, t, n)
	return rep, nil
}

func (f *ForgePR) show(ctx context.Context, t pullTarget, n int64) (PullReport, error) {
	if n <= 0 {
		return PullReport{}, errors.New("--pr must be a pull request number")
	}
	p, err := f.API.GetPull(ctx, t.host, t.kind(), t.token, t.path, n)
	if err != nil {
		return PullReport{}, fmt.Errorf("read pull request %d of %s on %s: %w", n, t.path, t.host, err)
	}
	return t.report(p), nil
}

// Label adds labels to pull request n, or removes them, and reads it back.
// Only labels the repository defines are added: none is created.
func (f *ForgePR) Label(ctx context.Context, n int64, add bool, labels []string) (PullReport, error) {
	if len(labels) == 0 {
		return PullReport{}, errors.New("name at least one label")
	}
	t, err := f.target(ctx)
	if err != nil {
		return PullReport{}, err
	}
	if t.holds(labels...) {
		return PullReport{}, errHoldsToken
	}
	for _, l := range labels {
		if strings.TrimSpace(l) == "" || len(l) > 100 || strings.ContainsAny(l, ",\r\n\t") {
			return PullReport{}, fmt.Errorf("%q is not a label: one line, no comma, at most 100 bytes", l)
		}
	}
	if n <= 0 {
		return PullReport{}, errors.New("--pr must be a pull request number")
	}
	verb := "add"
	if add {
		err = f.API.AddLabels(ctx, t.host, t.kind(), t.token, t.path, n, labels)
	} else {
		verb = "remove"
		err = f.API.RemoveLabels(ctx, t.host, t.kind(), t.token, t.path, n, labels)
	}
	if err != nil {
		return PullReport{}, fmt.Errorf("%s labels on pull request %d of %s on %s: %w", verb, n, t.path, t.host, err)
	}
	return f.showWatched(ctx, t, n)
}

// Comment posts body on pull request n. A body that is a review is
// refused: one the product's reader counts as a review (forge.ReadReview),
// one a member meant as a review (reviewLike), and one holding a review's
// header line on any line, which the skill set's readers count
// (shownHeader). A review goes through Review, which writes its header.
func (f *ForgePR) Comment(ctx context.Context, n int64, body string) (PullReport, error) {
	if strings.TrimSpace(body) == "" {
		return PullReport{}, errors.New("the comment is empty")
	}
	if bareCR(body) {
		return PullReport{}, errBareCR("the comment")
	}
	if h, _, _ := forge.ReadReview(body, ""); h != nil {
		return PullReport{}, errCountedByComment
	}
	if reviewLike(body) {
		return PullReport{}, errReviewByComment
	}
	if n := shownHeader(body); n > 0 {
		return PullReport{}, headerShown(n, "the comment", "they would count the comment as a review; post a "+
			"review with `aicrew-agent forge pr review --pr N --body-file FILE`")
	}
	t, err := f.target(ctx)
	if err != nil {
		return PullReport{}, err
	}
	if t.holds(body) {
		return PullReport{}, errHoldsToken
	}
	rep, err := f.show(ctx, t, n)
	if err != nil {
		return PullReport{}, err
	}
	c, err := f.API.CommentPull(ctx, t.host, t.kind(), t.token, t.path, n, body)
	if err != nil {
		return PullReport{}, fmt.Errorf("comment on pull request %d of %s on %s: %w", n, t.path, t.host, err)
	}
	rep.Comment = &c
	rep.Watch = f.watch(ctx, t, n)
	return rep, nil
}

// Ready marks pull request n ready for review and merge: GitHub's draft
// flag and any draft prefix of its title are dropped (forge.ReadyPull).
func (f *ForgePR) Ready(ctx context.Context, n int64) (PullReport, error) {
	t, err := f.target(ctx)
	if err != nil {
		return PullReport{}, err
	}
	if n <= 0 {
		return PullReport{}, errors.New("--pr must be a pull request number")
	}
	p, err := f.API.ReadyPull(ctx, t.host, t.kind(), t.token, t.path, n)
	if err != nil {
		return PullReport{}, fmt.Errorf("mark pull request %d of %s on %s ready: %w", n, t.path, t.host, err)
	}
	rep := t.report(p)
	rep.Watch = f.watch(ctx, t, n)
	return rep, nil
}

// showWatched reads pull request n and reports it to the launcher.
func (f *ForgePR) showWatched(ctx context.Context, t pullTarget, n int64) (PullReport, error) {
	rep, err := f.show(ctx, t, n)
	if err != nil {
		return PullReport{}, err
	}
	rep.Watch = f.watch(ctx, t, n)
	return rep, nil
}

// The watch's answers.
const (
	WatchOn          = "watched: a change that needs your decision reaches your inbox as an action.needed message with its content"
	watchNoLauncher  = "not watched: no launcher runs for this home"
	watchUnavailable = "not watched: "
	// watchEnded is a merged or closed pull request, which the launcher
	// reports and then stops watching (01a1301d-55e3).
	watchEnded = "not watched: it is "
)

// watch reports pull request n's status, read after the command, to aicrewd
// through the home's launcher: the baseline its forge events are measured
// from (forgewatch.go). It never fails the command: it says why the pull
// request is not watched instead.
func (f *ForgePR) watch(ctx context.Context, t pullTarget, n int64) string {
	st, err := f.API.GetPullStatus(ctx, t.host, t.kind(), t.token, t.path, n)
	if err != nil {
		return watchUnavailable + "read its status: " + err.Error()
	}
	o := observation(t.host, t.path, st)
	o.Baseline = true
	body, _ := json.Marshal(o)
	step := f.Step
	if step == nil {
		step = CallStep
	}
	ans, err := step(ctx, f.Home, StepCall{Op: "watch-pull", Body: body})
	switch {
	case errors.Is(err, ErrNoLauncher):
		return watchNoLauncher
	case err != nil:
		return watchUnavailable + err.Error()
	case !ans.OK && ans.Error != nil:
		return watchUnavailable + ans.Error.Message
	case !ans.OK:
		return watchUnavailable + "the launcher refused it"
	case st.State != forge.PullOpen:
		return watchEnded + st.State
	}
	return WatchOn
}
