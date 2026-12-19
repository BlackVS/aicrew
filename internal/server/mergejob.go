package server

// The merge on the hub (aicrew task 01a2607b-3504; docs/MERGE-RULE.md,
// docs/DESIGN-HOST-BOUNDARY.md section 11): aicrewd merges an accepted
// attempt's ordinary pull request itself when its own gate check answers
// merge at a head, with the project's forge identity, and leaves every
// other one to a person with one escalation. The job's record is in
// aicrewd's store (merge_jobs), written before every forge action whose
// answer could be lost:
//
//   - "requesting" is written, after the store's own last check of the
//     accept (BeginMergeCall), before the merge call; a record found in it
//     is read back from the forge before anything else, and never gets a
//     second call without a read between them;
//   - "merged" is written only from a read-back, which also reads whether
//     the head is in the base branch, so a head merged through another pull
//     request or pushed by a person is merged, never "not merged";
//   - on GitHub the hub's bound check is set green at the head only after
//     the decision is recorded and immediately before the call, and the
//     intent to withdraw it stays in the record until a read shows it is no
//     longer green.
//
// Only GitHub is served: on Gitea and GitLab the gate check never answers
// merge, and the job leaves the pull request to a person.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/forgeident"
	"github.com/BlackVS/aicrew/internal/gatecheck"
	"github.com/BlackVS/aicrew/internal/store"
)

const (
	// MergeEvery is how often the job reads the accepted attempts.
	MergeEvery = 5 * time.Minute
	// mergeDay is how long a pull request may wait on a gate before it is
	// left for a person.
	mergeDay = 24 * time.Hour
	// maxMergeCalls is how many merge calls one head gets.
	maxMergeCalls = 2
	// maxHeadMoves is how many looks in a row may find the head moved.
	maxHeadMoves = 3
	// mergeBudget bounds one look at one record.
	mergeBudget = 2 * time.Minute
)

// runMerges is the job's loop.
func (s *Server) runMerges(ctx context.Context) {
	tick := time.NewTicker(s.mergeEvery)
	defer tick.Stop()
	for {
		s.mergeTick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.mergeKick:
		}
	}
}

// kickMerges wakes the merge job; a wake already pending is enough.
func (s *Server) kickMerges() {
	select {
	case s.mergeKick <- struct{}{}:
	default:
	}
}

type mergeKey struct {
	attempt string
	seq     int64
}

// mergeTick takes every accepted attempt's record, and every record whose
// attempt is no longer accepted, a step further.
func (s *Server) mergeTick(ctx context.Context) {
	w, err := s.store.MergeWork(ctx, store.ReconcilerCaller())
	if err != nil {
		s.log.Warn("the merge job did not read its work", "error", err.Error())
		return
	}
	jobs := map[mergeKey]store.MergeJob{}
	for _, j := range w.Jobs {
		jobs[mergeKey{j.AttemptID, j.ResultSeq}] = j
	}
	for _, c := range w.Accepted {
		k := mergeKey{c.Attempt.ID, c.ResultSeq}
		j, ok := jobs[k]
		delete(jobs, k)
		if !ok {
			j = store.MergeJob{AttemptID: c.Attempt.ID, ResultSeq: c.ResultSeq, TeamID: c.Attempt.TeamID, State: store.MergeChecking}
		}
		if j.Final() {
			continue
		}
		lctx, cancel := context.WithTimeout(ctx, mergeBudget)
		m := &merger{s: s, a: c.Attempt, j: j, reported: c.PullNumber}
		m.step(lctx)
		cancel()
	}
	for _, j := range jobs {
		a, ok := w.Attempts[j.AttemptID]
		if !ok {
			s.log.Warn("the merge job did not read an attempt it has a record of", "attempt", j.AttemptID)
			continue
		}
		lctx, cancel := context.WithTimeout(ctx, mergeBudget)
		m := &merger{s: s, a: a, j: j}
		m.orphan(lctx)
		cancel()
	}
}

// merger is one look at one record.
type merger struct {
	s *Server
	a store.Attempt
	j store.MergeJob
	t *mergeTarget
	// reported is the pull request the attempt reported, 0 when none.
	reported int64
	// out is why this look could not go on, when a forge action failed: the
	// look then counts as waiting (stall).
	out *outage
	// def is the repository's default branch, once this look read it.
	def string
}

