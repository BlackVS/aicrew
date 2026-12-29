package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/BlackVS/aicrew/internal/hubteams"
	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

// The acts that disable a member's hub name before they change the store
// (aicrew task R7; CREW-CONTRACT.md, "Removing a member and moving an
// agent"): the operator's removal, and a rebind at an invitation's
// completion (redemption.go). The store's hold on the agent's name keeps an
// ensure out of either (store.HoldAgentName).

// nameActBudget bounds an ensure, a removal and a completion from the
// request's entry: the wait for the agent's name and the hub's calls, and
// the commit of the last two. aicrewd's record of what the hub answered an
// ensure, and of a time the hub gave, is written outside it. It is shorter
// than writeTimeout, so that the refusal of an act that ran out of it can
// still be written.
const nameActBudget = 13 * time.Second

// nameActContext is the act's context: the request's values and the act's
// deadline. A caller that hangs up does not end the act, so that the agent's
// name is let go only once the hub has answered or the deadline has passed.
func nameActContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithDeadline(context.WithoutCancel(r.Context()), requestEntry(r).Add(nameActBudget))
}

// outOfTime makes the end of the act's deadline store.ErrInProgress.
func outOfTime(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w (%w)", store.ErrInProgress, err)
	}
	return err
}

// disableError is a hub name that was not disabled: a refusal code of the
// session API, what happened, and who does what next.
type disableError struct {
	code, message, next string
	retryAfter          time.Duration
}

func (e *disableError) Error() string { return e.code + ": " + e.message }

// disableName disables the membership's hub name on the hub of the alias,
// and answers it as the hub did. found is false when the hub has no name
// for the membership. Any other outcome is a *disableError.
func (s *Server) disableName(ctx context.Context, alias, teamID, agentID string) (n hubteams.TeamName, found bool, err error) {
	hub, ok := s.hubs[alias]
	switch {
	case !ok || hub.teams == nil:
		return n, false, disableRefusal(&hubteams.Error{Code: "hub_not_configured"})
	case !hub.teams.CanEnsureNames():
		return n, false, disableRefusal(&hubteams.Error{Code: hubteams.CodeNoTeamNames})
	}
	n, err = hub.teams.DisableTeamName(ctx, teamID, agentID)
	if hubteams.Code(err) == "name_not_found" {
		return hubteams.TeamName{}, false, nil
	}
	if err == nil && n.State != "disabled" {
		err = &hubteams.Error{Code: hubteams.CodeUnavailable, Reason: "state"}
	}
	if err != nil {
		s.holdRights(ctx, alias, err)
		d := disableRefusal(err)
		s.log.Warn("disable a member's hub name", "team", teamID, "agent", agentID, "code", d.code,
			"hub", hubteams.Code(err), "reason", hubReason(err))
		return hubteams.TeamName{}, false, d
	}
	s.log.Info("a member's hub name is disabled", "team", teamID, "agent", agentID, "name", n.Name)
	return n, true, nil
}

// disableRefusal words a disable that failed.
func disableRefusal(err error) *disableError {
	var e *hubteams.Error
	if !errors.As(err, &e) {
		e = &hubteams.Error{Code: hubteams.CodeUnavailable, Reason: "error"}
	}
	switch e.Code {
	case "hub_not_configured":
		return &disableError{code: e.Code, message: "aicrewd's configuration has no binding for the team's hub.",
			next: "The operator adds it (aicrew hub add) and restarts aicrewd; then repeat."}
	case hubteams.CodeNoTeamNames:
		return &disableError{code: e.Code, message: "The hub binding has no credential that can carry team.names.",
			next: "The operator moves the binding to one peer credential (aicrew hub add) and restarts aicrewd; then repeat."}
	case hubteams.CodeTeamNamesUnsupported:
		return &disableError{code: e.Code,
			message: "The hub takes no team.names call: its aimem is older than 0.28.0, or team.names is not on the list of aicrewd's peer credential.",
			next:    "The hub's administrator updates aimem, or issues the credential again with team.names; then repeat."}
	case "peer_unauthenticated", "peer_unknown", "peer_forbidden", "tls_required", "unsupported_version":
		return &disableError{code: "hub_peer_refused", message: "The hub refused aicrewd's peer credential (" + e.Code + ").",
			next: "The hub's administrator checks the peer registration and its credential; then repeat."}
	case "rate_limited":
		return &disableError{code: e.Code, message: "The hub limits how many calls it takes.",
			next: "Repeat after a short wait.", retryAfter: e.RetryAfter}
	case "invalid_request":
		return &disableError{code: "hub_refused_request", message: "The hub refused the request aicrewd formed.",
			next: "Report it: this is a defect of aicrewd."}
	case hubteams.CodeUnavailable:
		if e.Reason == "credential_file" {
			return &disableError{code: "name_outcome_unknown",
				message: "aicrewd could not read its peer credential file and sent nothing to the hub.",
				next:    "The operator checks the hub binding's peer_token_file; then repeat."}
		}
		return &disableError{code: "name_outcome_unknown",
			message: "The hub did not say that the name is disabled (" + e.Reason + "): it may be disabled or not.",
			next:    "Repeat: a repeat disables the name again.", retryAfter: e.RetryAfter}
	}
	return &disableError{code: "name_outcome_unknown",
		message: "The hub did not say that the name is disabled (" + e.Code + "): it may be disabled or not.",
		next:    "Repeat: a repeat disables the name again.", retryAfter: e.RetryAfter}
}

