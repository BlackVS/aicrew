// Package gatecheck is the hub's gate check (docs/DESIGN-HOST-BOUNDARY.md,
// sections 11 and 12; aicrew task 01a2607b-34f3, built in two parts, the
// first of them task 01a27382-0d6b). For an attempt, its project's bound
// repository and its pull request, it reads every gate G1 to G14 itself: the
// forge's with the hub's own forge identity, the store's from what aicrewd's
// store holds of the attempt, and the board's through the hub's peer reads.
// Each gate answers pass, fail, unknown or person with one fixed sentence,
// and the whole answer is "merge" only when every gate passes at one head H.
// Nothing a member's host reports is an input, and nothing is written to the
// forge, the store or the board.
//
// The fault model: one report or step of a member's host, or one forge
// action of a member's identity, never makes the hub decide for a head whose
// gates it did not read itself. An outage or a refusal of the forge is
// unknown and never passes.
package gatecheck

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/forgeident"
	"github.com/BlackVS/aicrew/internal/mergerule"
	"github.com/BlackVS/aicrew/internal/store"
)

// The values of a gate.
const (
	Pass    = "pass"
	Fail    = "fail"
	Unknown = "unknown"
	Person  = "person"
)

// The gates.
const (
	GateIdentity  = "G1 identity"
	GateAttempt   = "G2 accepted result"
	GatePull      = "G3 pull request"
	GateState     = "G4 state and head"
	GateBase      = "G5 base branch"
	GateRule      = "G6 base rule"
	GateExternal  = "G7 external review"
	GateInternal  = "G8 internal review"
	GateArchitect = "G9 architect review"
	GateSize      = "G10 size"
	GateCI        = "G11 CI"
	GateMergeRule = "G12 merge rule A"
	GateStop      = "G13 no stop"
	GateOneHead   = "G14 one head"
)

// Order is every gate, once each, in the order of an answer.
var Order = []string{GateIdentity, GateAttempt, GatePull, GateState, GateBase, GateRule, GateExternal, GateInternal,
	GateArchitect, GateSize, GateCI, GateMergeRule, GateStop, GateOneHead}

// The whole answer's words. Merge is every gate passing at one head;
// otherwise the first of person, unknown and fail that any gate holds.
const (
	Merge = "merge"
)

// HubCheck is the check the base branch's rule requires from the hub's
// application, and the one the merge posts at H. G11 never counts it when
// it is bound to the hub's own application.
const HubCheck = "hub-gate"

// Identities gives one use of a project's forge identity
// (forgeident.Keeper).
type Identities interface {
	Use(ctx context.Context, projectID, host string) (forgeident.Use, error)
}

// Request names what is checked: the project, the repository the hub binds
// it to and a pull request in it. Head is H when the caller names one, and
// "" to take H from the hub's own read of the pull request: an accepted
// result names no head (the coordinator's accept covers the attempt's
// result, not a commit), so the route reads H from the forge, and a head
// pushed after the accept is held only by the gates judged at H. Attempt is
// what aicrewd's store holds of the attempt; nil checks the forge gates
// alone, and the store and board gates then read unknown. Number may be 0
// only with an attempt: no pull request is known for it yet.
type Request struct {
	ProjectID string
	Forge     forge.Kind
	Host      string
	Path      string
	Number    int64
	Head      string
	Attempt   *Attempt
}

// Result is one gate's answer.
type Result struct {
	Gate  string `json:"gate"`
	Value string `json:"value"`
	Text  string `json:"text"`
}

// Answer is the whole answer for one head: the repository, the pull request
// and H once, the answer's word, and every gate in Order. Head is "" when H
// was not read.
type Answer struct {
	Repository string   `json:"repository"`
	Number     int64    `json:"number"`
	Head       string   `json:"head"`
	Answer     string   `json:"answer"`
	Results    []Result `json:"results"`
}

// Checker reads the gates with the hub's identity, aicrewd's store record
// of the attempt and the hub's peer reads.
type Checker struct {
	IDs    Identities
	Client *forge.Client
	// Board is the hub's peer reads; nil reads every board gate as unknown.
	Board Board
	// Decide is merge rule A's decision; nil is mergerule.Decide. Tests
	// replace it to answer without a forge's tree.
	Decide func(ctx context.Context, r mergerule.Reader, n int64) mergerule.Decision
}

