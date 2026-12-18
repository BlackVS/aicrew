package store

import (
	"context"
	"errors"
	"testing"
)

// The merge job's records: only aicrewd's loop reads or writes them; an
// accepted attempt with a pull request is the job's work; the call is
// begun only while the store's rows hold the decision; a left record
// raises one escalation by the service, with the team's coordinator.
func TestMergeJobs(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	rc := ReconcilerCaller()
	a, seq := e.submitted(t, "task-1")
	if _, err := e.s.ObservePullWithToken(ctx, e.indepTk, observed(a.Branch)); err != nil {
		t.Fatal(err)
	}
	op, _ := OperatorCaller("op")
	if _, err := e.s.MergeWork(ctx, op); !errors.Is(err, ErrForbidden) {
		t.Fatalf("the operator read the merge work: %v", err)
	}
	if w, err := e.s.MergeWork(ctx, rc); err != nil || len(w.Accepted) != 0 {
		t.Fatalf("work before the accept: %+v %v", w, err)
	}
	if _, err := e.s.ReviewWithToken(ctx, "accept-1", e.leadTok, a.ID,
		ResultReview{ResultSeq: seq, Decision: ReviewAccept, Head: head1, Pull: 7}); err != nil {
		t.Fatal(err)
	}
	w, err := e.s.MergeWork(ctx, rc)
	if err != nil || len(w.Accepted) != 1 || w.Accepted[0].Attempt.ID != a.ID || w.Accepted[0].ResultSeq != seq ||
		w.Accepted[0].Attempt.AcceptedPull != 7 || w.Accepted[0].PullNumber != 7 {
		t.Fatalf("work after the accept: %+v %v", w, err)
	}
	// A later report of another pull request on the attempt's branch changes
	// neither the job's pull request nor the gate check's.
	o8 := observed(a.Branch)
	o8.Number, o8.URL = 8, "https://git.example.test/crew/project-a/pulls/8"
	if _, err := e.s.ObservePullWithToken(ctx, e.indepTk, o8); err != nil {
		t.Fatal(err)
	}
	if w, err := e.s.MergeWork(ctx, rc); err != nil || len(w.Accepted) != 1 || w.Accepted[0].PullNumber != 7 {
		t.Fatalf("work after a report of pull request 8: %+v %v", w, err)
	}
	if g, err := e.s.GateSubject(ctx, rc, a.ID); err != nil || g.PullNumber != 7 {
		t.Fatalf("the gate's subject after a report of pull request 8: %+v %v", g, err)
	}

	j := MergeJob{AttemptID: a.ID, ResultSeq: seq, TeamID: a.TeamID, PullNumber: 7, Head: head1, State: MergeSignalled,
		CheckHead: head1, CheckState: CheckSet}
	if _, err := e.s.PutMergeJob(ctx, op, j); !errors.Is(err, ErrForbidden) {
		t.Fatalf("the operator wrote a merge job: %v", err)
	}
	// The store's own last check: another head, another result, then the
	// right one.
	for name, bad := range map[string]MergeJob{
		"another head":   {AttemptID: a.ID, ResultSeq: seq, TeamID: a.TeamID, Head: head2, State: MergeSignalled},
		"another result": {AttemptID: a.ID, ResultSeq: seq + 1, TeamID: a.TeamID, Head: head1, State: MergeSignalled},
		"no head":        {AttemptID: a.ID, ResultSeq: seq, TeamID: a.TeamID, State: MergeSignalled},
		"another pull request": {AttemptID: a.ID, ResultSeq: seq, TeamID: a.TeamID, PullNumber: 8, Head: head1,
			State: MergeSignalled},
	} {
		if _, err := e.s.BeginMergeCall(ctx, rc, bad); !errors.Is(err, ErrMergeNoLonger) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// An accept that read no pull request makes no call, with a number on
	// the record or without one (return 3, B2).
	if _, err := e.s.db.ExecContext(ctx, `UPDATE attempts SET accepted_pull = 0 WHERE id = ?`, a.ID); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int64{0, 7} {
		nj := j
		nj.PullNumber = n
		if _, err := e.s.BeginMergeCall(ctx, rc, nj); !errors.Is(err, ErrMergeNoLonger) {
			t.Errorf("an accept without a number, record %d: %v", n, err)
		}
	}
	if _, err := e.s.db.ExecContext(ctx, `UPDATE attempts SET accepted_pull = 7 WHERE id = ?`, a.ID); err != nil {
		t.Fatal(err)
	}
	j.HubAccount = "crew-hub"
	got, err := e.s.BeginMergeCall(ctx, rc, j)
	if err != nil || got.State != MergeRequesting || got.Calls != 1 {
		t.Fatalf("begin: %+v %v", got, err)
	}
	jobs, err := e.s.MergeJobs(ctx, rc, a.ID)
	if err != nil || len(jobs) != 1 || jobs[0].State != MergeRequesting || jobs[0].CheckState != CheckSet || jobs[0].Calls != 1 ||
		jobs[0].HubAccount != "crew-hub" {
		t.Fatalf("the stored job: %+v %v", jobs, err)
	}

	// Left for a person: one escalation, raised by the service with the
	// team's coordinator, and a second leave raises none.
	esc := EscalationRequest{Task: a.Task, AttemptID: a.ID, Category: "merge", Urgency: "today",
		Question: "Will a person merge it?", Options: []EscalationOption{{Option: "merge it yourself", Consequence: "a person merges"}, {Option: "send it back", Consequence: "rework"}},
		Recommendation: "merge it yourself"}
	got.Code, got.Reason = "person", "a gate answered person"
	left, err := e.s.LeaveMergeJob(ctx, rc, got, esc)
	if err != nil || left.State != MergeLeft || left.EscalationID == "" {
		t.Fatalf("leave: %+v %v", left, err)
	}
	again, err := e.s.LeaveMergeJob(ctx, rc, left, esc)
	if err != nil || again.EscalationID != left.EscalationID {
		t.Fatalf("leave again: %+v %v", again, err)
	}
	list, err := e.s.ListEscalations(ctx, op, a.TeamID, true)
	if err != nil || len(list) != 1 || list[0].ID != left.EscalationID || list[0].Coordinator == "" || list[0].AttemptID != a.ID {
		t.Fatalf("the escalations: %+v %v", list, err)
	}

	// A merged record is final unless its check is still to be withdrawn.
	left.State, left.CheckState = MergeMerged, CheckWithdraw
	if _, err := e.s.PutMergeJob(ctx, rc, left); err != nil {
		t.Fatal(err)
	}
	if w, _ := e.s.MergeWork(ctx, rc); len(w.Jobs) != 1 {
		t.Fatalf("a merged record with a withdrawal to do is not work: %+v", w.Jobs)
	}
	left.CheckState = ""
	if _, err := e.s.PutMergeJob(ctx, rc, left); err != nil {
		t.Fatal(err)
	}
	if w, _ := e.s.MergeWork(ctx, rc); len(w.Jobs) != 0 {
		t.Fatalf("a final record is work: %+v", w.Jobs)
	}
	if err := e.s.DeleteMergeJob(ctx, rc, a.ID, seq); err != nil {
		t.Fatal(err)
	}
	if jobs, _ := e.s.MergeJobs(ctx, rc, a.ID); len(jobs) != 0 {
		t.Fatalf("after the delete: %+v", jobs)
	}

	// A stop voids the accept: the call is refused.
	if _, err := e.s.RequestStopWithToken(ctx, "stop-1", e.leadTok, a.ID, "priorities changed"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.BeginMergeCall(ctx, rc, j); !errors.Is(err, ErrMergeNoLonger) {
		t.Fatalf("begin after a stop: %v", err)
	}
	if w, _ := e.s.MergeWork(ctx, rc); len(w.Accepted) != 0 {
		t.Fatalf("a stopped attempt is work: %+v", w.Accepted)
	}
}