// outage is a forge action that failed: last is recorded as the record's
// last error, day is the reason it is left with after a day.
type outage struct{ last, day string }

func (m *merger) fail(last, day string) { m.out = &outage{last: last, day: day} }

func (m *merger) unread(why string) {
	m.fail("the pull request was not read: "+why, "the pull request was not read for a day: "+why)
}

// mergeTarget is the attempt's repository on GitHub with the project's
// forge identity.
type mergeTarget struct {
	host, path string
	token      string
	app        int64
	identity   store.ForgeIdentity
	client     *forge.Client
	bound      forge.BoundCheck
}

// target reads the forge identity once per look. code and why say why the
// product cannot act on this repository.
func (m *merger) target(ctx context.Context) (t *mergeTarget, code, why string) {
	if m.t != nil {
		return m.t, "", ""
	}
	host, path, err := forge.Repository(m.a.Repository.URL)
	switch {
	case err != nil:
		return nil, "repository", fmt.Sprintf("attempt %s records no repository the hub reads", m.a.ID)
	case forge.Kind(m.a.Repository.Kind) != forge.GitHub:
		return nil, "forge_kind", notGitHub(m.a)
	case m.s.forgeIDs == nil:
		return nil, "identity", "the hub's forge identities are not open"
	}
	u, err := m.s.forgeIDs.Use(ctx, m.a.Task.ProjectID, host)
	switch {
	case errors.Is(err, forgeident.ErrNoIdentity):
		return nil, "identity", fmt.Sprintf("the hub has no forge identity for project %s: the operator sets it "+
			"with aicrew forge-identity set before the product merges anything there, and a person merges this "+
			"pull request", m.a.Task.ProjectID)
	case err != nil:
		return nil, "identity", fmt.Sprintf("the hub's forge identity for project %s could not be used: %s",
			m.a.Task.ProjectID, forge.Shown(err.Error()))
	case u.Kind != forge.GitHub:
		return nil, "identity", fmt.Sprintf("the hub's forge identity for project %s is not a GitHub identity", m.a.Task.ProjectID)
	}
	c := forge.HubClient(m.s.gateForge)
	m.t = &mergeTarget{host: host, path: path, token: u.Token, app: u.Identity.AppID,
		identity: u.Identity, client: c, bound: m.s.boundCheck(c, u.Identity.AppID)}
	return m.t, "", ""
}

func notGitHub(a store.Attempt) string {
	return fmt.Sprintf("the product merges only on GitHub, and %s is a %s repository: a person merges", a.Repository.URL,
		a.Repository.Kind)
}

// hubAccount is the account under which the forge shows what the hub's
// identity id did; an app's login is read from the forge.
func (s *Server) hubAccount(ctx context.Context, id store.ForgeIdentity) (string, error) {
	if s.forgeIDs == nil {
		return "", errors.New("the hub's forge identities are not open")
	}
	return s.forgeIDs.Account(ctx, id)
}

// boundCheck is the hub's bound check through c.
func (s *Server) boundCheck(c *forge.Client, app int64) forge.BoundCheck {
	if s.bound != nil {
		return s.bound(c, app)
	}
	return forge.BoundCheckOf(c, gatecheck.HubCheck, app)
}

func (m *merger) put(ctx context.Context) bool {
	j, err := m.s.store.PutMergeJob(context.WithoutCancel(ctx), store.ReconcilerCaller(), m.j)
	if err != nil {
		m.s.log.Warn("the merge job did not record its step", "attempt", m.j.AttemptID, "error", err.Error())
		return false
	}
	m.j = j
	return true
}

