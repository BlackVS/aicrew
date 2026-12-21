package hubteams

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// The hub's team.names operation (aimem docs/DESIGN-agent-messaging.md,
// section 10.2; aicrew task R3):
//
//	PUT    .../team-names/{team_id}/members/{agent_id}                   ensure
//	POST   .../team-names/{team_id}/members/{agent_id}/disable           disable
//	PUT    .../team-names/{team_id}/members/{agent_id}/rights/{sender}   give a right
//	DELETE .../team-names/{team_id}/members/{agent_id}/rights/{sender}   withdraw it
//
// Only the one peer credential can carry team.names: a binding of the
// per-operation files has none, and every method answers it as
// CodeNoTeamNames before any call.

const (
	// CodeNoTeamNames is a binding of per-operation credential files: none
	// of them can carry team.names.
	CodeNoTeamNames = "team_names_no_credential"
	// CodeTeamNamesUnsupported is a hub that registers no team names yet:
	// its aimem has no team.names (it answers the route without a refusal
	// envelope), or team.names is not on the credential's list.
	CodeTeamNamesUnsupported = "team_names_unsupported"
)

// TeamName is a member's hub name as the hub answers an ensure or a
// disable.
type TeamName struct {
	Name        string `json:"name"`
	Address     string `json:"address"`
	State       string `json:"state"`
	OriginTeam  string `json:"origin_team"`
	OriginAgent string `json:"origin_agent"`
	Created     bool   `json:"created"`
}

// TeamNameRequest is an ensure's body: the redemption that proves the
// member's hub user, the label the hub forms the name from at the first
// ensure, the client and the role.
type TeamNameRequest struct {
	RedemptionID string `json:"redemption_id"`
	Label        string `json:"label"`
	Client       string `json:"client"`
	Role         string `json:"role"`
}

// CanEnsureNames says the client holds a credential that can carry
// team.names: only the one peer credential can.
func (c *Client) CanEnsureNames() bool { return c.cfg.PeerTokenFile != "" }

// EnsureTeamName ensures the hub name of the membership (teamID, agentID):
// it registers it at the first call and answers the same name at every
// later one. A refusal keeps the hub's code; no answer is CodeUnavailable,
// whose outcome is unknown.
func (c *Client) EnsureTeamName(ctx context.Context, teamID, agentID string, req TeamNameRequest) (TeamName, error) {
	path, err := c.teamNamePath(teamID, agentID)
	if err != nil {
		return TeamName{}, err
	}
	if req.RedemptionID == "" {
		return TeamName{}, &Error{Code: "invalid_request", Reason: "redemption_id"}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return TeamName{}, unavailable("request")
	}
	return c.teamNameCall(ctx, http.MethodPut, path, body)
}

// DisableTeamName disables the membership's hub name.
func (c *Client) DisableTeamName(ctx context.Context, teamID, agentID string) (TeamName, error) {
	path, err := c.teamNamePath(teamID, agentID)
	if err != nil {
		return TeamName{}, err
	}
	return c.teamNameCall(ctx, http.MethodPost, path+"/disable", nil)
}

// TeamNameRight is a right the hub gave: sender may write to name.
type TeamNameRight struct {
	Name    string `json:"name"`
	Sender  string `json:"sender"`
	GivenAt string `json:"given_at"`
}

// GiveTeamNameRight gives sender the right to write to the membership's
// hub name.
func (c *Client) GiveTeamNameRight(ctx context.Context, teamID, agentID, sender string) (TeamNameRight, error) {
	path, err := c.teamRightPath(teamID, agentID, sender)
	if err != nil {
		return TeamNameRight{}, err
	}
	var raw json.RawMessage
	if err := c.call(ctx, http.MethodPut, path, c.cfg.PeerTokenFile, nil, &raw); err != nil {
		return TeamNameRight{}, teamNamesError(err)
	}
	var out struct {
		Name    *string `json:"name"`
		Sender  *string `json:"sender"`
		GivenAt *string `json:"given_at"`
	}
	if strictDecode(raw, &out) != nil || out.Name == nil || out.Sender == nil || out.GivenAt == nil || *out.Name == "" {
		return TeamNameRight{}, unavailable("answer")
	}
	return TeamNameRight{Name: *out.Name, Sender: *out.Sender, GivenAt: *out.GivenAt}, nil
}

