package server

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/gatecheck"
	"github.com/BlackVS/aicrew/internal/hubteams"
	"github.com/BlackVS/aicrew/internal/store"
)

// The answers to the external review's return 4 at 0dcbc26 (aicrew task
// 01a2607b-3504): a worker's report may only make the gate stricter. Being
// an author takes a READY away and nothing else, through the real gate
// check.

// r4Record is a reviewer's record at the head of pull request 7.
func r4Record(writer string, seq int64, verdict string, edit func(*hubteams.Review)) hubteams.Review {
	r := hubteams.Review{ID: "r-" + writer + "-" + string(rune('0'+seq)), TaskID: "task-1", TaskSequence: seq, Sequence: seq,
		Writer: hubteams.ReviewWriter{Kind: "user", UserID: writer, Name: writer},
		Team:   hubteams.ReviewTeam{ServiceID: coordService}, Context: hubteams.ReviewContext{Mode: "personal"},
		At: time.Unix(seq, 0), Changed: json.RawMessage("null"), Project: "project-example", WriterRoles: []string{"reviewer"},
		Record: hubteams.ReviewContent{PullRequest: "https://git.example.test/crew/project-example/pull/7",
			Subject: hubteams.ReviewSubject{Kind: "head", Value: jobHead}, Verdict: verdict, Level: "high"}}
	if edit != nil {
		edit(&r)
	}
	return r
}

// r4Env is the finding's state: another task's attempt of the independent
// worker reported pull request 7 (and was accepted on 8), so that worker is
// an author of 7 by that report alone.
func r4Env(t *testing.T) (*jobEnv, *reviewBoard) {
	t.Helper()
	board := &reviewBoard{}
	e := newJobEnv(t, true, func(s *Server) { s.boardFn = func(string) gatecheck.Board { return board } })
	otherAttempt(t, e, jobDB(t, e), e.indep.agent.ID, 7, 8)
	subj, err := e.store.GateSubject(context.Background(), store.ReconcilerCaller(), e.id)
	if err != nil || subj.Review == nil || !slices.Contains(subj.Review.Authors, "user-indep") {
		t.Fatalf("the reported author is not among the authors: %+v %v", subj.Review, err)
	}
	return e, board
}

// r4Gate runs the real gate check with records and answers G8 and the
// whole answer.
func r4Gate(t *testing.T, e *jobEnv, board *reviewBoard, recs ...hubteams.Review) (gatecheck.Result, string) {
	t.Helper()
	for i := range recs {
		recs[i].Team.TeamID = e.team.ID
		// The production reader (hubteams.TaskReviews.valid) refuses a read
		// whose task sequences do not increase.
		if i > 0 && recs[i].TaskSequence <= recs[i-1].TaskSequence {
			t.Fatalf("record %d: task sequence %d after %d", i, recs[i].TaskSequence, recs[i-1].TaskSequence)
		}
	}
	board.records = hubteams.TaskReviews{ServiceID: coordService, TeamID: e.team.ID, Project: "project-example",
		TaskID: "task-1", Reviews: recs}
	ans, _, err := e.srv.gateAnswer(context.Background(), store.ReconcilerCaller(), e.id)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range ans.Results {
		if r.Gate == gatecheck.GateInternal {
			return r, ans.Answer
		}
	}
	t.Fatalf("no G8 in %+v", ans)
	return gatecheck.Result{}, ""
}

const (
	r4Ready  = "READY_FOR_HUMAN_MERGE"
	r4Return = "RETURN_TO_IMPLEMENTATION"
	r4NoRun  = "REVIEW_COULD_NOT_RUN"
)

// The finding's sequence: another attempt's report of this number makes
// its worker an author, that worker's RETURN stands beside another
// reviewer's READY, and the gate does not pass.
func TestGateReportedAuthorsReturnBlocks(t *testing.T) {
	e, board := r4Env(t)
	g8, answer := r4Gate(t, e, board, r4Record("u-rev", 1, r4Ready, nil), r4Record("user-indep", 2, r4Return, nil))
	if g8.Value != gatecheck.Fail || !strings.Contains(g8.Text, "user-indep") || !strings.Contains(g8.Text, r4Return) ||
		answer == gatecheck.Merge {
		t.Fatalf("G8 %s %q, answer %s", g8.Value, g8.Text, answer)
	}
}

// Each row of the disposition's table, through the real gate check, with
// the author made one by another attempt's report.
func TestGateAuthorRows(t *testing.T) {
	risk := func(r *hubteams.Review) { r.Record.OwnerRisk = &hubteams.ReviewOwnerRisk{Line: "OWNER-RISK: x"} }
	cases := []struct {
		name   string
		recs   []hubteams.Review
		value  string
		text   string
		absent string
	}{
		{"an author's READY is not counted", []hubteams.Review{r4Record("u-rev", 1, r4Ready, nil),
			r4Record("user-indep", 2, r4Ready, nil)}, gatecheck.Pass, "READY at " + jobHead + " from u-rev", "user-indep"},
		{"an author's READY alone counts nothing", []hubteams.Review{r4Record("user-indep", 1, r4Ready, nil)},
			gatecheck.Fail, "no internal review is counted", ""},
		{"an author's RETURN blocks", []hubteams.Review{r4Record("u-rev", 1, r4Ready, nil),
			r4Record("user-indep", 2, r4Return, nil)}, gatecheck.Fail, "user-indep", ""},
		{"an author's REVIEW_COULD_NOT_RUN blocks", []hubteams.Review{r4Record("u-rev", 1, r4Ready, nil),
			r4Record("user-indep", 2, r4NoRun, nil)}, gatecheck.Fail, r4NoRun, ""},
		{"an author's owner-risk mark goes to a person", []hubteams.Review{r4Record("u-rev", 1, r4Ready, nil),
			r4Record("user-indep", 2, r4Ready, risk)}, gatecheck.Person, "an internal review at " + jobHead + " carries an owner-risk mark", ""},
		// The writer's own act through the hub, not a report: its later
		// READY replaces its RETURN, and is not counted itself.
		{"an author's RETURN, then its own READY", []hubteams.Review{r4Record("u-rev", 1, r4Ready, nil),
			r4Record("user-indep", 2, r4Return, nil), r4Record("user-indep", 3, r4Ready, nil)},
			gatecheck.Pass, "READY at " + jobHead + " from u-rev", "user-indep"},
		{"an author's READY, then its own RETURN", []hubteams.Review{r4Record("u-rev", 1, r4Ready, nil),
			r4Record("user-indep", 2, r4Ready, nil), r4Record("user-indep", 3, r4Return, nil)}, gatecheck.Fail, "user-indep", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, board := r4Env(t)
			g8, answer := r4Gate(t, e, board, c.recs...)
			if g8.Value != c.value || !strings.Contains(g8.Text, c.text) || (c.absent != "" && strings.Contains(g8.Text, c.absent)) {
				t.Fatalf("G8 %s %q", g8.Value, g8.Text)
			}
			if c.value != gatecheck.Pass && answer == gatecheck.Merge {
				t.Fatalf("answer %s with G8 %s", answer, g8.Value)
			}
		})
	}
}
