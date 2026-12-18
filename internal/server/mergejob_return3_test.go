package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/forgeident"
	"github.com/BlackVS/aicrew/internal/gatecheck"
	"github.com/BlackVS/aicrew/internal/hubteams"
	"github.com/BlackVS/aicrew/internal/store"
)

// The answers to the external review's return 3 at 3eaed65 (aicrew task
// 01a2607b-3504): one number for every reader that decides, an accept
// without a number left for a person at once, and the withdrawal before any
// other read once a look shows the decision ended.

// reviewBoard is the hub's peer reads for the real gate check: the project
// counts no external review, the task is size S, and the task's review
// records are the test's.
type reviewBoard struct {
	records hubteams.TaskReviews
}

func (b *reviewBoard) ReviewGates(context.Context, string, string) (gatecheck.ReviewGates, error) {
	return gatecheck.ReviewGates{Status: "set", ExternalReview: "none", Repository: true}, nil
}

func (b *reviewBoard) TaskSize(context.Context, string, string) (json.RawMessage, error) {
	return json.RawMessage(`"S"`), nil
}

func (b *reviewBoard) TaskReviews(context.Context, string, string, string) (hubteams.TaskReviews, error) {
	return b.records, nil
}

func (b *reviewBoard) RoleHolders(_ context.Context, teamID string) (hubteams.RoleHolders, error) {
	return hubteams.RoleHolders{TeamID: teamID, Enabled: true,
		Holders: []hubteams.RoleHolder{{UserID: "u-rev", Role: "reviewer", Source: "assigned"}}}, nil
}

// jobDB opens the env's store file for the rows no product command makes.
func jobDB(t *testing.T, e *jobEnv) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", e.storePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// otherAttempt copies the env's attempt as a closed attempt of worker on
// another task, which reported pull request reported and was accepted on
// accepted (0 for none).
func otherAttempt(t *testing.T, e *jobEnv, db *sql.DB, worker string, reported, accepted int64) {
	t.Helper()
	ctx := context.Background()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`CREATE TEMP TABLE c AS SELECT * FROM attempts WHERE id = ?`, []any{e.id}},
		{`UPDATE c SET id = 'a-task-9', worker_agent_id = ?, task_id = 'task-9', state = 'closed', reservation_id = '',
			accepted_pull = ?`, []any{worker, accepted}},
		{`INSERT INTO attempts SELECT * FROM c`, nil},
		{`DROP TABLE c`, nil},
		{`INSERT INTO attempt_pulls (attempt_id, number, url, state, head_commit, labels, checks, comments, observed_at)
			SELECT 'a-task-9', ?, ?, state, ?, labels, checks, comments, observed_at FROM attempt_pulls WHERE attempt_id = ?`,
			[]any{reported, fmt.Sprintf("https://git.example.test/crew/project-example/pull/%d", reported), jobHead2, e.id}},
	} {
		if _, err := db.ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
}

// Return 3, B1: pull request 8 belongs to another task, whose worker wrote
// RETURN_TO_IMPLEMENTATION at the head of pull request 7, beside a READY.
// After one report that names 8 for the accepted attempt, the real gate
// check still counts that return: its writer is no author of 7.
func TestGateReturnByAnotherPullsWorkerBlocks(t *testing.T) {
	board := &reviewBoard{}
	e := newJobEnv(t, true, func(s *Server) { s.boardFn = func(string) gatecheck.Board { return board } })
	db := jobDB(t, e)
	otherAttempt(t, e, db, e.indep.agent.ID, 8, 0)
	rec := func(writer, verdict string) hubteams.Review {
		return hubteams.Review{ID: "r-" + writer, TaskID: "task-1", TaskSequence: 1, Sequence: 1,
			Writer: hubteams.ReviewWriter{Kind: "user", UserID: writer, Name: writer},
			Team:   hubteams.ReviewTeam{ServiceID: coordService, TeamID: e.team.ID}, Context: hubteams.ReviewContext{Mode: "personal"},
			At: time.Unix(1, 0), Changed: json.RawMessage("null"), Project: "project-example", WriterRoles: []string{"reviewer"},
			Record: hubteams.ReviewContent{PullRequest: "https://git.example.test/crew/project-example/pull/7",
				Subject: hubteams.ReviewSubject{Kind: "head", Value: jobHead}, Verdict: verdict, Level: "high"}}
	}
	board.records = hubteams.TaskReviews{ServiceID: coordService, TeamID: e.team.ID, Project: "project-example",
		TaskID: "task-1", Reviews: []hubteams.Review{rec("u-rev", "READY_FOR_HUMAN_MERGE"),
			rec("user-indep", "RETURN_TO_IMPLEMENTATION")}}
	g8 := func(when string) {
		t.Helper()
		ans, _, err := e.srv.gateAnswer(context.Background(), store.ReconcilerCaller(), e.id)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		for _, r := range ans.Results {
			if r.Gate == gatecheck.GateInternal {
				if r.Value != gatecheck.Fail || !strings.Contains(r.Text, "user-indep") ||
					!strings.Contains(r.Text, "RETURN_TO_IMPLEMENTATION") || ans.Answer == gatecheck.Merge {
					t.Fatalf("%s: G8 %s %s, answer %s", when, r.Value, r.Text, ans.Answer)
				}
				return
			}
		}
		t.Fatalf("%s: no G8 in %+v", when, ans)
	}
	g8("before the report")
	e.report8(t)
	g8("after the report of 8")
}

