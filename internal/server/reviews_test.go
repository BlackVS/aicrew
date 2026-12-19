package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/hubteams"
	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

type fakeReviews struct {
	read, reviews bool
	holders       hubteams.RoleHolders
	holdersErr    error
	records       hubteams.TaskReviews
	recordsErr    error
	calls         int
}

func (f *fakeReviews) CanRead() bool        { return f.read }
func (f *fakeReviews) CanReadReviews() bool { return f.reviews }
func (f *fakeReviews) ReadRoleHolders(context.Context, string) (hubteams.RoleHolders, error) {
	return f.holders, f.holdersErr
}
func (f *fakeReviews) ReadTaskReviews(context.Context, string, string, string) (hubteams.TaskReviews, error) {
	f.calls++
	return f.records, f.recordsErr
}

// The team state's internal review: the holders, and the count at the
// recorded head, unknown with its reason when anything is missing.
func TestInternalReviewState(t *testing.T) {
	const team, svc = "team-1", "svc"
	head := strings.Repeat("ab", 20)
	pull := "https://forge.example/o/r/pulls/7"
	s := &Server{cfg: Config{ServiceID: svc}}
	a := &store.MemberAttempt{ID: "att-1", Task: store.TaskRef{HubID: "hub", ProjectID: "p", TaskID: "task"},
		Review: &store.ReviewSubject{PullURL: pull, Head: head, HeadSource: store.HeadFromPullObservation, Authors: []string{"u-author"}}}
	rec := func(writer string, roles ...string) hubteams.Review {
		return hubteams.Review{ID: "r-" + writer, TaskID: "task", TaskSequence: 1, Sequence: 1,
			Writer: hubteams.ReviewWriter{Kind: "user", UserID: writer, Name: writer},
			Team:   hubteams.ReviewTeam{ServiceID: svc, TeamID: team}, Context: hubteams.ReviewContext{Mode: "personal"},
			At: time.Unix(1, 0), Changed: json.RawMessage("null"), Project: "p", WriterRoles: roles,
			Record: hubteams.ReviewContent{PullRequest: pull, Subject: hubteams.ReviewSubject{Kind: "head", Value: head},
				Verdict: "READY_FOR_HUMAN_MERGE", Level: "high"}}
	}
	reviewer := hubteams.RoleHolders{TeamID: team, Enabled: true, Holders: []hubteams.RoleHolder{{UserID: "u-rev", Role: "reviewer", Source: "assigned"}}}
	ready := hubteams.TaskReviews{ServiceID: svc, TeamID: team, Project: "p", TaskID: "task", Reviews: []hubteams.Review{rec("u-rev", "reviewer")}}
	ret := rec("u-rev", "reviewer")
	ret.Record.Verdict = "RETURN_TO_IMPLEMENTATION"
	returned := hubteams.TaskReviews{ServiceID: svc, TeamID: team, Project: "p", TaskID: "task", Reviews: []hubteams.Review{ret}}

	f := &fakeReviews{read: true, reviews: true, holders: reviewer, records: ready}
	tr := teamReviewOf(context.Background(), f, team)
	got := s.attemptReviewOf(context.Background(), f, team, a, tr)
	if tr.State != opapi.ReviewHolders || got.State != "ready" || got.Head != head || got.HeadSource != "pull_observation" ||
		got.Records["counted"] != 1 || got.Reason != "" {
		t.Fatalf("a holder's READY: %+v %+v", tr, got)
	}

	cases := map[string]struct {
		rc      hubReviews
		subject *store.ReviewSubject
		team    string
		state   string
		reason  string
	}{
		"no hub client":      {nil, a.Review, opapi.ReviewUnknown, "unknown", reviewNoHub},
		"no review.read":     {&fakeReviews{read: true, holders: reviewer}, a.Review, opapi.ReviewHolders, "unknown", reviewNoReviewRead},
		"no team.read":       {&fakeReviews{reviews: true, records: ready}, a.Review, opapi.ReviewUnknown, "ready", ""},
		"a failed read":      {&fakeReviews{read: true, reviews: true, holders: reviewer, recordsErr: &hubteams.Error{Code: hubteams.CodeUnavailable, Reason: "shape"}}, a.Review, opapi.ReviewHolders, "unknown", "hub_unavailable:shape"},
		"a refused read":     {&fakeReviews{read: true, reviews: true, holders: reviewer, recordsErr: &hubteams.Error{Code: "task_not_found"}}, a.Review, opapi.ReviewHolders, "unknown", "task_not_found"},
		"an unmapped author": {&fakeReviews{read: true, reviews: true, holders: reviewer, records: ready}, &store.ReviewSubject{PullURL: pull, Head: head, Authors: []string{"u-author"}, Unmapped: []string{"agent-x"}}, opapi.ReviewHolders, "unknown", reviewUnmapped},
		"only the author holds a role": {&fakeReviews{read: true, reviews: true, records: hubteams.TaskReviews{ServiceID: svc, TeamID: team, Project: "p", TaskID: "task", Reviews: []hubteams.Review{}},
			holders: hubteams.RoleHolders{TeamID: team, Enabled: true, Holders: []hubteams.RoleHolder{{UserID: "u-author", Role: "reviewer", Source: "taken"}}}}, a.Review, opapi.ReviewHolders, "none", reviewNoOutsider},
		// The role was granted between the holder read and the task read:
		// the READY counts, and no reason says that no one outside the
		// authors holds a role.
		"a role granted between the reads": {&fakeReviews{read: true, reviews: true, records: ready,
			holders: hubteams.RoleHolders{TeamID: team, Enabled: true, Holders: []hubteams.RoleHolder{{UserID: "u-author", Role: "reviewer", Source: "taken"}}}}, a.Review, opapi.ReviewHolders, "ready", ""},
		// The same with the new holder's RETURN: blocked, and no reason.
		"a role granted between the reads, then a RETURN": {&fakeReviews{read: true, reviews: true, records: returned,
			holders: hubteams.RoleHolders{TeamID: team, Enabled: true, Holders: []hubteams.RoleHolder{{UserID: "u-author", Role: "reviewer", Source: "taken"}}}}, a.Review, opapi.ReviewHolders, "blocked", ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			at := *a
			at.Review = c.subject
			tr := teamReviewOf(context.Background(), c.rc, team)
			got := s.attemptReviewOf(context.Background(), c.rc, team, &at, tr)
			if tr.State != c.team || got.State != c.state || got.Reason != c.reason {
				t.Fatalf("team %+v, attempt %+v", tr, got)
			}
		})
	}
	// An accept of another pull request than the reported one (task
	// 01a2876a-a849): unknown, naming the accepted number and the gate
	// command, before any read, with none of the report's values shown.
	// The reason comes before every other way to unknown.
	for name, rc := range map[string]hubReviews{
		"readable":       &fakeReviews{read: true, reviews: true, holders: reviewer, records: ready},
		"no hub client":  nil,
		"no review.read": &fakeReviews{read: true, holders: reviewer},
	} {
		t.Run("an accept of another pull request, "+name, func(t *testing.T) {
			at := *a
			at.Review = &store.ReviewSubject{PullURL: pull, Head: head, HeadSource: store.HeadFromPullObservation,
				ObservedAt: "2026-12-19T00:00:00Z", Authors: []string{"u-author"}, Unmapped: []string{"agent-x"}, AcceptedPull: 12}
			got := s.attemptReviewOf(context.Background(), rc, team, &at, teamReviewOf(context.Background(), rc, team))
			want := "accepted_pull_differs: pull request 12 was accepted, not the last reported one; aicrew gate att-1 counts its reviews"
			if got.State != "unknown" || got.Reason != want || got.PullURL != "" || got.Head != "" || got.HeadSource != "" ||
				got.HeadObservedAt != "" || got.Records != nil || got.ReadyReviewer != nil || got.Unmapped != nil {
				t.Fatalf("%+v", got)
			}
			if f, ok := rc.(*fakeReviews); ok && f.calls != 0 {
				t.Fatalf("read %d times", f.calls)
			}
		})
	}
	// An unmapped author is decided before any read.
	f = &fakeReviews{read: true, reviews: true, holders: reviewer, records: ready}
	at := *a
	at.Review = &store.ReviewSubject{PullURL: pull, Head: head, Unmapped: []string{"agent-x"}}
	if s.attemptReviewOf(context.Background(), f, team, &at, teamReviewOf(context.Background(), f, team)); f.calls != 0 {
		t.Fatalf("read %d times with an unmapped author", f.calls)
	}
}
