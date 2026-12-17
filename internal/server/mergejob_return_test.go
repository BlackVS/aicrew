package server

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/forgeident"
	"github.com/BlackVS/aicrew/internal/gatecheck"
	"github.com/BlackVS/aicrew/internal/store"
)

// The external review's return at 949794fb (pull request 349): each place a
// look of the merge job ends records what the table says, and counts as
// waiting where it says so.

func (e *jobEnv) requests() int {
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	return e.f.requests
}

func (e *jobEnv) setForge(fn func(f *jobForge)) {
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	fn(e.f)
}

func (e *jobEnv) setBound(fn func(b *fakeBound)) {
	e.b.mu.Lock()
	defer e.b.mu.Unlock()
	fn(e.b)
}

// stillFinal is one more tick on a final record: the whole row stays as it
// was, the forge is asked nothing and the gate check is not run.
func (e *jobEnv) stillFinal(t *testing.T) {
	t.Helper()
	before := e.job(t)
	if !before.Final() {
		t.Fatalf("not final: %+v", before)
	}
	asked := false
	e.mu.Lock()
	e.onAsk = func() { asked = true }
	e.mu.Unlock()
	req, merges := e.requests(), e.merges()
	after := e.tick(t)
	e.mu.Lock()
	e.onAsk = nil
	e.mu.Unlock()
	if !sameRow(before, after) || e.requests() != req || e.merges() != merges || asked {
		t.Fatalf("one more tick on a final record: %+v\nnow %+v\n%d forge requests, gate asked %v", before, after,
			e.requests()-req, asked)
	}
}

// sameRow says the two records are the same row: every stored field, its
// update time included.
func sameRow(a, b store.MergeJob) bool { return reflect.DeepEqual(a, b) }

// Finding 1: a final record is final: one more tick after a merge, and after
// a close, leaves the whole row as it was and asks the forge nothing.
func TestMergeJobFinalStaysFinal(t *testing.T) {
	for _, end := range []string{"merged", "closed"} {
		t.Run(end, func(t *testing.T) {
			e := newJobEnv(t, true)
			var j store.MergeJob
			if end == "merged" {
				e.answer(gatecheck.Merge, jobHead)
				j = e.tick(t)
			} else {
				e.answer(gatecheck.Fail, jobHead, gatecheck.Result{Gate: "G11 CI", Value: gatecheck.Fail, Text: "pending"})
				e.tick(t)
				e.setForge(func(f *jobForge) { f.state = "closed" })
				j = e.tick(t)
				e.answer(gatecheck.Merge, jobHead)
			}
			if j.State != end || j.CheckState != "" {
				t.Fatalf("the final record: %+v", j)
			}
			asked := false
			e.mu.Lock()
			e.onAsk = func() { asked = true }
			e.mu.Unlock()
			before, merges, sets := e.requests(), e.merges(), len(e.b.sets)
			after := e.tick(t)
			if !sameRow(j, after) || e.requests() != before || e.merges() != merges || len(e.b.sets) != sets || asked {
				t.Fatalf("one more tick changed it: %+v\nnow %+v\n%d forge requests, gate asked %v", j, after,
					e.requests()-before, asked)
			}
		})
	}
}

// Finding 2: the head moved after a refused call, and the comparison of the
// old head with the base fails once: the head, its check and its calls stay,
// and the next look finds the old head merged outside.
func TestMergeJobMovedHeadCompareFails(t *testing.T) {
	e := newJobEnv(t, true)
	e.f.merge = "refuse"
	e.answer(gatecheck.Merge, jobHead)
	if j := e.tick(t); j.State != store.MergeRequesting || j.Calls != 1 {
		t.Fatalf("the refused call: %+v", j)
	}
	e.setForge(func(f *jobForge) { f.head, f.inBase, f.compareDown = jobHead2, true, true })
	e.answer(gatecheck.Fail, jobHead2)
	j := e.tick(t)
	if j.Head != jobHead || j.Calls != 1 || j.State != store.MergeRequesting || j.CheckState != store.CheckSet ||
		!strings.Contains(j.LastError, "not read") {
		t.Fatalf("after the failed comparison: %+v", j)
	}
	e.setForge(func(f *jobForge) { f.compareDown = false })
	j = e.tick(t)
	if j.State != store.MergeMerged || j.MergedHow != store.MergedOutside || j.Head != jobHead || j.ByProduct ||
		j.CheckState != "" || e.b.isGreen(jobHead) {
		t.Fatalf("the next look: %+v", j)
	}
	e.stillFinal(t)
}