// headShape is a full commit SHA: 40 hexadecimal digits, or 64 on a
// SHA-256 repository.
var headShape = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// ErrRequest is a request the check cannot be made for: an error to the
// caller, never a gate's answer.
var ErrRequest = errors.New("not a gate check request")

// The texts of a gate that was not read.
const (
	notReadIdentity = "not read: the hub's forge identity is not usable"
	notReadPull     = "not read: the pull request is not open at the requested head"
	notReadNoPull   = "not read: no pull request is known for the attempt"
)

// Check reads every gate of this part for r and answers them in Order.
func (c *Checker) Check(ctx context.Context, r Request) (Answer, error) {
	switch {
	case r.Head != "" && !headShape.MatchString(r.Head):
		return Answer{}, fmt.Errorf("%w: the head %q is not a full commit SHA", ErrRequest, r.Head)
	case r.ProjectID == "", r.Host == "", r.Path == "":
		return Answer{}, fmt.Errorf("%w: a project, a host and a repository path are required", ErrRequest)
	case r.Number < 0, r.Number == 0 && r.Attempt == nil:
		return Answer{}, fmt.Errorf("%w: the pull request number %d is not positive", ErrRequest, r.Number)
	case r.Forge != forge.GitHub && r.Forge != forge.Gitea && r.Forge != forge.GitLab:
		return Answer{}, fmt.Errorf("%w: the forge %q is not one aicrew reads", ErrRequest, r.Forge)
	}
	// Every read of the check is strict: it follows no redirect, and it
	// takes a JSON answer only whole and unambiguous (forge.Client.Strict).
	// A redirected, oversized or ambiguous answer is unreadable.
	reads := *c
	reads.Client = forge.HubClient(c.Client)
	a := &answer{res: map[string]Result{}}
	k := &check{Checker: &reads, r: r, a: a}
	k.run(ctx)
	out := a.done()
	out.Repository, out.Number, out.Head = r.Path, r.Number, k.r.Head
	return out, nil
}

// answer collects the results.
type answer struct {
	res map[string]Result
}

func (a *answer) set(gate, value, format string, args ...any) {
	a.res[gate] = Result{Gate: gate, Value: value, Text: fmt.Sprintf(format, args...)}
}

// rest answers every gate that has no answer yet as not read.
func (a *answer) rest(text string) {
	for _, g := range Order {
		if _, done := a.res[g]; !done {
			a.res[g] = Result{Gate: g, Value: Unknown, Text: text}
		}
	}
}

func (a *answer) has(gate string) bool {
	_, ok := a.res[gate]
	return ok
}

// done is every gate in Order and the answer's word: merge when every gate
// passed, else the first of person, unknown and fail any gate holds.
func (a *answer) done() Answer {
	out := Answer{Answer: Merge}
	seen := map[string]bool{}
	for _, g := range Order {
		r, ok := a.res[g]
		if !ok {
			r = Result{Gate: g, Value: Unknown, Text: "not read"}
		}
		seen[r.Value] = true
		out.Results = append(out.Results, r)
	}
	for _, v := range []string{Fail, Unknown, Person} {
		if seen[v] {
			out.Answer = v
		}
	}
	return out
}

// check is one run of the gates.
type check struct {
	*Checker
	r    Request
	a    *answer
	use  forgeident.Use
	pull forge.Pull
	def  string
	rule *forge.HubRule
}

