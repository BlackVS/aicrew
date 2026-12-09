package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/mergerule"
)

// The coordinator's merge step: merge rule A, part 2 (task 01a25ba2-e63c,
// docs/MERGE-RULE.md). An attempt whose result the coordinator accepted is
// merged by its launcher, with no model turn, when the forge-gates skill's
// `gates` answers ready at a head and mergerule.Decide answers ordinary at
// that same head; every other answer merges nothing and raises one
// escalation that names the reason, for a person. Only the coordinator's
// tick calls this step, so a worker's launcher never merges.
//
// The record of each attempt is kept in the turn state (merges), and the
// stage written before a merge call (requesting) makes every later look at
// the attempt read the pull request back before anything else: the step
// never sends two merge calls without a read between them, and records a
// merge only after it read it back from the forge.

const (
	// gatesScript is the installed forge-gates helper, under a skill
	// directory.
	gatesScript = "forge-gates/scripts/forge_gates.py"
	// mergeEvery is how often the step reads the accepted attempts.
	mergeEvery = 5 * time.Minute
	// mergeDay is how long a pull request may wait on CI or on the external
	// reviewer before it is left for a person.
	mergeDay = 24 * time.Hour
	// maxMergeRequests is how many merge calls one head gets.
	maxMergeRequests = 2
	// maxHeadMoves is how many reads in a row may find the head moved
	// before the pull request is left for a person.
	maxHeadMoves = 3
	// reviewingLabel is the external reviewer's in-progress label.
	reviewingLabel = "hands-reviewing"
)

// gatesTimeout bounds one run of the readiness check.
var gatesTimeout = 2 * time.Minute

// minGatesVersion is the first ai-skills release whose `gates` answers
// person_merge_only for an OWNER-RISK line. An answer of an older release
// looks the same when no such line is there, so the version is read from
// the installer's record beside the skill.
var minGatesVersion = semver{1, 50, 0}

// mergeKinds are the forges on which both reproducers of criterion 5 were
// observed: a merge naming a stale head merges nothing, and a tag named as
// the base branch does not shadow the branch. Any other kind is left for a
// person.
var mergeKinds = map[forge.Kind]bool{forge.GitHub: true, forge.Gitea: true}

// The stages of a merge record.
const (
	mergeWaiting    = "waiting"
	mergeRequesting = "requesting"
	mergeMerged     = "merged"
	mergeLeft       = "left"
	mergeClosed     = "closed"
)

// Who a merge read back was made by.
const (
	mergedByProduct = "product"
	mergedByOther   = "other"
)