// Finding 5: an answer with no head (G1 without an identity) leaves the
// record with the number of the pull request the attempt reported; once the operator sets
// the identity and a person merges, the record reads the merge back and
// names the merged head.
func TestMergeJobLeftKeepsThePull(t *testing.T) {
	e := newJobEnv(t, false)
	e.answer(gatecheck.Person, "", gatecheck.Result{Gate: "G1 identity", Value: gatecheck.Person, Text: "no identity"})
	j := e.tick(t)
	if j.State != store.MergeLeft || j.PullNumber != 7 || j.Head != "" {
		t.Fatalf("left without an identity: %+v", j)
	}
	if _, err := e.srv.ForgeIdentities().Set(context.Background(), e.op, "set-again", forgeident.SetInput{
		ProjectID: "project-example", Forge: "github", Host: "git.example.test", Kind: store.IdentityToken,
		Account: "crew-hub", Secret: []byte("hub-token-0002")}); err != nil {
		t.Fatal(err)
	}
	e.setForge(func(f *jobForge) { f.state, f.mergedBy = "merged", "someone" })
	j = e.tick(t)
	if j.State != store.MergeMerged || j.Head != jobHead || j.MergedBy != "someone" || j.ByProduct ||
		j.MergedHow != store.MergedThroughPull {
		t.Fatalf("a person's merge after the identity: %+v", j)
	}
	e.stillFinal(t)
}

// Finding 5: a record left before the attempt's pull request was reported
// takes its number from the report and reads the merge back.
func TestMergeJobLeftTakesALaterReport(t *testing.T) {
	e := newJobEnv(t, true)
	if _, err := e.store.PutMergeJob(context.Background(), store.ReconcilerCaller(), store.MergeJob{AttemptID: e.id,
		ResultSeq: e.seq, TeamID: e.team.ID, State: store.MergeLeft, Code: "person", Reason: "no pull request",
		EscalationID: "x"}); err != nil {
		t.Fatal(err)
	}
	e.setForge(func(f *jobForge) { f.state, f.mergedBy = "merged", "someone" })
	j := e.tick(t)
	if j.State != store.MergeMerged || j.PullNumber != 7 || j.Head != jobHead || j.MergedBy != "someone" {
		t.Fatalf("the left record after the report: %+v", j)
	}
	e.stillFinal(t)
}

// Finding 6: the hub's check cannot be set for more than a day while every
// read works: the record counts from its first failed look and is left
// after a day, with the gate passing again at every look.
func TestMergeJobSetFailsForADay(t *testing.T) {
	e := newJobEnv(t, true)
	now := time.Now().UTC()
	e.store.SetClock(func() time.Time { return now })
	e.setBound(func(b *fakeBound) { b.failSet = true })
	e.answer(gatecheck.Merge, jobHead)
	for _, step := range []time.Duration{0, time.Hour, mergeDay - time.Hour} {
		now = now.Add(step)
		if j := e.tick(t); j.State == store.MergeLeft || !strings.Contains(j.LastError, "not set") || j.WaitSince.IsZero() {
			t.Fatalf("before a day: %+v", j)
		}
	}
	now = now.Add(time.Hour + 2*time.Minute)
	j := e.tick(t)
	if j.State != store.MergeLeft || j.Code != "waiting" || !strings.Contains(j.Reason, "could not be set for a day") ||
		e.merges() != 0 || len(e.escalations(t)) != 1 {
		t.Fatalf("after a day: %+v, %d calls", j, e.merges())
	}
}