// run reads the gates: the store's first, then the forge's, the board's at
// H, and G14 last, so that a head that moved at any time during the check
// is seen.
func (k *check) run(ctx context.Context) {
	k.stored()
	if k.r.Number == 0 {
		// A G2 the store's read already decided keeps its value and reason:
		// an attempt that is not accepted keeps its own. An accept that named
		// no head the hub checked is left for a person whether or not a pull
		// request is known yet (branch).
		switch {
		case k.a.has(GateAttempt):
		case k.r.Attempt != nil && k.r.Attempt.AcceptedHead == "":
			k.a.set(GateAttempt, Person, acceptNoHead, k.r.Attempt.ID, k.r.ProjectID)
		default:
			k.a.set(GateAttempt, Fail, "no pull request is known for attempt %s yet", k.r.Attempt.ID)
		}
		k.a.rest(notReadNoPull)
		return
	}
	if !k.identity(ctx) {
		k.a.rest(notReadIdentity)
		return
	}
	if !k.pullRequest(ctx) {
		k.a.rest(notReadPull)
		return
	}
	k.branch()
	k.base(ctx)
	k.baseRule(ctx)
	k.ci(ctx)
	k.mergeRule(ctx)
	k.boardGates(ctx)
	k.oneHead(ctx)
}

// identity is G1, but for the author row, which G3's read answers.
func (k *check) identity(ctx context.Context) bool {
	r := k.r
	u, err := k.IDs.Use(ctx, r.ProjectID, r.Host)
	switch {
	case errors.Is(err, forgeident.ErrNoIdentity):
		k.a.set(GateIdentity, Person, "the hub has no forge identity for project %s: the operator sets it with aicrew forge-identity set, "+
			"and a person merges until then", r.ProjectID)
		return false
	case err != nil:
		k.a.set(GateIdentity, Unknown, "%s", strings.TrimPrefix(err.Error(), forgeident.ErrUnknown.Error()+": "))
		return false
	case u.Kind != r.Forge:
		k.a.set(GateIdentity, Unknown, "the forge identity of project %s is for %s %s, not the repository's %s %s",
			r.ProjectID, u.Identity.Forge, u.Identity.Host, r.Forge, r.Host)
		return false
	}
	k.use = u
	id := u.Identity
	if id.Kind == store.IdentityApp {
		k.a.set(GateIdentity, Pass, "the hub's forge identity for project %s is usable (app %d, installation %d)",
			r.ProjectID, id.AppID, id.InstallationID)
		return true
	}
	login, err := k.Client.CurrentUser(ctx, r.Host, r.Forge, u.Token)
	switch {
	case refused(err):
		k.a.set(GateIdentity, Unknown, "the forge refused the hub's token for account %s", id.Account)
		return false
	case errors.Is(err, forge.ErrUnreachable):
		k.a.set(GateIdentity, Unknown, "the forge did not answer the hub's current-user read")
		return false
	case err != nil:
		k.a.set(GateIdentity, Unknown, "the forge's current-user answer names no account")
		return false
	case !strings.EqualFold(login, id.Account):
		k.a.set(GateIdentity, Unknown, "the hub's token belongs to account %s, not to the identity's account %s", shown(login), id.Account)
		return false
	}
	k.a.set(GateIdentity, Pass, "the hub's forge identity for project %s is usable (account %s)", r.ProjectID, id.Account)
	return true
}

// refused is a read the forge refused: 401, 403 or 404.
func refused(err error) bool {
	return errors.Is(err, forge.ErrRejected) || errors.Is(err, forge.ErrForbidden) || errors.Is(err, forge.ErrNotFound)
}