// mergeRecord is one accepted attempt's merge, as the step last left it.
type mergeRecord struct {
	Pull      string  `json:"pull"`
	ResultSeq int64   `json:"result_seq"`
	Task      TaskRef `json:"task"`
	Worker    string  `json:"worker,omitempty"`
	// Head is the head the step answered for: the one it asked the forge
	// to merge when the stage is requesting.
	Head  string `json:"head,omitempty"`
	Stage string `json:"stage,omitempty"`
	// Code and Reason say why it was left; Key and Escalation are the
	// escalation's key and id, and Raised says aicrewd has it.
	Code       string `json:"code,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Key        string `json:"key,omitempty"`
	Escalation string `json:"escalation,omitempty"`
	Raised     bool   `json:"raised,omitempty"`
	// Requests are the merge calls made for Head, LastError the last one's
	// error.
	Requests    int       `json:"requests,omitempty"`
	RequestedAt time.Time `json:"requested_at,omitzero"`
	LastError   string    `json:"last_error,omitempty"`
	// MergeCommit and MergedBy are what the read-back found; By says
	// whether the merging account was this home's.
	MergeCommit string `json:"merge_commit,omitempty"`
	MergedBy    string `json:"merged_by,omitempty"`
	By          string `json:"by,omitempty"`
	// MovedFrom is the head a read found moved, Moves how many reads in a
	// row found it so.
	MovedFrom string    `json:"moved_from,omitempty"`
	Moves     int       `json:"moves,omitempty"`
	WaitSince time.Time `json:"wait_since,omitzero"`
	Since     time.Time `json:"since"`
}

// done says the record reads no more.
func (r *mergeRecord) done() bool {
	return r.Stage == mergeMerged || r.Stage == mergeClosed || (r.Stage == mergeLeft && r.Raised)
}

// merges is the coordinator's merge step for one tick: on its schedule it
// reads the team's accepted attempts and takes each a step further.
func (l *TurnLoop) merges(ctx context.Context, st *turnState) {
	now := l.Now()
	if !l.mergeRead.IsZero() && now.Before(l.mergeRead.Add(mergeEvery)) && !l.lastStart.After(l.mergeRead) {
		return
	}
	l.mergeRead = now
	if st.Merges == nil {
		st.Merges = map[string]*mergeRecord{}
	}
	before, _ := json.Marshal(st.Merges)
	defer func() {
		if after, _ := json.Marshal(st.Merges); string(after) != string(before) {
			if err := writeTurnState(l.Home, *st); err != nil {
				l.Log.Warn("record the merge step", "error", err.Error())
			}
		}
	}()
	open, err := l.Host.OpenAttempts(ctx)
	if err != nil {
		l.Log.Warn("the open attempts were not read for the merge step", "error", err.Error())
		return
	}
	accepted := map[string]bool{}
	for _, a := range open.Attempts {
		if a.Phase != "accepted" || a.LatestResult == nil || a.LatestResult.Kind != resultPullRequest {
			continue
		}
		accepted[a.ID] = true
		r := st.Merges[a.ID]
		if r == nil || r.ResultSeq != a.LatestResult.ResultSeq || r.Pull != a.LatestResult.Ref {
			if r != nil && r.Stage == mergeRequesting {
				// A merge call for the replaced result whose answer is not
				// read back yet: read it back, never a new call.
				l.settleOnly(ctx, a.ID+"#prev", r)
			}
			r = &mergeRecord{Pull: a.LatestResult.Ref, ResultSeq: a.LatestResult.ResultSeq, Task: a.Task,
				Worker: a.WorkerAgentID, Since: now}
			st.Merges[a.ID] = r
		}
		if !r.done() {
			l.mergeOne(ctx, st, a.ID, r)
		}
	}
	for id, r := range st.Merges {
		switch {
		case r.Stage == mergeRequesting && !accepted[id]:
			// Its attempt left the accepted ones (sent back, stopped,
			// closed): the read-back records a merge or a close, and
			// nothing else is done for it, never a new call.
			if !l.settleOnly(ctx, id, r) {
				delete(st.Merges, id)
			}
		case !accepted[id] && r.Stage != mergeRequesting:
			// Only an attempt no longer accepted, or a replaced result
			// (above), ends a record: a left record is final for its result
			// however long the result stays accepted.
			delete(st.Merges, id)
		}
	}
}

// mergeTarget is where the record's pull request is, read from the home
// and the team's binding.
type mergeTarget struct {
	Host, Path string
	Number     int64
	Kind       forge.Kind
	Token      string
	Account    string
	// External is the external review's account on the host
	// (agent.json's external_reviewer).
	External string
}

// mergeOne takes one record a step further.
func (l *TurnLoop) mergeOne(ctx context.Context, st *turnState, id string, r *mergeRecord) {
	if r.Stage == mergeLeft {
		// Left, but the escalation did not reach aicrewd: raise it again
		// with the same key.
		l.raiseMerge(ctx, id, r)
		return
	}
	t, code, why := l.mergeTarget(ctx, r)
	switch {
	case code != "" && r.Stage == mergeRequesting:
		// A merge asked and not read back is never reported as left: the
		// record waits until the pull request can be read.
		l.Log.Warn("the merge step cannot read back a merge it asked for", "attempt", id, "reason", why)
		return
	case code != "":
		l.leave(ctx, id, r, r.Head, code, why)
		return
	}
	// The binding comes before any read of the pull request, except for a
	// merge of its own the step must read back (row 20).
	if r.Stage != mergeRequesting && !l.bound(ctx, id, r, t) {
		return
	}
	c := l.forgeClient()
	if r.Stage == mergeRequesting {
		if !l.readBack(ctx, c, t, id, r) || !l.bound(ctx, id, r, t) {
			return
		}
	}
	p, err := c.GetPull(ctx, t.Host, t.Kind, t.Token, t.Path, t.Number)
	if err != nil {
		l.Log.Warn("the merge step did not read the pull request", "attempt", id, "error", err.Error())
		return
	}
	if l.settled(id, r, p, t) {
		return
	}
	if code, why := l.stopCheck(id); code != "" {
		l.leave(ctx, id, r, p.HeadCommit, code, why)
		return
	}
	worker, code, why := l.authorCheck(ctx, r, t, p)
	if code != "" {
		l.leave(ctx, id, r, p.HeadCommit, code, why)
		return
	}
	local, external, code, why := reviewAuthors(t, worker)
	if code != "" {
		l.leave(ctx, id, r, p.HeadCommit, code, why)
		return
	}
	now := l.Now()
	wait := func(why string) {
		if r.WaitSince.IsZero() {
			r.WaitSince = now
		}
		r.Stage, r.Reason = mergeWaiting, why
		if now.Sub(r.WaitSince) > mergeDay {
			l.leave(ctx, id, r, p.HeadCommit, "waiting", "still not ready after a day: "+why)
		}
	}
	base, err := c.DefaultBranch(ctx, t.Host, t.Kind, t.Token, t.Path)
	if err != nil {
		l.leave(ctx, id, r, p.HeadCommit, "base", "the repository's default branch could not be read: "+err.Error())
		return
	}
	g := l.readiness(ctx, r, local, external)
	switch g.Status {
	case "pending":
		wait("the readiness check is pending: " + g.Detail)
		return
	case "person_merge_only":
		l.leave(ctx, id, r, g.Head, "owner_risk", "a counted READY review carries an OWNER-RISK: line: a person merges")
		return
	case "not_ready":
		switch {
		case g.Failed["state"]:
			// Merged or closed since the read above: the next look reads it.
			return
		case g.Failed["draft"]:
			l.leave(ctx, id, r, g.Head, "draft", "the pull request is a draft at "+g.Head)
		case g.Failed["reviews"] && hasLabel(p.Labels, reviewingLabel) && !g.Failed["ci"]:
			wait("the external review is in progress (" + reviewingLabel + ")")
		case g.Failed["reviews"]:
			l.leave(ctx, id, r, g.Head, "reviews", "the reviews are not READY at "+g.Head+": "+g.Detail)
		default:
			l.leave(ctx, id, r, g.Head, "ci", "CI is not green at "+g.Head+": "+g.Detail)
		}
		return
	case "ready":
	default:
		l.leave(ctx, id, r, p.HeadCommit, "checker", "the readiness check could not run: "+g.Detail)
		return
	}
	d := mergerule.Decide(ctx, mergerule.ForgeReader{Client: c, Host: t.Host, Kind: t.Kind, Token: t.Token, Path: t.Path},
		t.Number)
	if d.Head == "" {
		l.leave(ctx, id, r, g.Head, "sensitive", "the decision could not be made: "+d.Reason)
		return
	}
	if d.Head != g.Head || p.HeadCommit != g.Head {
		r.MovedFrom, r.Moves = g.Head, r.Moves+1
		if r.Moves >= maxHeadMoves {
			l.leave(ctx, id, r, d.Head, "head_moving", fmt.Sprintf("the head moved during %d reads in a row", r.Moves))
			return
		}
		wait("the head moved between the reads")
		return
	}
	r.Moves = 0
	switch {
	case d.Surface == mergerule.Sensitive:
		l.leave(ctx, id, r, g.Head, "sensitive", d.Reason)
		return
	case d.Surface == mergerule.Release:
		l.leave(ctx, id, r, g.Head, "release", "release preparation: "+d.Reason)
		return
	case d.Surface != mergerule.Ordinary:
		l.leave(ctx, id, r, g.Head, "sensitive", "the decision gave no answer")
		return
	case g.Base != d.Base || d.Base != base || p.Base != base:
		l.leave(ctx, id, r, g.Head, "base", fmt.Sprintf("the pull request targets %s, not the default branch %s",
			first(g.Base, d.Base, p.Base), base))
		return
	}
	l.request(ctx, st, c, t, id, r, base, g.Head)
}

// settled records a pull request that is merged or closed already, and
// says so.
func (l *TurnLoop) settled(id string, r *mergeRecord, p forge.Pull, t mergeTarget) bool {
	switch p.State {
	case forge.PullMerged:
		r.Stage, r.MergeCommit, r.MergedBy, r.By = mergeMerged, p.MergeCommit, p.MergedBy, mergedByOther
		if r.Requests > 0 && t.Account != "" && strings.EqualFold(p.MergedBy, t.Account) {
			r.By = mergedByProduct
		}
		l.Log.Info("the merge step read the pull request as merged", "attempt", id, "pull", r.Pull, "by", r.By,
			"merge_commit", p.MergeCommit)
		return true
	case forge.PullClosed:
		r.Stage = mergeClosed
		l.Log.Info("the merge step read the pull request as closed without a merge", "attempt", id, "pull", r.Pull)
		return true
	}
	return false
}

// readBack reads a requesting record's pull request before anything else
// and says whether the step may look at it afresh.
func (l *TurnLoop) readBack(ctx context.Context, c *forge.Client, t mergeTarget, id string, r *mergeRecord) bool {
	p, err := c.GetPull(ctx, t.Host, t.Kind, t.Token, t.Path, t.Number)
	if err != nil {
		l.Log.Warn("the merge step did not read the merge back: read again later", "attempt", id, "error", err.Error())
		return false
	}
	if l.settled(id, r, p, t) {
		return false
	}
	if p.HeadCommit != r.Head {
		// Moved: nothing was merged, and the new head starts afresh.
		r.MovedFrom, r.Head, r.Requests, r.Stage = r.Head, "", 0, ""
		return true
	}
	if r.Requests >= maxMergeRequests {
		l.leave(context.WithoutCancel(ctx), id, r, r.Head, "merge_failed", "the merge failed: "+first(r.LastError, "no answer"))
		return false
	}
	return true
}

// request records the merge it is about to ask for, asks the forge to merge
// head, and reads the answer back.
func (l *TurnLoop) request(ctx context.Context, st *turnState, c *forge.Client, t mergeTarget, id string,
	r *mergeRecord, base, head string) {
	if !l.stillAccepted(ctx, id, r) {
		return
	}
	r.Stage, r.Head, r.Requests, r.RequestedAt, r.WaitSince, r.Reason = mergeRequesting, head, r.Requests+1, l.Now(),
		time.Time{}, ""
	if err := writeTurnState(l.Home, *st); err != nil {
		// Without the record a restart could not know a merge was asked.
		r.Stage, r.Requests = "", r.Requests-1
		l.Log.Warn("the merge was not asked: its record was not written", "attempt", id, "error", err.Error())
		return
	}
	m := l.mechanicsStart(mechanicsEntry{Action: "merge", Attempt: id, Key: r.Pull + "@" + head})
	p, err := c.MergePull(ctx, t.Host, t.Kind, t.Token, t.Path, t.Number, base, head)
	ans := StepAnswer{OK: err == nil}
	if err != nil {
		r.LastError = cutText(err.Error(), 300)
		ans.Error = &StepError{Code: "merge_refused", Message: r.LastError}
	}
	l.mechanicsEnd(m, ans)
	if err == nil && l.settled(id, r, p, t) {
		return
	}
	// The answer is not a merge read back: read the pull request now, as
	// the next look would first.
	if l.readBack(ctx, c, t, id, r) {
		l.Log.Warn("the merge was not done: the next look reads it again", "attempt", id, "error", r.LastError)
	}
}

// stillAccepted reads the open attempts again just before a merge call: the
// call is made only while the attempt is still accepted with the record's
// result and reference.
func (l *TurnLoop) stillAccepted(ctx context.Context, id string, r *mergeRecord) bool {
	open, err := l.Host.OpenAttempts(ctx)
	if err != nil {
		l.Log.Warn("the merge was not asked: the open attempts were not read again", "attempt", id,
			"error", err.Error())
		return false
	}
	for _, a := range open.Attempts {
		if a.ID == id && a.Phase == "accepted" && a.LatestResult != nil && a.LatestResult.Kind == resultPullRequest &&
			a.LatestResult.ResultSeq == r.ResultSeq && a.LatestResult.Ref == r.Pull {
			return true
		}
	}
	l.Log.Info("the merge was not asked: the attempt's accepted result changed during the look", "attempt", id)
	return false
}

// mergeTarget resolves the record's pull request: it must parse in the
// dialect of the home's credential for its host.
func (l *TurnLoop) mergeTarget(_ context.Context, r *mergeRecord) (mergeTarget, string, string) {
	host, err := pullHost(r.Pull)
	if err != nil {
		return mergeTarget{}, "repository", err.Error()
	}
	doc, err := readJoinedDoc(l.Home)
	if err != nil {
		return mergeTarget{}, "credential", "the home's agent.json was not read: " + err.Error()
	}
	e, tok, err := forgeTokenFor(l.Home, doc, host)
	if err != nil {
		return mergeTarget{}, "credential", err.Error()
	}
	kind := forge.Kind(e.Kind)
	t := mergeTarget{Host: host, Kind: kind, Token: tok, Account: e.Account, External: e.ExternalReviewer}
	if t.Path, t.Number, err = parsePullURL(r.Pull, kind); err != nil {
		return mergeTarget{}, "repository", err.Error()
	}
	return t, "", ""
}

// bound reads the team's projects and says whether the step may go on with
// the record: a pull request outside the binding is left, and projects that
// could not be read are read again at the next look.
func (l *TurnLoop) bound(ctx context.Context, id string, r *mergeRecord, t mergeTarget) bool {
	projects, err := l.Host.Projects(ctx)
	if err != nil {
		l.Log.Warn("the merge step did not read the team's projects: read again later", "attempt", id,
			"error", err.Error())
		return false
	}
	if code, why := l.boundTarget(projects, r, t); code != "" {
		l.leave(ctx, id, r, r.Head, code, why)
		return false
	}
	return true
}

// boundTarget leaves a pull request that is not of the repository the hub
// binds to the attempt's project, in the same forge dialect (row 20), and
// one on a forge kind where the reproducers were not observed (row 19).
// The attempt's result reference may be a text a worker's turn supplied,
// so this check, not the reference, holds the merge to the project.
func (l *TurnLoop) boundTarget(projects []TeamProject, r *mergeRecord, t mergeTarget) (string, string) {
	host, kind := t.Host, t.Kind
	var bound, access string
	for _, p := range projects {
		if p.HubID == r.Task.HubID && p.ProjectID == r.Task.ProjectID && p.Repository != nil {
			bh, bp, berr := forge.Repository(p.Repository.URL)
			if berr == nil && strings.EqualFold(bh, host) && strings.EqualFold(bp, t.Path) &&
				forge.Kind(p.Repository.Kind) == kind {
				bound, access = bp, p.Repository.Access
			}
		}
	}
	if bound == "" {
		return "repository", fmt.Sprintf("%s is not a pull request of the repository the hub binds to project %s",
			r.Pull, r.Task.ProjectID)
	}
	if access != "write" {
		return "repository", fmt.Sprintf("the hub binds %s to project %s with access %q, not write: a person merges",
			bound, r.Task.ProjectID, access)
	}
	if !mergeKinds[kind] {
		return "forge_kind", fmt.Sprintf("the product's merge is not observed on %s: a person merges", kind)
	}
	return "", ""
}

// pullShapes are a pull request's URL path in each dialect: the
// repository's path, then the number.
var pullShapes = map[forge.Kind]*regexp.Regexp{
	forge.GitHub: regexp.MustCompile(`^/([^/]+/[^/]+)/pull/([1-9][0-9]{0,9})$`),
	forge.Gitea:  regexp.MustCompile(`^/([^/]+/[^/]+)/pulls/([1-9][0-9]{0,9})$`),
	forge.GitLab: regexp.MustCompile(`^/([^/]+(?:/[^/]+)+)/-/merge_requests/([1-9][0-9]{0,9})$`),
}

// parsePullURL reads a pull request's repository path and number from its
// https URL in kind's dialect.
func parsePullURL(u string, kind forge.Kind) (string, int64, error) {
	rest, ok := strings.CutPrefix(u, "https://")
	_, p, found := strings.Cut(rest, "/")
	re := pullShapes[kind]
	if !ok || !found || re == nil || strings.ContainsAny(rest, "?#@") {
		return "", 0, fmt.Errorf("%q is not a %s pull request URL", u, kind)
	}
	m := re.FindStringSubmatch("/" + p)
	if m == nil {
		return "", 0, fmt.Errorf("%q is not a %s pull request URL", u, kind)
	}
	for _, seg := range strings.Split(m[1], "/") {
		if seg == "." || seg == ".." {
			return "", 0, fmt.Errorf("%q is not a %s pull request URL", u, kind)
		}
	}
	n, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil {
		return "", 0, fmt.Errorf("%q is not a %s pull request URL", u, kind)
	}
	return m[1], n, nil
}

// authorCheck leaves a pull request whose author is not the attempt's
// worker's account on the host (row 13); it returns that account.
func (l *TurnLoop) authorCheck(ctx context.Context, r *mergeRecord, t mergeTarget, p forge.Pull) (string, string, string) {
	account, err := l.memberAccount(ctx, r.Worker, t.Host)
	switch {
	case err != nil:
		return "", "author", "the worker's forge account was not read: " + err.Error()
	case account == "":
		return "", "author", fmt.Sprintf("worker %s has no forge account on %s", r.Worker, t.Host)
	case !strings.EqualFold(account, p.Author):
		return "", "author", fmt.Sprintf("the pull request was opened by %q, not by the worker's account %q", p.Author,
			account)
	}
	return account, "", ""
}

// reviewAuthors are the accounts whose reviews `gates` counts, on every
// forge kind: the local review is the worker's or this home's, and the
// external one only the configured external reviewer's, which must be an
// account no member of the team holds. Without explicit lists GitHub's
// checker would trust any collaborator, the worker's account included, as
// the external review's author.
func reviewAuthors(t mergeTarget, worker string) ([]string, string, string, string) {
	switch {
	case t.External == "":
		return nil, "", "reviewer", fmt.Sprintf("the external review's author on %s is not configured: agent.json's "+
			"forge.%s.external_reviewer is empty (join --reviewer %s=ACCOUNT sets it)", t.Host, t.Host, t.Host)
	case strings.EqualFold(t.External, worker), strings.EqualFold(t.External, t.Account):
		return nil, "", "reviewer", fmt.Sprintf("the external reviewer configured for %s (%q) is an account of this "+
			"team: configure the external reviewer's own account (join --reviewer %s=ACCOUNT)", t.Host, t.External, t.Host)
	}
	local := []string{worker}
	if t.Account != "" && !strings.EqualFold(t.Account, worker) {
		local = append(local, t.Account)
	}
	return local, t.External, "", ""
}

// stopCheck leaves an attempt this launcher asked to stop (stops.go): the
// open attempts do not show a requested stop, and a stopped attempt is
// never merged.
func (l *TurnLoop) stopCheck(id string) (string, string) {
	stops, err := readStops(l.Home)
	switch {
	case err != nil:
		return "stopped", "this home's record of the stops it asked for was not read: " + err.Error()
	case !stops[id].IsZero():
		return "stopped", fmt.Sprintf("the coordinator asked attempt %s to stop at %s, after its result was accepted",
			id, stops[id].UTC().Format(time.RFC3339))
	}
	return "", ""
}

// settleOnly reads back the pull request of a requesting record that is no
// longer the accepted attempt's current one: it records a merge or a close
// and says to keep the record; otherwise the record is to be dropped. It
// never asks for a merge. A read that fails keeps the record for the next
// look.
func (l *TurnLoop) settleOnly(ctx context.Context, id string, r *mergeRecord) bool {
	t, code, why := l.mergeTarget(ctx, r)
	if code != "" {
		l.Log.Warn("the merge step dropped a merge it asked for and cannot read back", "attempt", id, "reason", why)
		return false
	}
	p, err := l.forgeClient().GetPull(ctx, t.Host, t.Kind, t.Token, t.Path, t.Number)
	if err != nil {
		l.Log.Warn("the merge step did not read back a merge it asked for", "attempt", id, "error", err.Error())
		return true
	}
	if l.settled(id, r, p, t) {
		return true
	}
	l.Log.Info("the merge step dropped its record: the attempt's accepted result changed", "attempt", id,
		"pull", r.Pull)
	return false
}

// gatesAnswer is what the step reads of `gates`: the status, the head and
// base it answered for, the checks that failed (or are pending) and their
// detail. Status is "" when the check could not run, with Detail saying why.
type gatesAnswer struct {
	Status, Head, Base, Detail string
	Failed                     map[string]bool
}

var headShape = regexp.MustCompile(`^[0-9a-f]{40}$`)

// readiness runs `gates` for the record's pull request with the delivery
// check's review authors.
func (l *TurnLoop) readiness(ctx context.Context, r *mergeRecord, local []string, external string) gatesAnswer {
	bad := func(f string, a ...any) gatesAnswer { return gatesAnswer{Detail: fmt.Sprintf(f, a...)} }
	if why := l.gatesVersion(); why != "" {
		return bad("%s", why)
	}
	var extra []string
	for _, a := range local {
		extra = append(extra, "--review-author", "local="+a)
	}
	extra = append(extra, "--review-author", "external="+external)
	out := l.runSkill(ctx, skillCall{Script: gatesScript, What: "the readiness check", Args: []string{"gates", "--pr", r.Pull},
		Pull: r.Pull, Extra: extra, Timeout: gatesTimeout})
	switch {
	case out.Stopped:
		return bad("the launcher stopped during the check")
	case out.Unread != "":
		return bad("%s", out.Unread)
	case out.Fault != "":
		return bad("%s", out.Fault)
	}
	return parseGates(out.Raw, out.Code, out.Stderr)
}

// parseGates reads gates' answer. Only an exit code that matches its status
// is an answer, and a ready one names a full head and a base branch.
func parseGates(raw []byte, code int, stderr string) gatesAnswer {
	var v struct {
		Status string `json:"status"`
		PR     *struct {
			HeadSHA    string  `json:"head_sha"`
			BaseBranch *string `json:"base_branch"`
		} `json:"pr"`
		Checks []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
			Detail string `json:"detail"`
		} `json:"checks"`
	}
	tail := ""
	if stderr != "" {
		tail = ": " + cutText(stderr, 300)
	}
	if err := json.Unmarshal(raw, &v); err != nil || v.Status == "" {
		return gatesAnswer{Detail: fmt.Sprintf("the readiness check exited %d without an answer that parses%s", code, tail)}
	}
	want := map[string]int{"ready": 0, "not_ready": 3, "pending": 4, "person_merge_only": 5}
	if c, ok := want[v.Status]; !ok || c != code {
		return gatesAnswer{Detail: fmt.Sprintf("the readiness check exited %d with the status %q%s", code,
			cutText(v.Status, 40), tail)}
	}
	a := gatesAnswer{Status: v.Status, Failed: map[string]bool{}}
	if v.PR != nil {
		a.Head = strings.ToLower(v.PR.HeadSHA)
		if v.PR.BaseBranch != nil {
			a.Base = *v.PR.BaseBranch
		}
	}
	var details []string
	for _, c := range v.Checks {
		if c.Status != "passed" {
			a.Failed[c.Name] = true
			d := c.Name + " " + c.Status
			if c.Detail != "" {
				d += " (" + cutText(c.Detail, 200) + ")"
			}
			details = append(details, d)
		}
	}
	a.Detail = strings.Join(details, "; ")
	if a.Status == "ready" && (!headShape.MatchString(a.Head) || a.Base == "") {
		return gatesAnswer{Detail: "the readiness check's answer names no full head or no base branch"}
	}
	return a
}

// gatesVersion says why the installed forge-gates is not one whose answer
// the step can use, or "": its installer's record beside it names a release
// from minGatesVersion on.
func (l *TurnLoop) gatesVersion() string {
	for _, d := range skillDirs("claude", l.Home) {
		p := filepath.Join(d, filepath.FromSlash(gatesScript))
		if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(d, ".ai-skills.json"))
		if err != nil {
			return fmt.Sprintf("the forge-gates installation in %s has no readable version record; ai-skills %s or "+
				"later is needed: the operator upgrades the skills in this home", d, minGatesVersion)
		}
		var m struct {
			Version string   `json:"version"`
			Skills  []string `json:"skills"`
		}
		v, dev, ok := semver{}, false, false
		if json.Unmarshal(raw, &m) == nil {
			v, dev, ok = parseVersion(m.Version)
		}
		// The installer writes the version of the run and the skills that run
		// installed: a run that installed other skills leaves an older
		// forge-gates under a newer version.
		if !slices.Contains(m.Skills, "forge-gates") {
			return fmt.Sprintf("the version record in %s does not list forge-gates among the skills it installed, so "+
				"the installed forge-gates is of an unknown release; ai-skills %s or later is needed: the operator "+
				"installs forge-gates in this home", d, minGatesVersion)
		}
		if !ok || dev || v.less(minGatesVersion) {
			return fmt.Sprintf("the forge-gates installation in %s is ai-skills %q; %s or later is needed, whose "+
				"gates answers an OWNER-RISK line: the operator upgrades the skills in this home", d,
				cutText(m.Version, 40), minGatesVersion)
		}
		return ""
	}
	return "the forge-gates skill's script " + gatesScript + " is not installed"
}

// leave records that the pull request is left for a person and raises the
// escalation once for the attempt, the result, the head and the reason.
func (l *TurnLoop) leave(ctx context.Context, id string, r *mergeRecord, head, code, why string) {
	r.Stage, r.Code, r.Reason, r.Head = mergeLeft, code, cutText(why, 1000), head
	// The result is in the key: a new accepted result raises its own
	// escalation even at a head, or with no head, an answered one named.
	r.Key = fmt.Sprintf("merge:%s:%d:%s:%s", id, r.ResultSeq, first(head, "unknown"), code)
	r.Raised, r.Escalation = false, ""
	l.Log.Info("the merge step left the pull request for a person", "attempt", id, "pull", r.Pull, "reason", code)
	l.raiseMerge(ctx, id, r)
}

// raiseMerge raises a left record's escalation under its key; aicrewd
// answers a repeat as a replay.
func (l *TurnLoop) raiseMerge(ctx context.Context, id string, r *mergeRecord) {
	body, _ := json.Marshal(map[string]any{
		"task":     r.Task,
		"category": "merge",
		"urgency":  "today",
		"question": cutText(fmt.Sprintf("The launcher did not merge attempt %s's pull request %s: %s. Will a person "+
			"merge it?", id, r.Pull, r.Reason), maxStuckQuestion),
		"context": cutText(fmt.Sprintf("Pull request: %s\nHead: %s\nReason code: %s\nMerge rule A leaves this pull "+
			"request for a person (docs/MERGE-RULE.md).", r.Pull, first(r.Head, "unknown"), r.Code), maxStuckContext),
		"options": []map[string]string{
			{"option": "merge it yourself",
				"consequence": "a person merges it on the forge; the delivery check then runs as for any merge"},
			{"option": "send it back",
				"consequence": "the coordinator returns the attempt for rework"},
		},
		"recommendation": "merge it yourself",
	})
	m := l.mechanicsStart(mechanicsEntry{Action: "escalate", Attempt: id, Key: r.Key})
	ans := l.Host.Do(ctx, StepCall{Version: 1, Op: "escalate", Body: body, Key: r.Key})
	defer func() {
		m.Escalation = r.Escalation
		l.mechanicsEnd(m, ans)
	}()
	switch {
	case ans.OK:
		var e struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(ans.Result, &e) == nil {
			r.Escalation = e.ID
		}
	case ans.Error != nil && ans.Error.Code == "idempotency_conflict":
	default:
		l.Log.Warn("the merge step's escalation was not raised: tried again later", "attempt", id,
			"error", stepRefusal(ans))
		return
	}
	r.Raised = true
}

// forgeClient is the forge client the step uses.
func (l *TurnLoop) forgeClient() *forge.Client {
	if l.Forge != nil {
		return l.Forge
	}
	return forge.NewClient()
}

func hasLabel(labels []string, name string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, name) {
			return true
		}
	}
	return false
}