// Finding 6 with the architect's correction: a pull request that waited 23
// hours on its review, then meets one failed set, is not left: the wait ends
// when the record enters decided, and the next look merges.
func TestMergeJobWaitThenOneFailedSet(t *testing.T) {
	e := newJobEnv(t, true)
	now := time.Now().UTC()
	e.store.SetClock(func() time.Time { return now })
	e.answer(gatecheck.Fail, jobHead, gatecheck.Result{Gate: "G7 external review", Value: gatecheck.Fail, Text: "none yet"})
	if j := e.tick(t); j.State != store.MergeWaiting {
		t.Fatalf("waiting: %+v", j)
	}
	now = now.Add(23 * time.Hour)
	e.tick(t)
	e.setBound(func(b *fakeBound) { b.failSet = true })
	e.answer(gatecheck.Merge, jobHead)
	now = now.Add(30 * time.Minute)
	if j := e.tick(t); j.State != store.MergeDecided || !strings.Contains(j.LastError, "not set") {
		t.Fatalf("the failed set: %+v", j)
	}
	// A second failed set past the day the gate waited counts from the
	// first failed set, not from the wait.
	now = now.Add(time.Hour + 30*time.Minute)
	if j := e.tick(t); j.State != store.MergeDecided || len(e.escalations(t)) != 0 {
		t.Fatalf("the second failed set, a day after the wait began: %+v", j)
	}
	e.setBound(func(b *fakeBound) { b.failSet = false })
	now = now.Add(time.Hour)
	if j := e.tick(t); j.State != store.MergeMerged || !j.ByProduct || len(e.escalations(t)) != 0 {
		t.Fatalf("the next look: %+v", j)
	}
	e.stillFinal(t)
}

// Finding 6 and the architect's correction 1: withdrawals that keep failing
// are counted, and the record is left after a day with the withdrawal
// pending; on the left record the read-back still runs, so a person's merge
// is recorded, with the withdrawal still pending.
func TestMergeJobWithdrawFailsForADay(t *testing.T) {
	e := newJobEnv(t, true)
	now := time.Now().UTC()
	e.store.SetClock(func() time.Time { return now })
	e.f.merge = "refuse"
	e.answer(gatecheck.Merge, jobHead)
	if j := e.tick(t); j.State != store.MergeRequesting || !e.b.isGreen(jobHead) {
		t.Fatalf("the refused call: %+v", j)
	}
	e.setBound(func(b *fakeBound) { b.failDraw = true })
	e.answer(gatecheck.Fail, jobHead, gatecheck.Result{Gate: "G11 CI", Value: gatecheck.Fail, Text: "failed"})
	for _, step := range []time.Duration{0, time.Hour, mergeDay - time.Hour} {
		now = now.Add(step)
		if j := e.tick(t); j.State == store.MergeLeft || j.CheckState != store.CheckWithdraw || j.WaitSince.IsZero() {
			t.Fatalf("before a day: %+v", j)
		}
	}
	now = now.Add(time.Hour + 2*time.Minute)
	j := e.tick(t)
	if j.State != store.MergeLeft || j.CheckState != store.CheckWithdraw || len(e.escalations(t)) != 1 {
		t.Fatalf("after a day: %+v", j)
	}
	e.setForge(func(f *jobForge) { f.state, f.mergedBy = "merged", "someone" })
	j = e.tick(t)
	if j.State != store.MergeMerged || j.MergedBy != "someone" || j.ByProduct || j.CheckState != store.CheckWithdraw {
		t.Fatalf("a person's merge of the left record: %+v", j)
	}
	// A merged record with its withdrawal pending keeps its state, and the
	// withdrawal is tried again; once it holds, the record is final.
	now = now.Add(48 * time.Hour)
	if j := e.tick(t); j.State != store.MergeMerged || j.CheckState != store.CheckWithdraw {
		t.Fatalf("merged, the withdrawal still failing: %+v", j)
	}
	e.setBound(func(b *fakeBound) { b.failDraw = false })
	if j := e.tick(t); j.State != store.MergeMerged || j.CheckState != "" || e.b.isGreen(jobHead) {
		t.Fatalf("merged, withdrawn: %+v", j)
	}
	e.stillFinal(t)
}