// step is one look at an accepted attempt's record (the table's columns
// S1 to S7).
func (m *merger) step(ctx context.Context) {
	// A pending withdrawal that fails ends the look, but for a left record,
	// whose read-back still records a person's merge or close (E4).
	if m.j.CheckState == store.CheckWithdraw && !m.withdraw(ctx) && m.j.State != store.MergeLeft {
		m.stall(ctx)
		return
	}
	if m.j.Final() {
		// A merged or closed record whose withdrawal just ended.
		return
	}
	if m.a.AcceptedPull == 0 {
		m.noPull(ctx)
		return
	}
	// The pull request the accept read is the record's, whatever was
	// reported after it; a new accept of the result with a number puts it on
	// a record that had none (E1, E4).
	numbered := m.j.PullNumber != m.a.AcceptedPull
	m.j.PullNumber = m.a.AcceptedPull
	// Every look reads first what the forge shows of a known pull request:
	// a merge or a close by anyone, in any state (E3, E4, E6).
	if !m.readBack(ctx) {
		m.stall(ctx)
		return
	}
	if m.j.State == store.MergeLeft {
		switch {
		case m.j.EscalationID == "":
			m.leave(ctx, m.j.Code, m.j.Reason)
		case numbered:
			m.put(ctx)
		}
		return
	}
	if m.j.State == store.MergeRequesting && m.j.Calls >= maxMergeCalls {
		m.leave(ctx, "merge_failed", "the merge failed: "+first(m.j.LastError, "the forge gave no answer"))
		return
	}
	// The product merges only on GitHub: on another forge the gate check
	// never answers merge, and the pull request goes to a person at once,
	// not after a day of waiting.
	if forge.Kind(m.a.Repository.Kind) != forge.GitHub {
		m.leave(ctx, "forge_kind", notGitHub(m.a))
		return
	}
	ans, _, err := m.gate()(ctx, store.ReconcilerCaller(), m.a.ID)
	if err != nil {
		var gr *gateRefusal
		if errors.As(err, &gr) {
			m.leave(ctx, "gate", "the hub's gate check could not run: "+gr.msg)
			return
		}
		m.wait(ctx, "the hub's gate check could not run: "+err.Error())
		return
	}
	if ans.Head != "" && m.j.Head != "" && ans.Head != m.j.Head {
		m.j.Moves++
		if m.j.CheckState == store.CheckSet && !m.withdraw(ctx) {
			m.stall(ctx)
			return
		}
		if m.j.Moves >= maxHeadMoves {
			m.j.Head = ans.Head
			m.leave(ctx, "head_moving", fmt.Sprintf("the head moved during %d looks in a row", m.j.Moves))
			return
		}
	} else if ans.Head != "" && ans.Head == m.j.Head {
		m.j.Moves = 0
	}
	if ans.Head != "" {
		m.j.Head, m.j.Repository = ans.Head, ans.Repository
	}
	switch ans.Answer {
	case gatecheck.Merge:
		m.merge(ctx, ans)
	case gatecheck.Person:
		m.leave(ctx, "person", personText(ans))
	default:
		m.wait(ctx, notYetText(ans))
	}
}

// noPull is the record of an accept that read no pull request: it is left
// for a person at its first look, with one escalation. It names no number
// and no head, takes none from a later report and reads no pull request
// back; a person's merge is recorded by the delivery check. The reason is
// the gate check's own where it answers person, for example a missing forge
// identity, else that the accept names no pull request.
func (m *merger) noPull(ctx context.Context) {
	if m.j.State == store.MergeLeft {
		if m.j.EscalationID == "" {
			m.leave(ctx, m.j.Code, m.j.Reason)
		}
		return
	}
	m.j.PullNumber, m.j.Head = 0, ""
	code, why := "no_pull", "the accept names no pull request the hub read"
	if forge.Kind(m.a.Repository.Kind) != forge.GitHub {
		code, why = "forge_kind", notGitHub(m.a)
	} else if ans, _, err := m.gate()(ctx, store.ReconcilerCaller(), m.a.ID); err == nil && ans.Answer == gatecheck.Person {
		code, why = "person", personText(ans)
	}
	m.leave(ctx, code, why)
}

// gate is the hub's gate check, or a test's.
func (m *merger) gate() func(context.Context, store.Caller, string) (gatecheck.Answer, store.Attempt, error) {
	if m.s.gateFn != nil {
		return m.s.gateFn
	}
	return m.s.gateAnswer
}