// pullRequest is G3, G4 and G1's author row, from one read of the pull
// request. It reports whether the pull request is open at H.
func (k *check) pullRequest(ctx context.Context) bool {
	r := k.r
	p, err := k.Client.HubPull(ctx, r.Host, r.Forge, k.use.Token, r.Path, r.Number)
	if err != nil && k.use.Identity.Kind == store.IdentityToken {
		k.a.set(GateIdentity, Unknown, "the author of pull request %d was not read, so it is not known to be another account than the hub's own", r.Number)
	}
	switch {
	case errors.Is(err, forge.ErrNotFound):
		k.a.set(GatePull, Unknown, "the forge shows no pull request %d in %s to the hub's identity", r.Number, r.Path)
	case refused(err):
		k.a.set(GatePull, Unknown, "the forge refused the hub's read of pull request %d in %s", r.Number, r.Path)
	case errors.Is(err, forge.ErrUnreachable):
		k.a.set(GatePull, Unknown, "the forge did not answer the read of pull request %d in %s", r.Number, r.Path)
	case err != nil:
		k.a.set(GatePull, Unknown, "the forge's answer for pull request %d in %s could not be read", r.Number, r.Path)
	}
	if err != nil {
		k.a.set(GateState, Unknown, notReadPull)
		return false
	}
	k.pull = p
	if id := k.use.Identity; id.Kind == store.IdentityToken && strings.EqualFold(p.Author, id.Account) {
		k.a.set(GateIdentity, Person, "pull request %d was opened by the hub's own account %s", r.Number, id.Account)
	}
	switch {
	case p.HeadRepository == "":
		k.a.set(GatePull, Unknown, "the forge names no repository for pull request %d's head", r.Number)
	case !sameRepository(r.Forge, p.HeadRepository, r.Path):
		k.a.set(GatePull, Person, "pull request %d's head is in %s, not in %s", r.Number, shown(p.HeadRepository), r.Path)
	default:
		k.a.set(GatePull, Pass, "pull request %d is in %s", r.Number, r.Path)
	}
	// With no head asked for, H is the forge's head whenever it is a full
	// SHA, also when G4 fails, so the answer names the head the hub read.
	if r.Head == "" && headShape.MatchString(p.HeadCommit) {
		k.r.Head = p.HeadCommit
	}
	switch {
	case p.State == forge.PullMerged:
		k.a.set(GateState, Fail, "pull request %d is already merged", r.Number)
	case p.State != forge.PullOpen:
		k.a.set(GateState, Fail, "pull request %d is closed", r.Number)
	case p.Draft:
		k.a.set(GateState, Fail, "pull request %d is a draft", r.Number)
	case !headShape.MatchString(p.HeadCommit):
		k.a.set(GateState, Unknown, "the forge gave pull request %d no full head commit", r.Number)
	case r.Head == "":
		k.a.set(GateState, Pass, "pull request %d is open at %s", r.Number, p.HeadCommit)
		return true
	case p.HeadCommit != r.Head:
		k.a.set(GateState, Fail, "pull request %d is at %s, not at %s: the result is for another head", r.Number, p.HeadCommit, r.Head)
	default:
		k.a.set(GateState, Pass, "pull request %d is open at %s", r.Number, r.Head)
		return true
	}
	return false
}

// sameRepository compares repository paths: GitHub and Gitea name them
// without regard to case, and on GitLab GetPull gives the path itself for
// the same project.
func sameRepository(k forge.Kind, a, b string) bool {
	if k == forge.GitLab {
		return a == b
	}
	return strings.EqualFold(a, b)
}

// base is G5.
func (k *check) base(ctx context.Context) {
	r := k.r
	def, err := k.Client.DefaultBranch(ctx, r.Host, r.Forge, k.use.Token, r.Path)
	switch {
	case errors.Is(err, forge.ErrNoDefaultBranch):
		k.a.set(GateBase, Unknown, "the forge's answer names no default branch of %s", r.Path)
		return
	case err != nil:
		k.a.set(GateBase, Unknown, "the forge did not give the default branch of %s", r.Path)
		return
	}
	k.def = def
	if k.pull.Base != def {
		k.a.set(GateBase, Person, "pull request %d targets %s, not the default branch %s", r.Number, shown(k.pull.Base), shown(def))
		return
	}
	k.a.set(GateBase, Pass, "pull request %d targets the default branch %s", r.Number, shown(def))
}

// baseRule is G6.
func (k *check) baseRule(ctx context.Context) {
	r := k.r
	if k.def == "" {
		k.a.set(GateRule, Unknown, "not read: the default branch of %s is not known", r.Path)
		return
	}
	if r.Forge != forge.GitHub {
		k.a.set(GateRule, Unknown, "the base rule read with the hub's identity is not observed on %s", r.Forge)
		return
	}
	id := k.use.Identity
	if id.Kind == store.IdentityToken {
		typ, err := k.Client.RepositoryOwnerType(ctx, r.Host, k.use.Token, r.Path)
		switch {
		case err != nil:
			k.a.set(GateRule, Unknown, "the owner of %s could not be read", r.Path)
		case typ == "User":
			k.a.set(GateRule, Person, "a token identity cannot hold %s: GitHub offers a personal account's repository no rule that restricts who can merge", r.Path)
		default:
			k.a.set(GateRule, Unknown, "a token identity on an organization's repository is not observed")
		}
		return
	}
	hr := k.Client.ReadHubRule(ctx, r.Host, k.use.Token, r.Path, k.def, HubCheck, id.AppID)
	k.rule = &hr
	switch hr.Value {
	case forge.Present:
		k.a.set(GateRule, Pass, "the check %s is required on %s, bound to the hub's application %d, for everyone", HubCheck, shown(k.def), id.AppID)
	case forge.Finding:
		k.a.set(GateRule, Person, "%s", hr.Text)
	default:
		k.a.set(GateRule, Unknown, "%s", hr.Text)
	}
}