// R5 on a left record: a closed pull request ends closed with the withdrawal
// pending.
func TestMergeJobLeftClosedKeepsTheWithdrawal(t *testing.T) {
	e := newJobEnv(t, true)
	e.f.merge = "refuse"
	e.answer(gatecheck.Merge, jobHead)
	e.tick(t)
	e.setBound(func(b *fakeBound) { b.failDraw = true })
	e.answer(gatecheck.Person, jobHead, gatecheck.Result{Gate: "G12 merge rule A", Value: gatecheck.Person, Text: "sensitive"})
	if j := e.tick(t); j.State != store.MergeLeft || j.CheckState != store.CheckWithdraw {
		t.Fatalf("left: %+v", j)
	}
	e.setForge(func(f *jobForge) { f.state = "closed" })
	if j := e.tick(t); j.State != store.MergeClosed || j.CheckState != store.CheckWithdraw {
		t.Fatalf("closed on the left record: %+v", j)
	}
}

// Finding 4: an accept without a head, with no pull request reported yet,
// on a binding that matches the attempt's repository: G2 answers person,
// and the record is left at once with that reason, not after a day.
func TestMergeJobAcceptWithoutHeadNoPull(t *testing.T) {
	e := setupCoordinationWith(t, true, WithMergeEvery(0))
	ctx := context.Background()
	id := e.runningOffer(t)
	seq := e.submit(t, id, "submit-1")
	// The hub binds the project's repository on GitHub, and the attempt names
	// the same one: the binding matches, so only G2's own reading decides.
	e.hub.mu.Lock()
	e.hub.repoKind = "github"
	e.hub.mu.Unlock()
	db, err := sql.Open("sqlite", e.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `UPDATE attempts SET repository_kind = 'github' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	// Before the accept the gate check keeps its answer that nothing is
	// accepted: an empty accepted head is not a reason before an accept.
	ans, _, err := e.srv.gateAnswer(ctx, store.ReconcilerCaller(), id)
	if err != nil || gateText(ans, gatecheck.GateAttempt) == "" ||
		!strings.Contains(gateText(ans, gatecheck.GateAttempt), "has no accepted result") {
		t.Fatalf("before the accept: %v %+v", err, ans)
	}
	if got := e.call(t, e.lead.token, AttemptsPath+"/"+id+"/review", "review-1",
		map[string]any{"result_seq": seq, "decision": "accept", "head": jobHead}); got.status != 200 {
		t.Fatalf("accept: %d %s", got.status, got.raw)
	}
	e.srv.mergeTick(ctx)
	jobs, err := e.store.MergeJobs(ctx, store.ReconcilerCaller(), id)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("%+v %v", jobs, err)
	}
	if j := jobs[0]; j.State != store.MergeLeft || j.Code != "person" || !strings.Contains(j.Reason, "names no head") {
		t.Fatalf("the record: %+v", j)
	}
}

// gateText is the text of gate g in the answer.
func gateText(a gatecheck.Answer, g string) string {
	for _, r := range a.Results {
		if r.Gate == g {
			return r.Value + ": " + r.Text
		}
	}
	return ""
}

// R5 with the check set: a pull request closed while its withdrawal fails is
// recorded closed, the withdrawal pending, and not counted.
func TestMergeJobClosedWithdrawFails(t *testing.T) {
	e := newJobEnv(t, true)
	e.f.merge = "refuse"
	e.answer(gatecheck.Merge, jobHead)
	if j := e.tick(t); j.State != store.MergeRequesting || j.CheckState != store.CheckSet {
		t.Fatalf("the refused call: %+v", j)
	}
	e.setBound(func(b *fakeBound) { b.failDraw = true })
	e.setForge(func(f *jobForge) { f.state = "closed" })
	j := e.tick(t)
	if j.State != store.MergeClosed || j.CheckState != store.CheckWithdraw || !j.WaitSince.IsZero() || !e.b.isGreen(jobHead) {
		t.Fatalf("closed, the withdrawal failing: %+v", j)
	}
	e.setBound(func(b *fakeBound) { b.failDraw = false })
	if j := e.tick(t); j.State != store.MergeClosed || j.CheckState != "" || e.b.isGreen(jobHead) {
		t.Fatalf("closed, withdrawn: %+v", j)
	}
	e.stillFinal(t)
}

// F6: at a record's first look, before the gate check names a head, a
// closed pull request is compared with the base at the head the read shows:
// in the base it is merged outside, with that head; otherwise closed, with
// that head.
func TestMergeJobFirstLookClosed(t *testing.T) {
	for _, inBase := range []bool{true, false} {
		e := newJobEnv(t, true)
		e.setForge(func(f *jobForge) { f.state, f.inBase = "closed", inBase })
		e.answer(gatecheck.Fail, jobHead)
		j := e.tick(t)
		switch {
		case j.Head != jobHead:
			t.Fatalf("in the base %v, the head: %+v", inBase, j)
		case inBase && (j.State != store.MergeMerged || j.MergedHow != store.MergedOutside || j.ByProduct):
			t.Fatalf("in the base: %+v", j)
		case !inBase && j.State != store.MergeClosed:
			t.Fatalf("closed: %+v", j)
		}
		e.stillFinal(t)
	}
}

// F6: a record left without an identity, so with no head, whose pull
// request is closed with its head in the base after the identity is set,
// is merged outside.
func TestMergeJobLeftClosedHeadInBase(t *testing.T) {
	e := newJobEnv(t, false)
	e.answer(gatecheck.Person, "", gatecheck.Result{Gate: "G1 identity", Value: gatecheck.Person, Text: "no identity"})
	if j := e.tick(t); j.State != store.MergeLeft || j.Head != "" {
		t.Fatalf("left without an identity: %+v", j)
	}
	if _, err := e.srv.ForgeIdentities().Set(context.Background(), e.op, "set-again", forgeident.SetInput{
		ProjectID: "project-example", Forge: "github", Host: "git.example.test", Kind: store.IdentityToken,
		Account: "crew-hub", Secret: []byte("hub-token-0002")}); err != nil {
		t.Fatal(err)
	}
	e.setForge(func(f *jobForge) { f.state, f.inBase = "closed", true })
	j := e.tick(t)
	if j.State != store.MergeMerged || j.MergedHow != store.MergedOutside || j.Head != jobHead || j.ByProduct {
		t.Fatalf("closed in the base after the identity: %+v", j)
	}
	e.stillFinal(t)
}

// report8 is one report of the worker's host for the attempt's repository
// and branch that names pull request 8, merged on another branch.
func (e *jobEnv) report8(t *testing.T) {
	t.Helper()
	e.setForge(func(f *jobForge) { f.other = "merged" })
	if _, err := e.store.ObservePullWithToken(context.Background(), e.worker.token, store.PullObservation{
		Host: "git.example.test", Repository: "crew/project-example", Number: 8,
		URL: "https://git.example.test/crew/project-example/pull/8", State: "open", Head: "work/task-1",
		HeadCommit: jobHead2, Checks: forge.ChecksNone, Baseline: true}); err != nil {
		t.Fatal(err)
	}
}

// Return 2, B1: a report that names another pull request after the accept
// read pull request 7 does not change the record's pull request: before the
// first look, after a wait and on a left record, pull request 8's merge is
// never read, and pull request 7 is merged and recorded as such.
func TestMergeJobWrongReport(t *testing.T) {
	notYet := gatecheck.Result{Gate: "G11 CI", Value: gatecheck.Fail, Text: "pending"}
	for _, when := range []string{"before the first look", "after a wait", "on a left record"} {
		t.Run(when, func(t *testing.T) {
			e := newJobEnv(t, true)
			switch when {
			case "after a wait":
				e.answer(gatecheck.Fail, jobHead, notYet)
				if j := e.tick(t); j.State != store.MergeWaiting {
					t.Fatalf("the wait: %+v", j)
				}
			case "on a left record":
				e.answer(gatecheck.Person, jobHead, gatecheck.Result{Gate: "G9 architect review", Value: gatecheck.Person,
					Text: "a person merges"})
				if j := e.tick(t); j.State != store.MergeLeft {
					t.Fatalf("left: %+v", j)
				}
			}
			e.report8(t)
			e.answer(gatecheck.Fail, jobHead, notYet)
			j := e.tick(t)
			if j.PullNumber != 7 || j.Final() || e.f.reads8 != 0 {
				t.Fatalf("after the report of pull request 8: %+v, %d reads of it", j, e.f.reads8)
			}
			if when == "on a left record" {
				e.setForge(func(f *jobForge) { f.state, f.mergedBy = "merged", "someone" })
				if j := e.tick(t); j.State != store.MergeMerged || j.PullNumber != 7 || j.ByProduct || j.MergedBy != "someone" {
					t.Fatalf("a person's merge of pull request 7: %+v", j)
				}
			} else {
				e.answer(gatecheck.Merge, jobHead)
				if j := e.tick(t); j.State != store.MergeMerged || j.PullNumber != 7 || !j.ByProduct || e.merges() != 1 {
					t.Fatalf("the product's merge of pull request 7: %+v, %d calls", j, e.merges())
				}
			}
			e.stillFinal(t)
		})
	}
}

// Return 2, B1: an accept that recorded no pull request (one from before
// schema v43) takes the reported one, but a read-back makes the record final
// only for a pull request from the attempt's own branch in its repository:
// pull request 8 from another branch goes on to the gate check, and pull
// request 7 merged from the attempt's branch is recorded.
func TestMergeJobNoAcceptedPullOtherBranch(t *testing.T) {
	e := newJobEnv(t, true)
	db, err := sql.Open("sqlite", e.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(context.Background(), `UPDATE attempts SET accepted_pull = 0 WHERE id = ?`, e.id); err != nil {
		t.Fatal(err)
	}
	e.report8(t)
	asked := false
	e.mu.Lock()
	e.onAsk = func() { asked = true }
	e.mu.Unlock()
	e.answer(gatecheck.Fail, "", gatecheck.Result{Gate: "G3 pull request", Value: gatecheck.Fail, Text: "not the branch"})
	j := e.tick(t)
	if j.PullNumber != 8 || j.Final() || e.f.reads8 != 1 || !asked {
		t.Fatalf("pull request 8 from another branch: %+v, %d reads, gate asked %v", j, e.f.reads8, asked)
	}
	// The attempt's own pull request, reported again and merged by a person.
	if _, err := e.store.ObservePullWithToken(context.Background(), e.worker.token, store.PullObservation{
		Host: "git.example.test", Repository: "crew/project-example", Number: 7,
		URL: "https://git.example.test/crew/project-example/pull/7", State: "open", Head: "work/task-1",
		HeadCommit: jobHead, Checks: forge.ChecksNone, Baseline: true}); err != nil {
		t.Fatal(err)
	}
	e.setForge(func(f *jobForge) { f.state, f.mergedBy = "merged", "someone" })
	e.answer(gatecheck.Fail, jobHead, gatecheck.Result{Gate: "G4 state and head", Value: gatecheck.Fail, Text: "merged"})
	e.tick(t)
	if j := e.tick(t); j.State != store.MergeMerged || j.PullNumber != 7 || j.ByProduct {
		t.Fatalf("pull request 7 merged: %+v", j)
	}
	e.stillFinal(t)
}

// Return 2, item 3: the accepted pull request targets another branch and is
// merged there before the first look. That is not a merge into the default
// branch: the record is not final, and the look goes on to the gate check.
func TestMergeJobMergedIntoAnotherBranch(t *testing.T) {
	e := newJobEnv(t, true)
	e.setForge(func(f *jobForge) { f.base, f.state, f.mergedBy = "release", "merged", "someone" })
	asked := false
	e.mu.Lock()
	e.onAsk = func() { asked = true }
	e.mu.Unlock()
	e.answer(gatecheck.Person, jobHead, gatecheck.Result{Gate: "G5 base branch", Value: gatecheck.Person,
		Text: "the base is release, not main"})
	j := e.tick(t)
	if j.State != store.MergeLeft || j.Final() || !asked || len(e.escalations(t)) != 1 {
		t.Fatalf("merged into another branch: %+v, gate asked %v", j, asked)
	}
	// A left record keeps reading it, and stays left.
	if j := e.tick(t); j.State != store.MergeLeft {
		t.Fatalf("the next look: %+v", j)
	}
}

// Return 2, B2: the attempt is finalized between the call and the
// read-back, while the hub's own account could not be read. The read-back
// needs no account read: the orphaned record is recorded merged as the
// product's, and its check is withdrawn.
func TestMergeJobFinalizedBetweenCallAndReadBack(t *testing.T) {
	e := newJobEnv(t, true)
	ctx := context.Background()
	e.b.green[jobHead] = true
	if _, err := e.store.PutMergeJob(ctx, store.ReconcilerCaller(), store.MergeJob{AttemptID: e.id, ResultSeq: e.seq,
		TeamID: e.team.ID, PullNumber: 7, Head: jobHead, State: store.MergeRequesting, Calls: 1, CheckHead: jobHead,
		CheckState: store.CheckSet, HubAccount: "crew-hub"}); err != nil {
		t.Fatal(err)
	}
	e.setForge(func(f *jobForge) { f.state, f.mergedBy = "merged", "crew-hub" })
	db, err := sql.Open("sqlite", e.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `UPDATE attempts SET phase = 'finalized' WHERE id = ?`, e.id); err != nil {
		t.Fatal(err)
	}
	asked := false
	e.mu.Lock()
	e.onAsk = func() { asked = true }
	e.mu.Unlock()
	j := e.tick(t)
	if j.State != store.MergeMerged || !j.ByProduct || j.CheckState != "" || e.b.isGreen(jobHead) || asked || e.merges() != 0 {
		t.Fatalf("the finalized attempt's record: %+v, green %v, gate asked %v", j, e.b.isGreen(jobHead), asked)
	}
	if j := e.tick(t); j.State != store.MergeMerged || j.CheckState != "" {
		t.Fatalf("one more tick: %+v", j)
	}
}

// Return 2, item 3: a closed pull request is merged only when its head is
// in the default branch. One that targeted branch release, closed with its
// head in release and not in main, is closed.
func TestMergeJobClosedIntoAnotherBranch(t *testing.T) {
	e := newJobEnv(t, true)
	e.setForge(func(f *jobForge) { f.base, f.state, f.inRelease = "release", "closed", true })
	e.answer(gatecheck.Fail, jobHead, gatecheck.Result{Gate: "G4 state and head", Value: gatecheck.Fail, Text: "closed"})
	if j := e.tick(t); j.State != store.MergeClosed || j.MergedHow != "" {
		t.Fatalf("closed in release only: %+v", j)
	}
	e.stillFinal(t)
}

// Return 2, B1: a record that names another pull request than the accept's
// (written before the accept recorded one) takes the accept's at its next
// look and never reads the other.
func TestMergeJobRecordTakesTheAcceptedPull(t *testing.T) {
	e := newJobEnv(t, true)
	e.report8(t)
	if _, err := e.store.PutMergeJob(context.Background(), store.ReconcilerCaller(), store.MergeJob{AttemptID: e.id,
		ResultSeq: e.seq, TeamID: e.team.ID, PullNumber: 8, State: store.MergeWaiting}); err != nil {
		t.Fatal(err)
	}
	e.answer(gatecheck.Fail, "", gatecheck.Result{Gate: "G11 CI", Value: gatecheck.Fail, Text: "pending"})
	if j := e.tick(t); j.PullNumber != 7 || j.Final() || e.f.reads8 != 0 {
		t.Fatalf("the record after one look: %+v, %d reads of pull request 8", j, e.f.reads8)
	}
}
