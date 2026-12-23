package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/BlackVS/aicrew/internal/hubteams"
	"github.com/BlackVS/aicrew/internal/store"
)

// A member's hub name (aimem docs/DESIGN-agent-messaging.md, section 10.2;
// aicrew task R3; CREW-CONTRACT.md, "A member's hub name"). A member asks,
// with its session token, that the hub ensure the name of its own
// membership; aicrewd forms the hub's request from the session alone (the
// team, the agent, the agent's label, the session's role and the redemption
// that entered or resumed it) and asks the team's hub through team.names.
// The hub's ensure is idempotent, so a repeat answers the same name; aicrewd
// records the name for the team's directions (directions.go).

// TeamNamePath is the ensure, POST {"client"} under the session token. It
// is not a step and needs no Idempotency-Key.
const TeamNamePath = "/v1/crew/team-name"

// maxTeamNameBody bounds the ensure's body.
const maxTeamNameBody = 1 << 10

// hubClients maps the client a member runs, in aicrew's words, to the
// hub's. The hub checks it on every ensure and stores it at the first.
var hubClients = map[string]string{
	"claude":   "claude-code",
	"opencode": "opencode",
}

// teamNameRetry is the next action of this route's retryable refusals. The
// shared table's texts for them speak of an entry's Idempotency-Key and
// secrets, which this route neither takes nor issues.
const teamNameRetry = "Repeat the ensure after Retry-After, or after a short wait without one; it takes no key, and a repeat answers the same name."

const completeAfterRepair = "Tell the operator what the message says; after the repair, begin the redemption again."

// routeNextActions are next actions a route answers in place of the shared
// table's, by route and code, wherever the route's refusal is written (the
// token check of stepRequestMax included).
var routeNextActions = map[string]map[string]string{
	http.MethodPost + " " + TeamNamePath: {
		"identity_unavailable": teamNameRetry,
		"request_in_progress":  teamNameRetry,
		"rate_limited":         teamNameRetry,
		"name_outcome_unknown": teamNameRetry,
	},
	// A completion's rebind, refused by the hub's disable (removal.go).
	http.MethodPost + " " + InvitationCompletePath: {
		"name_outcome_unknown":            "Complete again with the same Idempotency-Key and a new receipt for the challenge.",
		"hub_not_configured":              completeAfterRepair,
		hubteams.CodeNoTeamNames:          completeAfterRepair,
		hubteams.CodeTeamNamesUnsupported: completeAfterRepair,
		"hub_peer_refused":                completeAfterRepair,
		"hub_refused_request":             completeAfterRepair,
	},
}

// teamNameAnswer is the ensure's answer.
type teamNameAnswer struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	State   string `json:"state"`
	Created bool   `json:"created"`
}

func (s *Server) registerTeamName() {
	s.handle(http.MethodPost, TeamNamePath, s.ensureTeamName)
}

