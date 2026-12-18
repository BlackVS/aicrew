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
	"encoding/json"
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
	ans, a, err := s.gateAnswer(ctx, op, q.Get("attempt"))
	var gr *gateRefusal
	switch {
	case errors.As(err, &gr):
		adminRefuse(w, gr.status, gr.code, gr.msg)
		return gr.code, ""
	case err != nil:
		return adminFail(w, err), ""
	}
	out := opapi.GateAnswer{AttemptID: a.ID, Repository: ans.Repository, Number: ans.Number, Head: ans.Head,
		Answer: ans.Answer, Gates: make([]opapi.GateResult, 0, len(ans.Results))}
	for _, g := range ans.Results {
		out.Gates = append(out.Gates, opapi.GateResult{Gate: g.Gate, Value: g.Value, Text: g.Text})
	}
	writeJSON(w, http.StatusOK, out)
	return "ok", ""
}

// gateRefusal is a gate check that could not run for a reason of the
// attempt's or the hub's, with the answer the admin route gives.
type gateRefusal struct {
	status    int
	code, msg string
}

func (g *gateRefusal) Error() string { return g.msg }

// gateAnswer runs the hub's gate check of attempt id as c, within ctx's
// budget: the route's and the merge job's one check. A store error is
// returned as it is; any other reason it could not run is a *gateRefusal.
func (s *Server) gateAnswer(ctx context.Context, c store.Caller, id string) (gatecheck.Answer, store.Attempt, error) {
	subj, err := s.store.GateSubject(ctx, c, id)
	if err != nil {
		return gatecheck.Answer{}, store.Attempt{}, err
	}
	a := subj.Attempt
	if s.forgeIDs == nil {
		return gatecheck.Answer{}, a, &gateRefusal{http.StatusServiceUnavailable, opapi.CodeUnavailable,
			"the hub's forge identities are not open"}
	}
	host, path, err := forge.Repository(a.Repository.URL)
	if err != nil {
		return gatecheck.Answer{}, a, &gateRefusal{http.StatusConflict, opapi.CodeInvalid,
			"the attempt records no repository the gate check reads"}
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
	chk := &gatecheck.Checker{IDs: s.forgeIDs, Client: s.gateForge, Board: s.gateBoard(ctx, a.TeamID)}
	ans, err := chk.Check(ctx, gatecheck.Request{ProjectID: a.Task.ProjectID, Forge: forge.Kind(a.Repository.Kind),
		Host: host, Path: path, Number: subj.PullNumber, Attempt: in})
	if err != nil {
		return gatecheck.Answer{}, a, &gateRefusal{http.StatusConflict, opapi.CodeInvalid, err.Error()}
	}
	return ans, a, nil
}

// gateBoard is the team's hub's peer reads for the gate check, or nil when
// the team's hub has no client.
func (s *Server) gateBoard(ctx context.Context, teamID string) gatecheck.Board {
	if s.boardFn != nil {
		return s.boardFn(teamID)
	}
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
	g, _ := b.teams.(hubGateReads)
	return hubBoard{rc: rc, g: g}
}

// hubGateReads is the hub client's reads of G7 and G10: team.read's review
// gates and task.read's size (aicrew task 01a27602-e8f8).
type hubGateReads interface {
	ReadTeam(ctx context.Context, teamID string) (hubteams.Team, error)
	CanReadTasks() bool
	ReadTaskSize(ctx context.Context, project, taskID string) (hubteams.TaskSize, error)
}

// hubBoard is gatecheck.Board over a hub's client: G7 reads the project's
// review gates record from team.read, G10 the task's size from task.read
// (aimem 0.23.0). A client without those reads answers ErrNoPeerRead.
type hubBoard struct {
	rc hubReviews
	g  hubGateReads
}

// reviewGatesRecord reads the record as team.read gives it: its three keys
// always present, each by its exact spelling and once, a null value read as
// "". A record without one of them, with one named twice, or with a value of
// another kind, is not in the form, and gives no status.
func reviewGatesRecord(raw json.RawMessage) (status, review, reviewer string, ok bool) {
	rec, ok := hubteams.ExactKeys(raw, "status", "external_review", "external_reviewer")
	if !ok {
		return "", "", "", false
	}
	var vals [3]*string
	for i, key := range []string{"status", "external_review", "external_reviewer"} {
		v, present := rec[key]
		if !present || json.Unmarshal(v, &vals[i]) != nil {
			return "", "", "", false
		}
	}
	if vals[0] == nil {
		return "", "", "", false
	}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	return *vals[0], str(vals[1]), str(vals[2]), true
}

// ReviewGates reads the team and the project's record in it. A record that
// is absent or not of the form decodes to no status, which the gate reads
// as not in a form it reads.
func (b hubBoard) ReviewGates(ctx context.Context, teamID, project string) (gatecheck.ReviewGates, error) {
	if b.g == nil || !b.rc.CanRead() {
		return gatecheck.ReviewGates{}, gatecheck.ErrNoPeerRead
	}
	t, err := b.g.ReadTeam(ctx, teamID)
	if err != nil {
		return gatecheck.ReviewGates{}, errors.New(readFailure(err))
	}
	// G7's path is read once, from the answer's bytes and by exact keys
	// alone (return 3 of pull request 348); any other answer gives no
	// record, so G7 is unknown.
	gates, repository, err := hubteams.ProjectGates(t.Answer, teamID, project)
	if err != nil {
		return gatecheck.ReviewGates{}, err
	}
	g := gatecheck.ReviewGates{Repository: repository}
	if status, review, reviewer, ok := reviewGatesRecord(gates); ok {
		g.Status, g.ExternalReview, g.Reviewer = status, review, reviewer
	}
	return g, nil
}

// TaskSize reads the task through task.read. A binding of the six
// per-operation files holds no task.read credential.
func (b hubBoard) TaskSize(ctx context.Context, project, taskID string) (json.RawMessage, error) {
	if b.g == nil {
		return nil, gatecheck.ErrNoPeerRead
	}
	if !b.g.CanReadTasks() {
		return nil, gatecheck.ErrNoTaskRead
	}
	t, err := b.g.ReadTaskSize(ctx, project, taskID)
	if err != nil {
		return nil, errors.New(readFailure(err))
	}
	return t.Size, nil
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