// merge is S3 to S5 at the answer's head: the decision recorded, the bound
// check set, the store's last check and the call.
func (m *merger) merge(ctx context.Context, ans gatecheck.Answer) {
	t, code, why := m.target(ctx)
	if code != "" {
		m.leave(ctx, code, why)
		return
	}
	// A new check is never set over a pending withdrawal, or over a check
	// at another head: that one is withdrawn first, and a withdrawal that
	// fails ends the look.
	if (m.j.CheckState == store.CheckWithdraw || m.j.CheckState == store.CheckSet && m.j.CheckHead != ans.Head) &&
		!m.withdraw(ctx) {
		m.stall(ctx)
		return
	}
	// The wait ends when the record enters decided from a gate's wait; a
	// look that finds it decided, signalled or requesting already keeps the
	// count, so an outage of the steps after the decision counts from its
	// first look, and a gate that passes again does not reset it.
	if m.j.State == store.MergeChecking || m.j.State == store.MergeWaiting {
		m.j.WaitSince = time.Time{}
	}
	m.j.State, m.j.Code, m.j.Reason = store.MergeDecided, "", ""
	if !m.put(ctx) {
		return
	}
	// A recorded intent is not a set check: a set that failed, or a stop
	// after the intent, leaves it not green, and the merge would be refused.
	need := m.j.CheckState != store.CheckSet
	if !need {
		green, err := t.bound.Green(ctx, t.host, t.token, t.path, ans.Head)
		if err != nil {
			why := forge.Shown(err.Error())
			m.fail("the bound check was not read: "+why, "the hub's check could not be read for a day: "+why)
			m.stall(ctx)
			return
		}
		need = !green
	}
	if need {
		// The intent is written first: a set whose answer is lost is
		// withdrawn by the record if the merge does not follow.
		m.j.CheckHead, m.j.CheckState = ans.Head, store.CheckSet
		if !m.put(ctx) {
			return
		}
		if err := t.bound.Set(ctx, t.host, t.token, t.path, ans.Head); err != nil {
			why := forge.Shown(err.Error())
			m.fail("the bound check was not set: "+why, "the hub's check could not be set for a day: "+why)
			m.stall(ctx)
			return
		}
	}
	m.j.State = store.MergeSignalled
	if !m.put(ctx) {
		return
	}
	base, ok := m.defaultBranch(ctx, t)
	if !ok {
		m.stall(ctx)
		return
	}
	// The account the hub merges under is read before the call and written
	// with it, so the read-back needs no other read to say whose merge it
	// is. An account that cannot be read makes no call.
	account, err := m.s.hubAccount(ctx, t.identity)
	if err != nil {
		why := forge.Shown(err.Error())
		m.fail("the hub's own account was not read: "+why, "the hub's own account could not be read for a day: "+why)
		m.stall(ctx)
		return
	}
	m.j.HubAccount = account
	j, err := m.s.store.BeginMergeCall(context.WithoutCancel(ctx), store.ReconcilerCaller(), m.j)
	switch {
	case errors.Is(err, store.ErrMergeNoLonger):
		// The accept changed since the check: the next look checks again.
		m.j.State = store.MergeChecking
		if m.withdraw(ctx) {
			m.put(ctx)
		}
		return
	case err != nil:
		m.s.log.Warn("the merge job did not record its merge call", "attempt", m.j.AttemptID, "error", err.Error())
		return
	}
	m.j = j
	m.s.log.Info("the merge job asks the forge to merge", "attempt", m.j.AttemptID, "pull", m.j.PullNumber, "head", m.j.Head)
	if _, err := t.client.MergePull(ctx, t.host, forge.GitHub, t.token, t.path, m.j.PullNumber, base, m.j.Head); err != nil {
		m.j.LastError = forge.Shown(err.Error())
		m.put(ctx)
	}
	// Whatever the call answered, the record says only what a read shows; a
	// read that fails is counted at the next look, which reads first.
	m.readBack(ctx)
}