func (s *Server) ensureTeamName(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Client string `json:"client"`
	}
	token, _, ok := s.stepRequestMax(w, r, false, &in, maxTeamNameBody)
	if !ok {
		return
	}
	client, known := hubClients[in.Client]
	if !known {
		s.refuseSessionSaying(w, r, "invalid_request", false, 0, "The client is claude or opencode.")
		return
	}
	m, err := s.store.TeamNameWithToken(r.Context(), token)
	if err != nil {
		s.refuseSession(w, r, refusalCode(err), false, 0)
		return
	}
	// A removal or a rebind of the agent that runs now ends this session or
	// is refused: the ensure waits for it and reads the session again. From
	// there on the member's hang-up does not stop it, so that the hub's
	// answer is known before the agent's name is let go.
	ctx, cancel := nameActContext(r, true)
	defer cancel()
	release, err := s.store.HoldAgentName(ctx, m.AgentID)
	if err == nil {
		defer release()
		m, err = s.store.TeamNameWithToken(ctx, token)
	}
	if err != nil {
		code, message := refusalCode(outOfTime(err)), ""
		if code == "request_in_progress" {
			message = "Another ensure, a removal or a rebind of this agent still runs; the hub was not asked."
		}
		s.refuseSessionSaying(w, r, code, false, 0, message)
		return
	}
	hub, configured := s.hubs[m.Hub]
	switch {
	case m.Hub == "" || !configured:
		s.refuseSession(w, r, "hub_not_configured", false, 0)
		return
	case hub.teams == nil || !hub.teams.CanEnsureNames():
		s.refuseSession(w, r, hubteams.CodeNoTeamNames, false, 0)
		return
	case m.RedemptionID == "":
		s.refuseSession(w, r, "redemption_absent", false, 0)
		return
	}
	n, err := hub.teams.EnsureTeamName(ctx, m.TeamID, m.AgentID, hubteams.TeamNameRequest{
		RedemptionID: m.RedemptionID, Label: m.Label, Client: client, Role: string(m.Role)})
	if err != nil {
		s.holdRights(ctx, m.Hub, err)
		code, message, retryAfter := teamNameRefusal(err)
		s.log.Warn("ensure a member's hub name", "team", m.TeamID, "agent", m.AgentID, "code", code, "hub", hubteams.Code(err),
			"reason", hubReason(err))
		s.refuseSessionSaying(w, r, code, false, retryAfter, message)
		return
	}
	// The directions of the team apply to the name from now on. A failure
	// here changes nothing for the member; its next ensure records it.
	if old, err := s.store.RecordTeamName(context.WithoutCancel(ctx), store.ReconcilerCaller(), m.TeamID, m.AgentID, n.Name); err != nil {
		s.log.Error("a member's hub name was not recorded", "team", m.TeamID, "agent", m.AgentID, "error", err.Error())
	} else {
		if old != "" {
			s.log.Warn("the hub answers another name for a member; rights to the old name cannot be withdrawn by aicrewd",
				"team", m.TeamID, "agent", m.AgentID, "old", old, "name", n.Name)
		}
		s.kickRights()
	}
	writeJSON(w, http.StatusOK, teamNameAnswer{Name: n.Name, Address: n.Address, State: n.State, Created: n.Created})
}

// teamNameRefusal maps a failed ensure to the member's refusal: its code,
// a message in place of the code's own ("" keeps it) and the hub's
// Retry-After.
func teamNameRefusal(err error) (string, string, time.Duration) {
	var e *hubteams.Error
	if !errors.As(err, &e) {
		return "name_outcome_unknown", "", 0
	}
	switch e.Code {
	case hubteams.CodeTeamNamesUnsupported:
		if e.PeerList {
			return e.Code, "The hub registers no team names yet: team.names is not on the list of the credential in " +
				"peer_token_file; the operator issues the credential again with it.", 0
		}
		return e.Code, "", 0
	case "redemption_unknown", "user_disabled", "owner_mismatch", "name_disabled", "profile_disabled":
		return e.Code, "", 0
	case "name_taken", "name_invalid":
		return e.Code, e.Message, 0
	case "not_found":
		return "team_not_registered", "", 0
	case "peer_unauthenticated", "peer_unknown", "tls_required", "unsupported_version":
		return "hub_peer_refused", "The hub refused aicrewd's peer credential (" + e.Code + "); the operator checks the " +
			"peer registration and its credential.", 0
	case "rate_limited", "request_in_progress", "identity_unavailable":
		return e.Code, "", e.RetryAfter
	case "invalid_request":
		return "hub_refused_request", "", 0
	case hubteams.CodeUnavailable:
		if e.Reason == "credential_file" {
			return "name_outcome_unknown", "aicrewd could not read its peer credential file; nothing was sent to the hub. " +
				"The operator checks the binding's peer_token_file; then ensure again.", 0
		}
		return "name_outcome_unknown", "The hub did not answer (" + e.Reason + "): the outcome is unknown, and the hub may " +
			"have registered the name. Ensure again: a repeat answers the same name.", e.RetryAfter
	}
	return "name_outcome_unknown", "The hub's answer is not one aicrewd knows (" + e.Code + "): the outcome is unknown. " +
		"Ensure again: a repeat answers the same name.", 0
}

// hubReason is a hub error's fixed reason, for the log.
func hubReason(err error) string {
	var e *hubteams.Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ""
}
