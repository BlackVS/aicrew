package server

// The internal review in the team state (aicrew task 01a2607b-34e1;
// docs/DESIGN-HOST-BOUNDARY.md, 12.2): who holds the architect or reviewer
// role in the team, read from the team's hub with team.read, and, for each
// open attempt with a pull request, its task's review records read with
// review.read and counted by package reviewcount at the head aicrewd last
// recorded. The state reports; nothing here decides a merge.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/BlackVS/aicrew/internal/hubteams"
	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/reviewcount"
	"github.com/BlackVS/aicrew/internal/store"
)

// hubReviews is what the team state asks of a hub's role and review reads;
// *hubteams.Client is the real one. A hub client without it reads none.
type hubReviews interface {
	CanRead() bool
	CanReadReviews() bool
	ReadRoleHolders(ctx context.Context, teamID string) (hubteams.RoleHolders, error)
	ReadTaskReviews(ctx context.Context, teamID, project, taskID string) (hubteams.TaskReviews, error)
}

// reviewReadBudget bounds every hub read of one team-state request, all of
// its teams together, so that the reply is written well inside the
// server's write deadline (writeTimeout) and the CLI's request timeout: a
// read the budget ends answers unknown, and the rest of the state is still
// delivered.
const reviewReadBudget = 7 * time.Second

// internalReviewBudget is reviewReadBudget; a test shortens it.
var internalReviewBudget = reviewReadBudget

// reviewReads is the context for one request's hub reads, from start, the
// request's entry (requestEntry).
func reviewReads(ctx context.Context, start time.Time) (context.Context, context.CancelFunc) {
	return context.WithDeadline(ctx, start.Add(internalReviewBudget))
}

// Reasons the internal review is unknown before any read.
const (
	reviewNoHub        = "no_hub_client"
	reviewNoTeamRead   = "no_team_read_credential"
	reviewNoReviewRead = "no_review_read_credential"
	reviewUnmapped     = "author_unmapped"
	reviewNoOutsider   = "no_holder_outside_authors"
	reviewAcceptedPull = "accepted_pull_differs"
)

// withInternalReviews fills the team's and each open attempt's internal
// review in out, from st as the store read it. ctx carries the request's
// read budget (reviewReads).
func (s *Server) withInternalReviews(ctx context.Context, st store.TeamState, out *opapi.TeamState) {
	var rc hubReviews
	if b, ok := s.hubs[st.Hub]; ok && b.teams != nil {
		rc, _ = b.teams.(hubReviews)
	}
	team := teamReviewOf(ctx, rc, st.TeamID)
	out.InternalReview = &team
	for i, m := range st.Members {
		a := m.OpenAttempt
		if a == nil || a.Review == nil || i >= len(out.Members) || out.Members[i].OpenAttempt == nil {
			continue
		}
		r := s.attemptReviewOf(ctx, rc, st.TeamID, a, team)
		out.Members[i].OpenAttempt.InternalReview = &r
	}
}

// teamReviewOf reads the team's role holders.
func teamReviewOf(ctx context.Context, rc hubReviews, teamID string) opapi.TeamReview {
	switch {
	case rc == nil:
		return opapi.TeamReview{State: opapi.ReviewUnknown, Reason: reviewNoHub}
	case !rc.CanRead():
		return opapi.TeamReview{State: opapi.ReviewUnknown, Reason: reviewNoTeamRead}
	}
	h, err := rc.ReadRoleHolders(ctx, teamID)
	if err != nil {
		return opapi.TeamReview{State: opapi.ReviewUnknown, Reason: readFailure(err)}
	}
	if len(h.Holders) == 0 {
		return opapi.TeamReview{State: opapi.ReviewNoHolder}
	}
	out := opapi.TeamReview{State: opapi.ReviewHolders, Holders: []opapi.RoleHolder{}}
	for _, x := range h.Holders {
		out.Holders = append(out.Holders, opapi.RoleHolder{UserID: x.UserID, UserName: x.UserName, Role: x.Role, Source: x.Source, Until: x.Until})
	}
	return out
}

// attemptReviewOf counts the attempt's task's records at the head aicrewd
// last recorded for its pull request.
func (s *Server) attemptReviewOf(ctx context.Context, rc hubReviews, teamID string, a *store.MemberAttempt, team opapi.TeamReview) opapi.AttemptReview {
	subj := a.Review
	out := opapi.AttemptReview{PullURL: subj.PullURL, Head: subj.Head, HeadSource: subj.HeadSource, HeadObservedAt: subj.ObservedAt}
	var res reviewcount.Result
	switch {
	case subj.AcceptedPull > 0:
		// The report is of another pull request than the accepted one,
		// whose URL and forge head aicrewd does not record: none of the
		// report's values is shown, and the gate check counts.
		out = opapi.AttemptReview{}
		res = reviewcount.Unknown(fmt.Sprintf("%s: pull request %d was accepted, not the last reported one; aicrew gate %s counts its reviews",
			reviewAcceptedPull, subj.AcceptedPull, a.ID))
	case rc == nil:
		res = reviewcount.Unknown(reviewNoHub)
	case !rc.CanReadReviews():
		res = reviewcount.Unknown(reviewNoReviewRead)
	case len(subj.Unmapped) > 0:
		res = reviewcount.Unknown(reviewUnmapped)
		out.Unmapped = subj.Unmapped
	default:
		read, err := rc.ReadTaskReviews(ctx, teamID, a.Task.ProjectID, a.Task.TaskID)
		if err != nil {
			res = reviewcount.Unknown(readFailure(err))
			break
		}
		res = reviewcount.Count(reviewcount.Input{ServiceID: s.cfg.ServiceID, TeamID: teamID, AttemptID: a.ID,
			PullRequest: subj.PullURL, Head: subj.Head, Authors: subj.Authors}, read)
	}
	sum := res.Summary
	out.State, out.Reason = sum.State, sum.Reason
	out.ReadyReviewer, out.ReadyArchitect, out.Blocking = sum.ReadyReviewer, sum.ReadyArchitect, sum.Blocking
	out.OwnerRisk, out.Full = sum.OwnerRisk, sum.Full
	if len(res.Records) > 0 {
		out.Records = map[string]int{}
		for _, r := range res.Records {
			out.Records[r.Reason]++
		}
	}
	// The reason explains an attempt with nothing counted only: a role
	// granted between the two reads leaves a counted READY or RETURN with
	// no holder in the earlier team read.
	if out.Reason == "" && out.State == reviewcount.StateNone && !holderOutside(team, subj.Authors) {
		out.Reason = reviewNoOutsider
	}
	return out
}

// holderOutside reports whether a role holder the team read names is not
// one of the authors; an unknown team read answers true, so that no reason
// is claimed it did not see.
func holderOutside(team opapi.TeamReview, authors []string) bool {
	if team.State == opapi.ReviewUnknown {
		return true
	}
	for _, h := range team.Holders {
		author := false
		for _, a := range authors {
			if h.UserID == a {
				author = true
				break
			}
		}
		if !author {
			return true
		}
	}
	return false
}

// readFailure names a failed hub read: the hub's refusal code, or
// hub_unavailable with the failed step.
func readFailure(err error) string {
	code := hubteams.Code(err)
	if reason := hubteams.NotOnList(err); reason != "" {
		return code + ": " + reason
	}
	if code == "" {
		return hubteams.CodeUnavailable
	}
	if code == hubteams.CodeUnavailable {
		var e *hubteams.Error
		if errors.As(err, &e) && e.Reason != "" {
			return code + ":" + e.Reason
		}
	}
	return code
}