// readBack reads the record's pull request and the head's place in the
// base. It says whether the look goes on: false when the record is final
// now, or nothing could be read.
//
// The hub's check stays set only while the read shows the pull request open
// at the decided head. Anything else withdraws it before any other read: a
// pull request that could not be read, or that reads merged, closed or open
// at another head. A withdrawal that fails keeps its intent on the record
// and does not stop the read of the outcome.
func (m *merger) readBack(ctx context.Context) bool {
	notOpen := func() {
		if m.j.CheckState == store.CheckSet {
			m.withdraw(ctx)
		}
	}
	t, code, why := m.target(ctx)
	if code != "" {
		notOpen()
		if m.j.State == store.MergeRequesting {
			m.s.log.Warn("the merge job cannot read back a merge it asked for", "attempt", m.j.AttemptID, "reason", why)
			m.unread(why)
			return false
		}
		return true
	}
	p, err := t.client.HubPull(ctx, t.host, forge.GitHub, t.token, t.path, m.j.PullNumber)
	if err != nil {
		m.s.log.Warn("the merge job did not read the pull request back: read again later", "attempt", m.j.AttemptID,
			"error", err.Error())
		notOpen()
		m.unread(forge.Shown(err.Error()))
		return false
	}
	if p.State != forge.PullOpen || p.HeadCommit != m.j.Head {
		notOpen()
	}
	switch p.State {
	case forge.PullMerged:
		// Merged means merged into the default branch, the only base the gate
		// check passes: a merge into another branch is not the attempt's.
		def, ok := m.defaultBranch(ctx, t)
		if !ok {
			return false
		}
		if p.Base != def {
			m.s.log.Warn("the merge job read a merge into another branch than the default", "attempt", m.j.AttemptID,
				"pull", m.j.PullNumber)
			return true
		}
		how := store.MergedThroughPull
		switch {
		case m.j.Head == "":
			// A record that never read a head names the merged one.
			m.j.Head = p.HeadCommit
		case p.HeadCommit != m.j.Head:
			// Merged at another head than the record's: the record names
			// the merged head, and it was not the decided one.
			how, m.j.Head = store.MergedOtherHead, p.HeadCommit
		}
		// The product's merge: a call was made, and the account written with
		// it merged.
		byProduct := how == store.MergedThroughPull && m.j.Calls > 0 && m.j.HubAccount != "" &&
			strings.EqualFold(p.MergedBy, m.j.HubAccount)
		m.merged(ctx, p.MergeCommit, p.MergedBy, how, byProduct)
		return false
	case forge.PullClosed:
		// A record that never read a head compares the closed one, as the
		// merged branch names it: a closed pull request whose head is in the
		// base is merged, also at a record's first look.
		if m.j.Head == "" {
			m.j.Head = p.HeadCommit
		}
		if m.j.Head != "" {
			def, ok := m.defaultBranch(ctx, t)
			if !ok {
				return false
			}
			in, err := t.client.HeadInBase(ctx, t.host, t.token, t.path, def, m.j.Head)
			if err != nil {
				m.s.log.Warn("the merge job did not read whether the head is in the base", "attempt", m.j.AttemptID,
					"error", err.Error())
				m.unread(forge.Shown(err.Error()))
				return false
			}
			if in {
				m.merged(ctx, "", "", store.MergedOutside, false)
				return false
			}
		}
		// Closed is recorded whatever the withdrawal answers: a withdrawal
		// that failed stays pending on the closed record and is tried again
		// at every look, which is not counted (a closed record is never left).
		if m.j.CheckState == store.CheckSet {
			m.j.CheckState = store.CheckWithdraw
		}
		m.j.State = store.MergeClosed
		if m.put(ctx) && m.j.CheckState == store.CheckWithdraw {
			m.withdraw(ctx)
		}
		return false
	}
	if p.HeadCommit != m.j.Head && m.j.Head != "" {
		// Moved: nothing of this head was merged through this pull request,
		// but it may be in the base through another one. A comparison that
		// could not be read ends the look with the head and its calls as they
		// are, so that it is read again; the check was withdrawn above (E1,
		// E11).
		def, ok := m.defaultBranch(ctx, t)
		if !ok {
			return false
		}
		in, err := t.client.HeadInBase(ctx, t.host, t.token, t.path, def, m.j.Head)
		if err != nil {
			m.s.log.Warn("the merge job did not read whether the head is in the base", "attempt", m.j.AttemptID,
				"error", err.Error())
			m.unread(forge.Shown(err.Error()))
			return false
		}
		if in {
			m.merged(ctx, "", "", store.MergedOutside, false)
			return false
		}
		if m.j.State != store.MergeLeft {
			m.j.State, m.j.Calls = store.MergeChecking, 0
			m.put(ctx)
		}
	}
	return true
}

// defaultBranch is the repository's default branch, read once a look. A
// read that fails ends the look as not read.
func (m *merger) defaultBranch(ctx context.Context, t *mergeTarget) (string, bool) {
	if m.def != "" {
		return m.def, true
	}
	def, err := t.client.DefaultBranch(ctx, t.host, forge.GitHub, t.token, t.path)
	if err != nil {
		why := forge.Shown(err.Error())
		m.fail("the default branch was not read: "+why, "the default branch could not be read for a day: "+why)
		return "", false
	}
	m.def = def
	return def, true
}