// leftDisabled is what a refusal after a disable adds.
const leftDisabled = "The hub had already disabled a hub name of the member: it stays disabled until the member's launcher " +
	"next enters or resumes."

// removeMember is POST /v1/admin/member/remove: the check of the member's
// open work, the disable of its hub name, and the removal, which checks the
// work again. The member's rights are the worker's to withdraw
// (directions.go). For a member already removed it disables the name again.
func (s *Server) removeMember(w http.ResponseWriter, r *http.Request, op store.Caller) (string, string) {
	var req opapi.MemberRemoveRequest
	if !adminBody(w, r, &req) {
		return opapi.CodeInvalid, ""
	}
	if req.TeamID == "" || req.AgentID == "" {
		adminRefuse(w, http.StatusBadRequest, opapi.CodeInvalid, "the body names the team and the agent by ID")
		return opapi.CodeInvalid, ""
	}
	ctx, cancel := nameActContext(r)
	defer cancel()
	fail := func(err error, disabled bool) (string, string) { return s.removalFail(w, err, disabled), "" }
	release, err := s.store.HoldAgentName(ctx, req.AgentID)
	if err != nil {
		return fail(err, false)
	}
	defer release()
	m, err := s.store.MemberToRemove(ctx, op, req.TeamID, req.AgentID)
	if err != nil {
		return fail(err, false)
	}
	out := opapi.MemberRemoval{TeamID: m.TeamID, AgentID: m.AgentID, Label: m.Label, AlreadyRemoved: m.Removed,
		HubName: opapi.HubNameNoHub}
	if m.Hub != "" {
		n, found, err := s.disableName(ctx, m.Hub, m.TeamID, m.AgentID)
		if err != nil {
			return fail(err, false)
		}
		out.HubName = opapi.HubNameNone
		if found {
			out.HubName, out.Name = opapi.HubNameDisabled, n.Name
		}
	}
	if !m.Removed {
		if err := s.store.RemoveMember(ctx, op, commandKey(), m.TeamID, m.AgentID, m.Revision, out.Name); err != nil {
			return fail(err, out.HubName == opapi.HubNameDisabled)
		}
		s.kickRights()
	}
	writeJSON(w, http.StatusOK, out)
	return "ok", m.TeamID
}

// restoreMember is POST /v1/admin/member/restore: the way back of a removed
// member. The hub is not asked: it enables the member's name at the ensure
// of the member's next entry, which has the proof of its user, and the
// worker gives the rights after that.
func (s *Server) restoreMember(w http.ResponseWriter, r *http.Request, op store.Caller) (string, string) {
	var req opapi.MemberRestoreRequest
	if !adminBody(w, r, &req) {
		return opapi.CodeInvalid, ""
	}
	ctx, cancel := nameActContext(r)
	defer cancel()
	m, err := s.store.RestoreMember(ctx, op, commandKey(), req.TeamID, req.AgentID)
	if err = outOfTime(err); errors.Is(err, store.ErrInProgress) {
		adminRefuse(w, http.StatusServiceUnavailable, opapi.CodeInProgress,
			"aicrewd ran out of time, or another act on this agent's hub name still runs; the member was not restored. Repeat.")
		return opapi.CodeInProgress, ""
	}
	if err != nil {
		return adminFail(w, err), ""
	}
	writeJSON(w, http.StatusOK, opapi.MemberRestoration{TeamID: m.TeamID, AgentID: m.AgentID, Label: m.Label, Role: string(m.Role),
		AlreadyMember: m.AlreadyMember, Name: m.Name, Paused: pauseOf(m.Paused), TeamPaused: pauseOf(m.TeamPaused)})
	return "ok", m.TeamID
}

// removalFail answers a removal that was refused. No refusal changes the
// store, but for the time that a hub's refusal gave (holdRights).
func (s *Server) removalFail(w http.ResponseWriter, err error, disabled bool) string {
	status, code, msg := http.StatusConflict, "", ""
	err = outOfTime(err)
	var d *disableError
	switch {
	case errors.As(err, &d):
		ref := sessionRefusals[d.code]
		status, code, msg = ref.status, d.code, "The member was not removed. "+d.message+" "+d.next
		setRetryAfter(w, d.retryAfter)
	case errors.Is(err, store.ErrWorkOutstanding):
		code, msg = opapi.CodeWorkOutstanding, "The member has open work in the team and was not removed. Repeat when the work has ended."
	case errors.Is(err, store.ErrInProgress):
		status, code = http.StatusServiceUnavailable, opapi.CodeInProgress
		msg = "aicrewd ran out of time, or another act on this agent's hub name still runs; the member was not removed. Repeat."
	case disabled && errors.Is(err, store.ErrRevisionConflict):
		code, msg = opapi.CodeRevisionConflict, "The membership changed meanwhile and was not removed. Repeat."
	case disabled:
		s.log.Error("a member was not removed after its hub name was disabled", "error", err.Error())
		status, code, msg = http.StatusInternalServerError, opapi.CodeInternal, "The member was not removed. Repeat."
	default:
		return adminFail(w, err)
	}
	if disabled {
		msg += " " + leftDisabled
	}
	adminRefuse(w, status, code, msg)
	return code
}