// Return 3, B1: another task's attempt that was accepted on pull request 7
// and last reported 8 is still an author of 7; one that only reported 8 is
// not.
func TestGateSubjectAuthorsByTheAcceptedPull(t *testing.T) {
	e := newJobEnv(t, true)
	db := jobDB(t, e)
	authors := func() []string {
		t.Helper()
		subj, err := e.store.GateSubject(context.Background(), store.ReconcilerCaller(), e.id)
		if err != nil || subj.Review == nil {
			t.Fatalf("%+v %v", subj, err)
		}
		return subj.Review.Authors
	}
	otherAttempt(t, e, db, e.indep.agent.ID, 8, 7)
	if got := authors(); !contains(got, "user-indep") || !contains(got, "user-worker") {
		t.Fatalf("accepted on 7, reported 8: %v", got)
	}
	if _, err := db.Exec(`UPDATE attempts SET accepted_pull = 0 WHERE id = 'a-task-9'`); err != nil {
		t.Fatal(err)
	}
	if got := authors(); contains(got, "user-indep") || !contains(got, "user-worker") {
		t.Fatalf("only reported 8: %v", got)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// Return 3, B2: an accept that read no pull request is left for a person
// at its first look with one escalation, naming no number and no head, after
// a wrong report and after a corrected one, and a person's merge of 7 makes
// no read of any pull request and no second escalation.
func TestMergeJobNoAcceptedPullLeftOnce(t *testing.T) {
	e := newJobEnv(t, true)
	db := jobDB(t, e)
	if _, err := db.Exec(`UPDATE attempts SET accepted_pull = 0, accepted_head = '' WHERE id = ?`, e.id); err != nil {
		t.Fatal(err)
	}
	e.report8(t)
	e.answer(gatecheck.Person, "", gatecheck.Result{Gate: gatecheck.GateAttempt, Value: gatecheck.Person,
		Text: "the accept names no head"})
	j := e.tick(t)
	reads := func() int {
		e.f.mu.Lock()
		defer e.f.mu.Unlock()
		return e.f.reads + e.f.reads8
	}
	esc := e.escalations(t)
	if j.State != store.MergeLeft || j.PullNumber != 0 || j.Head != "" || j.Code != "person" ||
		!strings.Contains(j.Reason, "names no head") || reads() != 0 || len(esc) != 1 ||
		!strings.Contains(esc[0].Context, "the worker's launcher reported 8") {
		t.Fatalf("after the wrong report: %+v, %d reads, %+v", j, reads(), esc)
	}
	// Return 4, C2: a person's merge of a record with no number is recorded
	// by the delivery check, never read back.
	if c := esc[0].Options[0].Consequence; !strings.Contains(c, "the delivery check records the merge") || strings.Contains(c, "reads the merge back") {
		t.Fatalf("the consequence of a person's merge: %q", c)
	}
	// The corrected report, and a person's merge of 7.
	if _, err := e.store.ObservePullWithToken(context.Background(), e.worker.token, store.PullObservation{
		Host: "git.example.test", Repository: "crew/project-example", Number: 7,
		URL: "https://git.example.test/crew/project-example/pull/7", State: "open", Head: "work/task-1",
		HeadCommit: jobHead, Checks: forge.ChecksNone, Baseline: true}); err != nil {
		t.Fatal(err)
	}
	e.setForge(func(f *jobForge) { f.state, f.mergedBy = "merged", "someone" })
	for i := 0; i < 2; i++ {
		after := e.tick(t)
		if !sameRow(j, after) || reads() != 0 || len(e.escalations(t)) != 1 || e.merges() != 0 {
			t.Fatalf("look %d after the corrected report: %+v\nwas %+v, %d reads", i+1, after, j, reads())
		}
	}
	// Without a gate that answers person, the reason is the job's own.
	e2 := newJobEnv(t, true)
	if _, err := jobDB(t, e2).Exec(`UPDATE attempts SET accepted_pull = 0, accepted_head = '' WHERE id = ?`, e2.id); err != nil {
		t.Fatal(err)
	}
	e2.answer(gatecheck.Fail, "")
	if j := e2.tick(t); j.State != store.MergeLeft || j.Code != "no_pull" || j.PullNumber != 0 || len(e2.escalations(t)) != 1 {
		t.Fatalf("a gate that does not answer person: %+v", j)
	}
}

// Return 3, B3: the hub stops after its merge call and before the
// read-back, and the attempt is finalized meanwhile. After the restart each
// later read fails in turn; the check is withdrawn before it, or, when the
// forge refuses the withdrawal too or no identity can make it, its intent is
// on the record. Once the read works the record is merged and the check
// withdrawn.
func TestMergeJobFinalizedRestartReadsFail(t *testing.T) {
	for _, fault := range []string{"pull", "default branch", "comparison", "identity"} {
		for _, refused := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, withdrawal refused %v", fault, refused), func(t *testing.T) {
				e := newJobEnv(t, true)
				ctx := context.Background()
				e.b.green[jobHead] = true
				if _, err := e.store.PutMergeJob(ctx, store.ReconcilerCaller(), store.MergeJob{AttemptID: e.id,
					ResultSeq: e.seq, TeamID: e.team.ID, PullNumber: 7, Head: jobHead, State: store.MergeRequesting,
					Calls: 1, CheckHead: jobHead, CheckState: store.CheckSet, HubAccount: "crew-hub"}); err != nil {
					t.Fatal(err)
				}
				// The comparison is read only for a closed pull request whose
				// head is in the base: a merge outside it.
				e.setForge(func(f *jobForge) {
					f.state, f.mergedBy = "merged", "crew-hub"
					if fault == "comparison" {
						f.state, f.inBase = "closed", true
					}
				})
				if _, err := jobDB(t, e).Exec(`UPDATE attempts SET phase = 'finalized' WHERE id = ?`, e.id); err != nil {
					t.Fatal(err)
				}
				set := func(on bool) {
					e.setForge(func(f *jobForge) {
						switch fault {
						case "pull":
							f.down = on
						case "default branch":
							f.repoDown = on
						case "comparison":
							f.compareDown = on
						}
					})
					e.b.mu.Lock()
					e.b.failDraw = on && refused
					e.b.mu.Unlock()
				}
				set(true)
				if fault == "identity" {
					if _, err := e.srv.ForgeIdentities().Remove(ctx, e.op, "remove-2", "project-example"); err != nil {
						t.Fatal(err)
					}
				}
				j := e.tick(t)
				pending := refused || fault == "identity"
				switch {
				case j.Final():
					t.Fatalf("final while a read fails: %+v", j)
				case pending && j.CheckState != store.CheckWithdraw:
					t.Fatalf("no withdrawal intent on the record: %+v", j)
				case !pending && (j.CheckState != "" || e.b.isGreen(jobHead)):
					t.Fatalf("the check was not withdrawn: %+v, green %v", j, e.b.isGreen(jobHead))
				}
				set(false)
				if fault == "identity" {
					if _, err := e.srv.ForgeIdentities().Set(ctx, e.op, "set-again", forgeident.SetInput{
						ProjectID: "project-example", Forge: "github", Host: "git.example.test", Kind: store.IdentityToken,
						Account: "crew-hub", Secret: []byte("hub-token-0002")}); err != nil {
						t.Fatal(err)
					}
				}
				j = e.tick(t)
				if j.State != store.MergeMerged || j.CheckState != "" || e.b.isGreen(jobHead) || e.merges() != 0 {
					t.Fatalf("once the reads work: %+v, green %v", j, e.b.isGreen(jobHead))
				}
			})
		}
	}
}