// merged records a merge read back: through the pull request, by whom, or
// outside it, and whether it is the product's.
func (m *merger) merged(ctx context.Context, commit, by, how string, byProduct bool) {
	m.j.State, m.j.MergeCommit, m.j.MergedBy, m.j.MergedHow = store.MergeMerged, commit, by, how
	m.j.ByProduct = byProduct
	if m.j.CheckState == store.CheckSet {
		// The check belongs to the commit: a second pull request with the
		// head, into another branch or after a revert, would find it green.
		// It is withdrawn after the merge too, the intent kept until a read
		// shows it.
		m.j.CheckState = store.CheckWithdraw
	}
	m.s.log.Info("the merge job read the pull request as merged", "attempt", m.j.AttemptID, "pull", m.j.PullNumber,
		"by_product", m.j.ByProduct, "how", how)
	if m.put(ctx) && m.j.CheckState == store.CheckWithdraw {
		m.withdraw(ctx)
	}
}

// withdraw makes the bound check not green at CheckHead and says whether
// a read showed it so; until then the intent stays in the record.
func (m *merger) withdraw(ctx context.Context) bool {
	if m.j.CheckState != store.CheckSet && m.j.CheckState != store.CheckWithdraw {
		return true
	}
	m.j.CheckState = store.CheckWithdraw
	if !m.put(ctx) {
		return false
	}
	t, code, why := m.target(ctx)
	if code != "" {
		m.s.log.Warn("the merge job cannot withdraw its check", "attempt", m.j.AttemptID, "reason", why)
		m.fail("the hub's check was not withdrawn: "+why, "the hub's check could not be withdrawn for a day: "+why)
		return false
	}
	err := t.bound.Withdraw(ctx, t.host, t.token, t.path, m.j.CheckHead)
	green := true
	if err == nil {
		green, err = t.bound.Green(ctx, t.host, t.token, t.path, m.j.CheckHead)
	}
	if err != nil || green {
		m.s.log.Warn("the merge job's check is not withdrawn yet: tried again later", "attempt", m.j.AttemptID,
			"head", m.j.CheckHead, "error", fmt.Sprint(err))
		why := "it still reads green"
		if err != nil {
			why = forge.Shown(err.Error())
		}
		m.fail("the hub's check was not withdrawn: "+why, "the hub's check could not be withdrawn for a day: "+why)
		return false
	}
	m.j.CheckHead, m.j.CheckState = "", ""
	return m.put(ctx)
}

// wait is S2: a gate that can hold later. After a day the record is left
// for a person with what it waited on.
func (m *merger) wait(ctx context.Context, why string) {
	if m.j.CheckState == store.CheckSet {
		// A withdrawal that fails stays pending; the wait is counted all the
		// same.
		m.withdraw(ctx)
	}
	now := m.s.store.Now()
	if m.j.WaitSince.IsZero() {
		m.j.WaitSince = now
	}
	m.j.State, m.j.Reason = store.MergeWaiting, why
	if now.Sub(m.j.WaitSince) > mergeDay {
		m.leave(ctx, "waiting", "still not mergeable after a day: "+why)
		return
	}
	m.put(ctx)
}

// stall counts a look that ended on a failed forge action as waiting:
// after a day the record is left for a person, with a pending withdrawal
// kept on it (E5). The state is kept, so signalled and requesting make no
// call without a read. A left, merged, closed or dropped record is never
// counted: a left one only reads back, and a merged or closed one keeps its
// state while its withdrawal is tried again.
func (m *merger) stall(ctx context.Context) {
	switch m.j.State {
	case store.MergeLeft, store.MergeMerged, store.MergeClosed, store.MergeDropped:
		return
	}
	if m.out == nil {
		return
	}
	now := m.s.store.Now()
	if m.j.WaitSince.IsZero() {
		m.j.WaitSince = now
	}
	m.j.LastError = m.out.last
	if now.Sub(m.j.WaitSince) > mergeDay {
		m.leave(ctx, "waiting", m.out.day)
		return
	}
	m.put(ctx)
}

