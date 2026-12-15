package server

// The hub's gate check of an attempt's pull request (aicrew task
// 01a2607b-34f3; docs/DESIGN-HOST-BOUNDARY.md, sections 11 and 12), for
// the operator and an architect credential: GET /v1/admin/gate?attempt=ID.
// aicrewd reads every gate itself: the attempt from its own store, the
// project's repository from the team's live read, the forge's gates with
// the hub's forge identity, and the board's through the hub's peer reads.
// Nothing a member's host reports is an input, and nothing is written.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/gatecheck"
	"github.com/BlackVS/aicrew/internal/hubteams"
	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

// gateBudget bounds every read of one gate check, so that the answer is
// written well inside the server's write deadline (writeTimeout): a read
// the budget ends is unknown, never a pass.
const gateBudget = 12 * time.Second

func (s *Server) registerGate() {
	s.handle(http.MethodGet, opapi.GatePath, s.adminRoute("gate.check", true, s.gateCheck))
}

// gateCheck is GET /v1/admin/gate?attempt=ID. adminRoute has checked the
// credential before this runs, so an unknown attempt answers 404 only to a
// caller that may read it.
func (s *Server) gateCheck(w http.ResponseWriter, r *http.Request, op store.Caller) (string, string) {
	// A query that does not parse is refused before any read: URL.Query
	// would drop the malformed pair and look up the rest.
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		adminRefuse(w, http.StatusBadRequest, opapi.CodeInvalid, "the query does not parse")
		return opapi.CodeInvalid, ""
	}
	for name, v := range q {
		if name != "attempt" || len(v) != 1 {
			adminRefuse(w, http.StatusBadRequest, opapi.CodeInvalid, "the only parameter is attempt, once")
			return opapi.CodeInvalid, ""
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), gateBudget)
	defer cancel()
	id := q.Get("attempt")
	subj, err := s.store.GateSubject(ctx, op, id)
	if err != nil {
		return adminFail(w, err), ""
	}
	a := subj.Attempt
	if s.forgeIDs == nil {
		adminRefuse(w, http.StatusServiceUnavailable, opapi.CodeUnavailable, "the hub's forge identities are not open")
		return opapi.CodeUnavailable, ""
	}
	host, path, err := forge.Repository(a.Repository.URL)
	if err != nil {
		adminRefuse(w, http.StatusConflict, opapi.CodeInvalid, "the attempt records no repository the gate check reads")
		return opapi.CodeInvalid, ""
	}
	in := &gatecheck.Attempt{ID: a.ID, ServiceID: s.cfg.ServiceID, TeamID: a.TeamID, TaskProject: a.Task.ProjectID,
		TaskID: a.Task.TaskID, State: string(a.State), Phase: string(a.Phase), AcceptedResult: a.AcceptedResult,
		AcceptedHead: a.AcceptedHead, LatestResult: subj.LatestResult, StepPending: subj.StepPending, Stop: string(a.Stop), Branch: a.Branch}
	if rv := subj.Review; rv != nil {
		in.Authors, in.Unmapped = rv.Authors, rv.Unmapped
	}
	switch g, code := s.peekGrant(ctx, a.TeamID, a.Task); {
	case code == "project_not_granted", code == "" && g.Repository == nil:
		in.Unbound = true
	case code != "":
		in.BindingUnread = true
	default:
		in.BindingChanged = !sameBinding(g.Repository, a.Repository.Kind, a.Repository.URL, a.Repository.Access)
	}
	c := &gatecheck.Checker{IDs: s.forgeIDs, Client: s.gateForge, Board: s.gateBoard(ctx, a.TeamID)}
	ans, err := c.Check(ctx, gatecheck.Request{ProjectID: a.Task.ProjectID, Forge: forge.Kind(a.Repository.Kind),
		Host: host, Path: path, Number: subj.PullNumber, Attempt: in})
	if err != nil {
		adminRefuse(w, http.StatusConflict, opapi.CodeInvalid, err.Error())
		return opapi.CodeInvalid, ""
	}
	out := opapi.GateAnswer{AttemptID: a.ID, Repository: ans.Repository, Number: ans.Number, Head: ans.Head,
		Answer: ans.Answer, Gates: make([]opapi.GateResult, 0, len(ans.Results))}
	for _, g := range ans.Results {
		out.Gates = append(out.Gates, opapi.GateResult{Gate: g.Gate, Value: g.Value, Text: g.Text})
	}
	writeJSON(w, http.StatusOK, out)
	return "ok", ""
}

// gateBoard is the team's hub's peer reads for the gate check, or nil when
// the team's hub has no client.
func (s *Server) gateBoard(ctx context.Context, teamID string) gatecheck.Board {
	t, err := s.store.GetTeam(ctx, teamID)
	if err != nil {
		return nil
	}
	b, ok := s.hubs[t.Hub]
	if !ok || b.teams == nil {
		return nil
	}
	rc, ok := b.teams.(hubReviews)
	if !ok {
		return nil
	}
	return hubBoard{rc}
}

// hubBoard is gatecheck.Board over a hub's client. The project's review
// gates record and a task's typed size are not in the peer reads aicrewd
// holds yet (aimem task 01a27321-3c3e, and a task.read credential after
// it), so G7 and G10 read unknown.
type hubBoard struct{ rc hubReviews }

func (hubBoard) ReviewGates(context.Context, string, string) (gatecheck.ReviewGates, error) {
	return gatecheck.ReviewGates{}, gatecheck.ErrNoPeerRead
}

func (hubBoard) TaskSize(context.Context, string, string) (string, error) {
	return "", gatecheck.ErrNoPeerRead
}

func (b hubBoard) TaskReviews(ctx context.Context, teamID, project, taskID string) (hubteams.TaskReviews, error) {
	if !b.rc.CanReadReviews() {
		return hubteams.TaskReviews{}, errors.New(reviewNoReviewRead)
	}
	t, err := b.rc.ReadTaskReviews(ctx, teamID, project, taskID)
	if err != nil {
		return t, errors.New(readFailure(err))
	}
	return t, nil
}

func (b hubBoard) RoleHolders(ctx context.Context, teamID string) (hubteams.RoleHolders, error) {
	if !b.rc.CanRead() {
		return hubteams.RoleHolders{}, errors.New(reviewNoTeamRead)
	}
	h, err := b.rc.ReadRoleHolders(ctx, teamID)
	if err != nil {
		return h, errors.New(readFailure(err))
	}
	return h, nil
}