// Return 3, B3: the head moved after a refused call and the forge refuses
// the withdrawal: the record goes back to checking with the withdrawal of
// the old head pending, and a gate that passes at the new head sets no check
// over the old head's intent: the decision tries the withdrawal first, and
// its failure ends the look.
func TestMergeJobMovedWithdrawRefused(t *testing.T) {
	e := newJobEnv(t, true)
	e.f.merge = "refuse"
	e.answer(gatecheck.Merge, jobHead)
	if j := e.tick(t); j.State != store.MergeRequesting || j.CheckState != store.CheckSet {
		t.Fatalf("the refused call: %+v", j)
	}
	e.setForge(func(f *jobForge) { f.head = jobHead2 })
	e.b.mu.Lock()
	e.b.failDraw = true
	e.b.mu.Unlock()
	e.answer(gatecheck.Merge, jobHead2)
	j := e.tick(t)
	if j.State != store.MergeChecking || j.Calls != 0 || j.CheckState != store.CheckWithdraw || j.CheckHead != jobHead ||
		!e.b.isGreen(jobHead) || e.b.isGreen(jobHead2) || e.merges() != 1 {
		t.Fatalf("the moved head with a refused withdrawal: %+v, %d calls", j, e.merges())
	}
	e.b.mu.Lock()
	e.b.failDraw = false
	e.b.mu.Unlock()
	if j := e.tick(t); e.b.isGreen(jobHead) || j.Head != jobHead2 {
		t.Fatalf("the next look: %+v", j)
	}
}