// leave is S7: withdraw what was set, record the reason and raise one
// escalation for a person.
func (m *merger) leave(ctx context.Context, code, why string) {
	if m.j.CheckState == store.CheckSet {
		m.withdraw(ctx)
	}
	m.j.Code, m.j.Reason = code, why
	pull := fmt.Sprintf("%d", m.j.PullNumber)
	switch {
	case m.j.PullNumber == 0 && m.reported > 0:
		pull = fmt.Sprintf("(not read; the worker's launcher reported %d)", m.reported)
	case m.j.PullNumber == 0:
		pull = "(not read)"
	}
	in := store.EscalationRequest{Task: m.a.Task, AttemptID: m.a.ID, Category: "merge", Urgency: "today",
		Question: cut(fmt.Sprintf("aicrewd did not merge attempt %s's pull request %s: %s. Will a person merge it?",
			m.a.ID, pull, why), 1000),
		Context: cut(fmt.Sprintf("Repository: %s\nPull request: %s\nHead: %s\nReason code: %s\nMerge rule A leaves this "+
			"pull request for a person (docs/MERGE-RULE.md).", first(m.j.Repository, m.a.Repository.URL), pull,
			first(m.j.Head, "unknown"), code), 8000),
		Options: []store.EscalationOption{
			{Option: "merge it yourself", Consequence: mergeYourself(m.j.PullNumber, m.a.Repository.Kind, code)},
			{Option: "send it back", Consequence: "the coordinator returns the attempt for rework"},
		},
		Recommendation: "merge it yourself"}
	j, err := m.s.store.LeaveMergeJob(context.WithoutCancel(ctx), store.ReconcilerCaller(), m.j, in)
	if err != nil {
		m.s.log.Warn("the merge job did not leave the pull request for a person: tried again later", "attempt",
			m.j.AttemptID, "error", err.Error())
		return
	}
	m.j = j
	m.s.log.Info("the merge job left the pull request for a person", "attempt", m.j.AttemptID, "reason", code,
		"escalation", m.j.EscalationID)
}

// mergeYourself is the consequence of a person's merge. The record reads a
// pull request back only on GitHub, with the project's GitHub identity;
// on Gitea and GitLab, and for a record with no number, it reads nothing
// back, and the delivery check records the merge. It is decided from what
// the record already holds, without a read.
func mergeYourself(pull int64, kind, code string) string {
	const by = "a person merges it on the forge; the delivery check records the merge, since "
	switch {
	case pull == 0:
		return by + "the hub's record names no pull request to read back"
	case forge.Kind(kind) != forge.GitHub:
		return by + "the hub reads a pull request back only on GitHub, and this is a " + kind + " repository"
	case code == "identity":
		return "a person merges it on the forge; the hub's record reads the merge back once the hub can use the project's GitHub identity (aicrew forge-identity set)"
	}
	return "a person merges it on the forge; the hub's record reads the merge back"
}

// orphan is a record whose attempt is no longer accepted with its result
// (E7): a merge asked or signalled is read back first, a check set is
// withdrawn, and then the record is dropped.
func (m *merger) orphan(ctx context.Context) {
	// The decision has ended: the withdrawal is written and tried before
	// any read, so neither a pull request that cannot be read nor a missing
	// identity holds its intent back. One that fails stays on the record and
	// does not stop the read-back.
	m.withdraw(ctx)
	switch m.j.State {
	case store.MergeMerged, store.MergeClosed:
		return
	case store.MergeSignalled, store.MergeRequesting:
		if m.j.PullNumber > 0 && !m.readBack(ctx) {
			return
		}
		if m.j.State == store.MergeMerged || m.j.State == store.MergeClosed {
			return
		}
	}
	if m.j.CheckState != "" {
		// Its withdrawal is still pending: tried again at the next look.
		m.j.State = store.MergeDropped
		m.put(ctx)
		return
	}
	if err := m.s.store.DeleteMergeJob(context.WithoutCancel(ctx), store.ReconcilerCaller(), m.j.AttemptID,
		m.j.ResultSeq); err != nil {
		m.s.log.Warn("the merge job did not drop a record", "attempt", m.j.AttemptID, "error", err.Error())
	}
}

// personText is the first gate that answered person.
func personText(a gatecheck.Answer) string {
	for _, r := range a.Results {
		if r.Value == gatecheck.Person {
			return r.Gate + ": " + r.Text
		}
	}
	return "a gate answered person"
}

// notYetText names every gate that does not pass yet.
func notYetText(a gatecheck.Answer) string {
	var parts []string
	for _, r := range a.Results {
		if r.Value == gatecheck.Fail || r.Value == gatecheck.Unknown {
			parts = append(parts, r.Gate+" "+r.Value+": "+r.Text)
		}
	}
	if len(parts) == 0 {
		return "the gate check answered " + a.Answer
	}
	return cut(strings.Join(parts, "; "), 3000)
}

func first(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// cut keeps at most n bytes of s, at a character's boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
