package store

import (
	"context"
	"slices"
	"testing"
)

// The author set of an attempt's internal review (aicrew task
// 01a2607b-34e1, row A): the worker of every attempt, in any team and any
// state, on the same task or on the same pull request, by its verified hub
// identity on the task's hub. A worker without one is listed as unmapped.
func TestReviewSubjectAuthors(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	a, _ := e.runningClaim(t, "task-1")
	o := observed(a.Branch)
	if _, err := e.s.ObservePullWithToken(ctx, e.indepTk, o); err != nil {
		t.Fatal(err)
	}
	subject := func() *ReviewSubject {
		t.Helper()
		all, err := e.s.TeamStates(ctx, operator(t), e.teamID)
		if err != nil || len(all) != 1 {
			t.Fatalf("%+v %v", all, err)
		}
		for _, m := range all[0].Members {
			if m.OpenAttempt != nil && m.OpenAttempt.ID == a.ID {
				return m.OpenAttempt.Review
			}
		}
		t.Fatal("no open attempt")
		return nil
	}
	sub := subject()
	if sub == nil || sub.PullURL != o.URL || sub.Head != o.HeadCommit || sub.HeadSource != HeadFromPullObservation ||
		len(sub.Authors) != 1 || sub.Authors[0] == "" || len(sub.Unmapped) != 0 {
		t.Fatalf("the attempt's own worker: %+v", sub)
	}
	indepUser := sub.Authors[0]
	link := func(agentID string, hubID, userID any) {
		t.Helper()
		if _, err := e.s.db.ExecContext(ctx, `UPDATE agents SET linked_hub_id = ?, linked_user_id = ? WHERE id = ?`,
			hubID, userID, agentID); err != nil {
			t.Fatal(err)
		}
	}

	// A closed attempt of another team's worker on the same task, and one
	// of a third worker on another task with the same pull request.
	other := mustTeam(t, e.s, "t2", "crew-2", ProjectRef{HubID: "hub-test", ProjectID: "project-t"})
	w2, _ := member(t, e.s, other.ID, "w2", RoleWorker)
	w3, _ := member(t, e.s, e.teamID, "w3", RoleWorker)
	copyAttempt := func(id, teamID, worker, taskID string) {
		t.Helper()
		for _, q := range []string{
			`CREATE TEMP TABLE c AS SELECT * FROM attempts WHERE id = ?`,
			`UPDATE c SET id = ?, team_id = ?, worker_agent_id = ?, task_id = ?, state = 'closed', reservation_id = ''`,
			`INSERT INTO attempts SELECT * FROM c`,
			`DROP TABLE c`,
		} {
			var err error
			switch {
			case q[0] == 'C':
				_, err = e.s.db.ExecContext(ctx, q, a.ID)
			case q[0] == 'U':
				_, err = e.s.db.ExecContext(ctx, q, id, teamID, worker, taskID)
			default:
				_, err = e.s.db.ExecContext(ctx, q)
			}
			if err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	copyAttempt("a-other-team", other.ID, w2.ID, "task-1")
	copyAttempt("a-same-pull", e.teamID, w3.ID, "task-9")
	// The other attempt reported the same pull request in another
	// spelling: it is the same repository and number, so its worker is an
	// author all the same.
	if _, err := e.s.db.ExecContext(ctx, `INSERT INTO attempt_pulls (attempt_id, number, url, state, head_commit, labels, checks,
		comments, observed_at) SELECT 'a-same-pull', number, upper(url) || '/', state, head_commit, labels, checks, comments, observed_at
		FROM attempt_pulls WHERE attempt_id = ?`, a.ID); err != nil {
		t.Fatal(err)
	}
	link(w2.ID, "hub-test", "u-w2")
	link(w3.ID, "hub-test", "u-w3")
	sub = subject()
	if len(sub.Authors) != 3 || !slices.Contains(sub.Authors, indepUser) || !slices.Contains(sub.Authors, "u-w2") ||
		!slices.Contains(sub.Authors, "u-w3") || len(sub.Unmapped) != 0 {
		t.Fatalf("another team's worker on the task and a worker on the same pull request: %+v", sub)
	}
	// The same number in another repository is another pull request.
	w4, _ := member(t, e.s, e.teamID, "w4", RoleWorker)
	copyAttempt("a-other-repo", e.teamID, w4.ID, "task-8")
	if _, err := e.s.db.ExecContext(ctx, `UPDATE attempts SET repository_url = 'https://git.example.test/crew/project-b.git' WHERE id = 'a-other-repo'`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.db.ExecContext(ctx, `INSERT INTO attempt_pulls (attempt_id, number, url, state, head_commit, labels, checks,
		comments, observed_at) SELECT 'a-other-repo', number, url, state, head_commit, labels, checks, comments, observed_at
		FROM attempt_pulls WHERE attempt_id = ?`, a.ID); err != nil {
		t.Fatal(err)
	}
	if sub = subject(); len(sub.Authors) != 3 || len(sub.Unmapped) != 0 {
		t.Fatalf("the same number in another repository: %+v", sub)
	}
	link(w2.ID, nil, nil)
	link(w3.ID, "hub-other", "u-w3")
	sub = subject()
	if !slices.Equal(sub.Authors, []string{indepUser}) || len(sub.Unmapped) != 2 || !slices.Contains(sub.Unmapped, w2.ID) ||
		!slices.Contains(sub.Unmapped, w3.ID) {
		t.Fatalf("an unlinked worker and one linked on another hub are unmapped: %+v", sub)
	}
}

// The accepted pull request against the reported one (aicrew task
// 01a2876a-a849): the subject names the accept's number only when it is
// not the reported one, and its URL and head stay the report's for the
// cells the team state still counts.
func TestReviewSubjectAcceptedPull(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	a, _ := e.runningClaim(t, "task-1")
	o := observed(a.Branch)
	if _, err := e.s.ObservePullWithToken(ctx, e.indepTk, o); err != nil {
		t.Fatal(err)
	}
	subject := func() *ReviewSubject {
		t.Helper()
		all, err := e.s.TeamStates(ctx, operator(t), e.teamID)
		if err != nil || len(all) != 1 {
			t.Fatalf("%+v %v", all, err)
		}
		for _, m := range all[0].Members {
			if m.OpenAttempt != nil && m.OpenAttempt.ID == a.ID {
				return m.OpenAttempt.Review
			}
		}
		t.Fatal("no open attempt")
		return nil
	}
	accept := func(n int64) {
		t.Helper()
		if _, err := e.s.db.ExecContext(ctx, `UPDATE attempts SET accepted_pull = ? WHERE id = ?`, n, a.ID); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name     string
		accepted int64
		want     int64
	}{
		{"no accept", 0, 0},
		{"an accept of the reported number", o.Number, 0},
		{"an accept of another number", o.Number + 5, o.Number + 5},
	} {
		accept(c.accepted)
		sub := subject()
		if sub == nil || sub.AcceptedPull != c.want || sub.PullURL != o.URL || sub.Head != o.HeadCommit ||
			sub.HeadSource != HeadFromPullObservation || len(sub.Authors) != 1 {
			t.Fatalf("%s: %+v", c.name, sub)
		}
		// The gate route reads the same subject for its authors.
		g, err := e.s.GateSubject(ctx, operator(t), a.ID)
		if err != nil || g.Review == nil || !slices.Equal(g.Review.Authors, sub.Authors) || g.PullNumber != pullOf(c.accepted, o.Number) {
			t.Fatalf("%s: the gate's subject %+v %v", c.name, g, err)
		}
	}
	// No report: no subject, with or without an accept, as before.
	if _, err := e.s.db.ExecContext(ctx, `DELETE FROM attempt_pulls WHERE attempt_id = ?`, a.ID); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int64{0, o.Number + 5} {
		accept(n)
		if sub := subject(); sub != nil {
			t.Fatalf("no report, accept %d: %+v", n, sub)
		}
	}
}

// pullOf is attemptPull's answer: the accepted number, else the reported one.
func pullOf(accepted, reported int64) int64 {
	if accepted > 0 {
		return accepted
	}
	return reported
}