// Return 3, B3, the accept standing: a look that cannot read the pull
// request (the forge does not answer, no identity can read it, or the read
// straight after the merge call fails) does not keep the check, which is
// withdrawn, or its withdrawal pending when it cannot be made; the next look
// that reads records the merge.
func TestMergeJobNotReadWithdraws(t *testing.T) {
	for _, fault := range []string{"pull", "identity", "after the call"} {
		for _, refused := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, withdrawal refused %v", fault, refused), func(t *testing.T) {
				e := newJobEnv(t, true)
				ctx := context.Background()
				if fault == "after the call" {
					e.setForge(func(f *jobForge) { f.after = func() { e.f.mu.Lock(); e.f.down = true; e.f.mu.Unlock() } })
					e.answer(gatecheck.Merge, jobHead)
				} else {
					e.b.green[jobHead] = true
					if _, err := e.store.PutMergeJob(ctx, store.ReconcilerCaller(), store.MergeJob{AttemptID: e.id,
						ResultSeq: e.seq, TeamID: e.team.ID, PullNumber: 7, Head: jobHead, State: store.MergeRequesting,
						Calls: 1, CheckHead: jobHead, CheckState: store.CheckSet, HubAccount: "crew-hub"}); err != nil {
						t.Fatal(err)
					}
					e.setForge(func(f *jobForge) { f.state, f.mergedBy = "merged", "crew-hub"; f.down = fault == "pull" })
				}
				if fault == "identity" {
					if _, err := e.srv.ForgeIdentities().Remove(ctx, e.op, "remove-2", "project-example"); err != nil {
						t.Fatal(err)
					}
				}
				e.b.mu.Lock()
				e.b.failDraw = refused
				e.b.mu.Unlock()
				j := e.tick(t)
				pending := refused || fault == "identity"
				switch {
				case j.State != store.MergeRequesting || !strings.Contains(j.LastError, map[bool]string{true: "reading the pull request back failed",
					false: "not read"}[fault == "after the call"]):
					t.Fatalf("the look that did not read: %+v", j)
				case pending && (j.CheckState != store.CheckWithdraw || j.CheckHead != jobHead):
					t.Fatalf("no withdrawal intent on the record: %+v", j)
				case !pending && (j.CheckState != "" || e.b.isGreen(jobHead)):
					t.Fatalf("the check was not withdrawn: %+v, green %v", j, e.b.isGreen(jobHead))
				}
				e.setForge(func(f *jobForge) { f.down = false })
				e.b.mu.Lock()
				e.b.failDraw = false
				e.b.mu.Unlock()
				if fault == "identity" {
					if _, err := e.srv.ForgeIdentities().Set(ctx, e.op, "set-again", forgeident.SetInput{
						ProjectID: "project-example", Forge: "github", Host: "git.example.test", Kind: store.IdentityToken,
						Account: "crew-hub", Secret: []byte("hub-token-0002")}); err != nil {
						t.Fatal(err)
					}
				}
				if j := e.tick(t); j.State != store.MergeMerged || !j.ByProduct || j.CheckState != "" || e.b.isGreen(jobHead) {
					t.Fatalf("the next look: %+v", j)
				}
			})
		}
	}
}