// ci is G11.
func (k *check) ci(ctx context.Context) {
	r := k.r
	if r.Forge != forge.GitHub {
		k.a.set(GateCI, Unknown, "CI's own identity on %s is not observed", r.Forge)
		return
	}
	if k.def == "" {
		k.a.set(GateCI, Unknown, "not read: the default branch of %s is not known", r.Path)
		return
	}
	appID := int64(0)
	if k.use.Identity.Kind == store.IdentityApp {
		appID = k.use.Identity.AppID
	}
	if k.rule == nil {
		hr := k.Client.ReadHubRule(ctx, r.Host, k.use.Token, r.Path, k.def, HubCheck, appID)
		k.rule = &hr
	}
	if !k.rule.Complete {
		k.a.set(GateCI, Unknown, "the checks the rule of %s requires could not all be read", shown(k.def))
		return
	}
	runs, err := k.Client.CheckRunsAt(ctx, r.Host, k.use.Token, r.Path, r.Head)
	var statuses []forge.CommitStatus
	if err == nil {
		statuses, err = k.Client.StatusesAt(ctx, r.Host, k.use.Token, r.Path, r.Head)
	}
	switch {
	case errors.Is(err, forge.ErrOtherHead):
		k.a.set(GateCI, Unknown, "the CI results read for %s name another commit", r.Head)
		return
	case err != nil:
		k.a.set(GateCI, Unknown, "the CI results at %s could not be read", r.Head)
		return
	}
	value, text := judgeCI(k.rule.Required, runs, statuses, appID, r.Head)
	k.a.set(GateCI, value, "%s", text)
}

// judgeCI is G11's cell for the required checks, the check runs and the
// commit statuses at head. hubApp is the hub's application, 0 for a token
// identity. The first of unknown and fail, in the order the checks are
// read, is the answer; pass needs none.
func judgeCI(required []forge.RequiredCheck, runs []forge.CheckRun, statuses []forge.CommitStatus, hubApp int64, head string) (string, string) {
	type key struct {
		name string
		app  int64
	}
	var unknown, fail string
	note := func(v *string, format string, a ...any) {
		if *v == "" {
			*v = fmt.Sprintf(format, a...)
		}
	}
	hubs := func(name string, app int64) bool { return name == HubCheck && hubApp > 0 && app == hubApp }
	// succeeded counts the runs, other than the hub's own hub-gate, that
	// completed with success: with none, nothing at H was tested, even when
	// every run was skipped or neutral.
	succeeded := 0
	for _, run := range runs {
		if !hubs(run.Name, run.AppID) && run.Status == "completed" && run.Conclusion == "success" {
			succeeded++
		}
	}
	isRequired := map[key]bool{}
	for _, rc := range required {
		if rc.Bound && hubs(rc.Name, rc.AppID) {
			// The merge posts it after the answer.
			isRequired[key{rc.Name, rc.AppID}] = true
			continue
		}
		if !rc.Bound {
			note(&unknown, "the required check %s names no bound application, so its source is not known", shown(rc.Name))
			continue
		}
		if isRequired[key{rc.Name, rc.AppID}] {
			continue
		}
		isRequired[key{rc.Name, rc.AppID}] = true
		found := false
		for _, run := range runs {
			if run.Name != rc.Name || run.AppID != rc.AppID {
				continue
			}
			found = true
			switch {
			case run.Status != "completed":
				note(&unknown, "the required check %s is still running at %s", shown(rc.Name), head)
			case run.Conclusion != "success":
				note(&fail, "the required check %s completed %s at %s", shown(rc.Name), orNone(run.Conclusion), head)
			}
		}
		if !found {
			note(&fail, "the required check %s has no run at %s from application %d yet", shown(rc.Name), head, rc.AppID)
		}
	}
	for _, run := range runs {
		if isRequired[key{run.Name, run.AppID}] {
			continue
		}
		switch {
		case run.Status != "completed":
			note(&unknown, "the check run %s (application %d) is still running at %s", shown(run.Name), run.AppID, head)
		case run.Conclusion == "success", run.Conclusion == "skipped", run.Conclusion == "neutral":
		default:
			note(&fail, "the check run %s (application %d) completed %s at %s", shown(run.Name), run.AppID, orNone(run.Conclusion), head)
		}
	}
	// A commit status is never an input to pass: CI's own identity on
	// GitHub is the check runs. So a pending one is ignored, and the hub
	// promises nothing about one that fails later; a failing one fails.
	for _, s := range statuses {
		if s.State == "failure" || s.State == "error" {
			note(&fail, "the commit status %s is %s at %s", shown(s.Context), s.State, head)
		}
	}
	switch {
	case unknown != "":
		return Unknown, unknown
	case fail != "":
		return Fail, fail
	case succeeded == 0:
		return Fail, "no CI result at " + head + " yet"
	}
	return Pass, "every required check passed at " + head + " from its own application, and no other check run failed"
}