// WithdrawTeamNameRight withdraws sender's right to write to the
// membership's hub name.
func (c *Client) WithdrawTeamNameRight(ctx context.Context, teamID, agentID, sender string) error {
	path, err := c.teamRightPath(teamID, agentID, sender)
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := c.call(ctx, http.MethodDelete, path, c.cfg.PeerTokenFile, nil, &raw); err != nil {
		return teamNamesError(err)
	}
	var out struct {
		Withdrawn *bool `json:"withdrawn"`
	}
	if strictDecode(raw, &out) != nil || out.Withdrawn == nil || !*out.Withdrawn {
		return unavailable("answer")
	}
	return nil
}

func (c *Client) teamNamePath(teamID, agentID string) (string, error) {
	switch {
	case !c.CanEnsureNames():
		return "", &Error{Code: CodeNoTeamNames, Reason: "the hub binding has no credential that can carry team.names: " +
			"move it to one peer credential (aicrew hub add)"}
	case !validID(teamID):
		return "", &Error{Code: "invalid_request", Reason: "team_id"}
	case !validID(agentID):
		return "", &Error{Code: "invalid_request", Reason: "agent_id"}
	}
	return "team-names/" + url.PathEscape(teamID) + "/members/" + url.PathEscape(agentID), nil
}

func (c *Client) teamRightPath(teamID, agentID, sender string) (string, error) {
	path, err := c.teamNamePath(teamID, agentID)
	if err != nil {
		return "", err
	}
	if !validID(sender) {
		return "", &Error{Code: "invalid_request", Reason: "sender"}
	}
	return path + "/rights/" + url.PathEscape(sender), nil
}

// teamNameCall is an ensure or a disable, whose answer is the name read by
// exact keys, every one present.
func (c *Client) teamNameCall(ctx context.Context, method, path string, body []byte) (TeamName, error) {
	var raw json.RawMessage
	if err := c.call(ctx, method, path, c.cfg.PeerTokenFile, body, &raw); err != nil {
		return TeamName{}, teamNamesError(err)
	}
	var out struct {
		Name        *string `json:"name"`
		Address     *string `json:"address"`
		State       *string `json:"state"`
		OriginTeam  *string `json:"origin_team"`
		OriginAgent *string `json:"origin_agent"`
		Created     *bool   `json:"created"`
	}
	if strictDecode(raw, &out) != nil || out.Name == nil || out.Address == nil || out.State == nil ||
		out.OriginTeam == nil || out.OriginAgent == nil || out.Created == nil || *out.Name == "" {
		return TeamName{}, unavailable("answer")
	}
	return TeamName{Name: *out.Name, Address: *out.Address, State: *out.State, OriginTeam: *out.OriginTeam,
		OriginAgent: *out.OriginAgent, Created: *out.Created}, nil
}

// teamNamesError reads the two answers of a hub that registers no team
// names: a 403 or 404 without a refusal envelope (aimem before team.names
// answers any route its peer credential does not reach so, its generic
// "peer credential is not authorized for this endpoint"), and
// peer_forbidden for the one peer credential (team.names is not on its
// list).
func teamNamesError(err error) error {
	e, ok := err.(*Error)
	if !ok {
		return err
	}
	switch {
	case e.Code == CodeUnavailable && e.Reason == "status" && (e.Status == http.StatusForbidden || e.Status == http.StatusNotFound):
		return &Error{Code: CodeTeamNamesUnsupported, Reason: "the hub's aimem has no team.names operation yet", Status: e.Status}
	case e.PeerList:
		return &Error{Code: CodeTeamNamesUnsupported, Reason: e.Reason, Status: e.Status, PeerList: true}
	}
	return e
}