// Return 3, B3: once the pull request reads merged, closed or open at
// another head, the check is withdrawn before the reads that decide the
// outcome (the default branch, the comparison), whatever they answer.
func TestMergeJobWithdrawsBeforeTheOutcomeReads(t *testing.T) {
	for _, state := range []string{"merged", "closed", "moved"} {
		t.Run(state, func(t *testing.T) {
			e := newJobEnv(t, true)
			e.b.green[jobHead] = true
			if _, err := e.store.PutMergeJob(context.Background(), store.ReconcilerCaller(), store.MergeJob{AttemptID: e.id,
				ResultSeq: e.seq, TeamID: e.team.ID, PullNumber: 7, Head: jobHead, State: store.MergeRequesting, Calls: 1,
				CheckHead: jobHead, CheckState: store.CheckSet, HubAccount: "crew-hub"}); err != nil {
				t.Fatal(err)
			}
			e.setForge(func(f *jobForge) {
				switch state {
				case "merged":
					f.state, f.mergedBy = "merged", "crew-hub"
				case "closed":
					f.state = "closed"
				default:
					f.head = jobHead2
				}
			})
			at := -1
			e.b.mu.Lock()
			e.b.onDraw = func() {
				e.f.mu.Lock()
				defer e.f.mu.Unlock()
				if at < 0 {
					at = e.f.outcomeReads
				}
			}
			e.b.mu.Unlock()
			e.answer(gatecheck.Fail, jobHead2)
			e.tick(t)
			if at != 0 || e.b.isGreen(jobHead) {
				t.Fatalf("withdrawn after %d outcome reads, green %v", at, e.b.isGreen(jobHead))
			}
		})
	}
}

// Return 3, B3: a record whose accept no longer stands withdraws the check
// before it reads the pull request at all, and a decided record, which
// reads nothing back, withdraws it before it is dropped.
func TestMergeJobOrphanWithdrawsFirst(t *testing.T) {
	for _, state := range []string{store.MergeRequesting, store.MergeDecided} {
		t.Run(state, func(t *testing.T) {
			e := newJobEnv(t, true)
			ctx := context.Background()
			e.b.green[jobHead] = true
			if _, err := e.store.PutMergeJob(ctx, store.ReconcilerCaller(), store.MergeJob{AttemptID: e.id,
				ResultSeq: e.seq, TeamID: e.team.ID, PullNumber: 7, Head: jobHead, State: state,
				CheckHead: jobHead, CheckState: store.CheckSet, HubAccount: "crew-hub"}); err != nil {
				t.Fatal(err)
			}
			if _, err := jobDB(t, e).Exec(`UPDATE attempts SET phase = 'finalized' WHERE id = ?`, e.id); err != nil {
				t.Fatal(err)
			}
			at := -1
			e.b.mu.Lock()
			e.b.onDraw = func() {
				e.f.mu.Lock()
				defer e.f.mu.Unlock()
				if at < 0 {
					at = e.f.reads
				}
			}
			e.b.mu.Unlock()
			e.tick(t)
			if at != 0 || e.b.isGreen(jobHead) {
				t.Fatalf("withdrawn after %d reads of the pull request, green %v", at, e.b.isGreen(jobHead))
			}
			if state == store.MergeDecided {
				if j := e.job(t); j.AttemptID != "" {
					t.Fatalf("the decided record was not dropped: %+v", j)
				}
			}
		})
	}
}