// orNone is a run's conclusion as shown, or "with no conclusion".
func orNone(s string) string {
	if s == "" {
		return "with no conclusion"
	}
	return shown(s)
}

// shown is a forge-given string as a sentence repeats it back
// (forge.Shown): quoted, escaped and cut to forge.MaxShown characters. The
// hub's own values (the project, an application ID, the request's path,
// number and head) are not forge-given and need none.
func shown(s string) string { return forge.Shown(s) }

// mergeRule is G12.
func (k *check) mergeRule(ctx context.Context) {
	r := k.r
	decide := k.Decide
	if decide == nil {
		decide = mergerule.Decide
	}
	d := decide(ctx, mergerule.ForgeReader{Client: k.Client, Host: r.Host, Kind: r.Forge, Token: k.use.Token, Path: r.Path}, r.Number)
	switch {
	case d.Head != "" && d.Head != r.Head:
		k.a.set(GateMergeRule, Unknown, "merge rule A read the files at %s, not at %s", shown(d.Head), r.Head)
	case d.Surface == mergerule.Ordinary && d.Head == r.Head:
		k.a.set(GateMergeRule, Pass, "merge rule A: ordinary at %s", r.Head)
	case d.Surface == mergerule.Ordinary:
		k.a.set(GateMergeRule, Unknown, "merge rule A named no head for its decision")
	default:
		k.a.set(GateMergeRule, Person, "merge rule A: %s at %s (%s)", d.Surface, r.Head, shown(d.Reason))
	}
}

// oneHead is G14: the pull request read once more at the end, which must
// still be open, not a draft, at H and on the base the check read.
func (k *check) oneHead(ctx context.Context) {
	r := k.r
	p, err := k.Client.HubPull(ctx, r.Host, r.Forge, k.use.Token, r.Path, r.Number)
	switch {
	case err != nil:
		k.a.set(GateOneHead, Unknown, "the pull request could not be read again at the end of the check")
	case p.HeadCommit != r.Head:
		k.a.set(GateOneHead, Unknown, "the head moved during the check, from %s to %s", r.Head, shown(p.HeadCommit))
	case p.Base != k.pull.Base:
		k.a.set(GateOneHead, Unknown, "the pull request was retargeted during the check, from %s to %s", shown(k.pull.Base), shown(p.Base))
	case p.State != forge.PullOpen || p.Draft:
		k.a.set(GateOneHead, Unknown, "pull request %d is no longer open and ready at the end of the check", r.Number)
	default:
		k.a.set(GateOneHead, Pass, "every gate was read at %s", r.Head)
	}
}
