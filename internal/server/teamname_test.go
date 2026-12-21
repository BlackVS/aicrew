package server

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/hubteams"
	"github.com/BlackVS/aicrew/internal/opapi"
)

// namesHub is the team's hub with team.names: it records each ensure and
// answers err when it is set, else the name. perOp makes it a binding of
// per-operation files, which cannot carry team.names.
type namesHub struct {
	*grantingHub
	mu    sync.Mutex
	perOp bool
	err   error
	asked []ensureCall
}

type ensureCall struct {
	team, agent string
	req         hubteams.TeamNameRequest
}

func (h *namesHub) CanEnsureNames() bool { return !h.perOp }
func (h *namesHub) EnsureTeamName(_ context.Context, team, agent string, req hubteams.TeamNameRequest) (hubteams.TeamName, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked = append(h.asked, ensureCall{team, agent, req})
	if h.err != nil {
		return hubteams.TeamName{}, h.err
	}
	return hubteams.TeamName{Name: req.Label + ".crew", Address: "hub:" + req.Label + ".crew", State: "active",
		OriginTeam: team, OriginAgent: agent, Created: len(h.asked) == 1}, nil
}

func (h *namesHub) calls() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.asked)
}

func setupNames(t *testing.T) (*coordEnv, *namesHub) {
	t.Helper()
	h := &namesHub{grantingHub: &grantingHub{grants: []string{"project-example"}}}
	return setupCoordinationWith(t, true, WithHub(coordHubAlias, coordHub, h)), h
}

func (e *coordEnv) ensureName(t *testing.T, token string, body any) reply {
	t.Helper()
	return e.call(t, token, TeamNamePath, "", body)
}

// sessionUnchanged fails unless the member's token still authenticates at
// the generation it entered with (criterion 4).
func (e *coordEnv) sessionUnchanged(t *testing.T, m member) {
	t.Helper()
	b, err := e.store.AuthenticateSessionToken(context.Background(), m.token)
	if err != nil || b.SessionID != m.sess.ID || b.Generation != m.sess.Generation {
		t.Fatalf("the member's session changed: %+v, %v", b, err)
	}
}

func refusedAs(t *testing.T, r reply, status int, code string) {
	t.Helper()
	if r.status != status || r.body["code"] != code {
		t.Fatalf("want %d %s, got %d %s", status, code, r.status, r.raw)
	}
}

// R3, criteria 2 and 3: the ensure asks the hub for the caller's own
// membership, formed from its session alone: the team, the agent, the
// agent's label, the session's role and the session's redemption; the
// client is the only field, mapped from aicrew's words to the hub's.
func TestEnsureTeamNameAsksForTheCallersMembership(t *testing.T) {
	e, h := setupNames(t)
	r := e.ensureName(t, e.worker.token, map[string]any{"client": "claude"})
	if r.status != http.StatusOK || len(r.body) != 4 || r.body["name"] != "worker.crew" || r.body["address"] != "hub:worker.crew" ||
		r.body["state"] != "active" || r.body["created"] != true {
		t.Fatalf("the ensure: %d %s", r.status, r.raw)
	}
	r = e.ensureName(t, e.lead.token, map[string]any{"client": "opencode"})
	if r.status != http.StatusOK || r.body["name"] != "lead.crew" || r.body["created"] != false {
		t.Fatalf("the coordinator's ensure: %d %s", r.status, r.raw)
	}
	want := []ensureCall{
		{e.team.ID, e.worker.agent.ID, hubteams.TeamNameRequest{RedemptionID: "redemption-worker", Label: "worker", Client: "claude-code", Role: "worker"}},
		{e.team.ID, e.lead.agent.ID, hubteams.TeamNameRequest{RedemptionID: "redemption-lead", Label: "lead", Client: "opencode", Role: "coordinator"}},
	}
	if len(h.asked) != len(want) || h.asked[0] != want[0] || h.asked[1] != want[1] {
		t.Fatalf("asked %+v", h.asked)
	}
	// A repeat asks the same thing again.
	if r := e.ensureName(t, e.worker.token, map[string]any{"client": "claude"}); r.status != http.StatusOK || h.asked[2] != want[0] {
		t.Fatalf("the repeat: %d %s, asked %+v", r.status, r.raw, h.asked[2])
	}
	e.sessionUnchanged(t, e.worker)
}

// Everything refused before the hub is asked: no session, a body that is
// not one object with exactly a known client, and a field that would name
// another membership.
func TestEnsureTeamNameRefusedBeforeTheHub(t *testing.T) {
	e, h := setupNames(t)
	refusedAs(t, e.ensureName(t, "", map[string]any{"client": "claude"}), http.StatusUnauthorized, "invalid_token")
	refusedAs(t, e.ensureName(t, "not-a-token", map[string]any{"client": "claude"}), http.StatusUnauthorized, "invalid_token")
	for name, body := range map[string]any{
		"no body":        nil,
		"empty object":   map[string]any{},
		"empty client":   map[string]any{"client": ""},
		"the hub's word": map[string]any{"client": "claude-code"},
		"another case":   map[string]any{"client": "Claude"},
		"a space":        map[string]any{"client": " claude"},
		"codex, not yet": map[string]any{"client": "codex"},
		"a number":       map[string]any{"client": 1},
		"another team":   map[string]any{"client": "claude", "team_id": e.team.ID},
		"another agent":  map[string]any{"client": "claude", "agent_id": e.lead.agent.ID},
		"a label":        map[string]any{"client": "claude", "label": "lead"},
		"a redemption":   map[string]any{"client": "claude", "redemption_id": "redemption-lead"},
	} {
		r := e.ensureName(t, e.worker.token, body)
		if r.status != http.StatusBadRequest || r.body["code"] != "invalid_request" {
			t.Errorf("%s: %d %s", name, r.status, r.raw)
		}
	}
	// The body's bound: a valid object padded with JSON whitespace to the
	// bound reaches the hub; one byte over is refused before it.
	padded := func(n int) string {
		obj := `{"client":"claude"}`
		return obj[:len(obj)-1] + strings.Repeat(" ", n-len(obj)) + "}"
	}
	for _, c := range []struct {
		size   int
		status int
		calls  int
	}{{1024, http.StatusOK, 1}, {1025, http.StatusBadRequest, 1}} {
		raw := padded(c.size)
		req, _ := http.NewRequest(http.MethodPost, e.url(TeamNamePath), strings.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+e.worker.token)
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if len(raw) != c.size || resp.StatusCode != c.status || h.calls() != c.calls {
			t.Fatalf("a body of %d bytes: %d, the hub asked %d times", len(raw), resp.StatusCode, h.calls())
		}
	}
	h.asked = nil

	if r := e.ensureName(t, e.worker.token, map[string]any{"client": "x"}); r.body["message"] != "The client is claude or opencode." {
		t.Fatalf("the client's message: %s", r.raw)
	}
	if h.calls() != 0 {
		t.Fatalf("the hub was asked %d times", h.calls())
	}
	e.sessionUnchanged(t, e.worker)

	// encoding/json reads a key in another case, and the last of a repeated
	// key, as every session route does. The client chooses no membership,
	// so both ask for the caller's own name as "claude".
	for _, raw := range []string{`{"Client":"claude"}`, `{"client":"opencode","client":"claude"}`} {
		req, _ := http.NewRequest(http.MethodPost, e.url(TeamNamePath), strings.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+e.worker.token)
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d", raw, resp.StatusCode)
		}
	}
	for _, c := range h.asked {
		if c.agent != e.worker.agent.ID || c.req.Client != "claude-code" {
			t.Fatalf("asked %+v", c)
		}
	}
}

// The session's own states and the binding's, each answered before the hub
// is asked; the session is unchanged by any of them.
func TestEnsureTeamNameSessionAndBinding(t *testing.T) {
	e, h := setupNames(t)
	db, err := sql.Open("sqlite", e.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}

	// A session entered before schema 44.
	exec(`UPDATE sessions SET redemption_id = '' WHERE id = ?`, e.worker.sess.ID)
	refusedAs(t, e.ensureName(t, e.worker.token, map[string]any{"client": "claude"}), http.StatusConflict, "redemption_absent")
	exec(`UPDATE sessions SET redemption_id = 'redemption-worker' WHERE id = ?`, e.worker.sess.ID)

	// A binding of per-operation files.
	h.perOp = true
	r := e.ensureName(t, e.worker.token, map[string]any{"client": "claude"})
	refusedAs(t, r, http.StatusConflict, "team_names_no_credential")
	if r.body["message"] != "The hub binding has no credential that can carry team.names: move it to one peer credential (aicrew hub add)." {
		t.Fatalf("the per-operation message: %s", r.raw)
	}
	h.perOp = false

	// A team whose hub is not configured, or names none.
	for _, hub := range []string{"elsewhere", ""} {
		exec(`UPDATE teams SET hub = ? WHERE id = ?`, hub, e.team.ID)
		refusedAs(t, e.ensureName(t, e.worker.token, map[string]any{"client": "claude"}), http.StatusConflict, "hub_not_configured")
	}
	exec(`UPDATE teams SET hub = ? WHERE id = ?`, coordHubAlias, e.team.ID)

	// The store cannot read the redemption at that moment: no hub call.
	exec(`ALTER TABLE sessions RENAME COLUMN redemption_id TO redemption_gone`)
	if r := e.ensureName(t, e.worker.token, map[string]any{"client": "claude"}); r.status != http.StatusServiceUnavailable ||
		r.body["code"] != "identity_unavailable" || r.body["next_action"] != teamNameRetry {
		t.Fatalf("the store cannot answer: %d %s", r.status, r.raw)
	}
	exec(`ALTER TABLE sessions RENAME COLUMN redemption_gone TO redemption_id`)

	if h.calls() != 0 {
		t.Fatalf("the hub was asked %d times", h.calls())
	}
	e.sessionUnchanged(t, e.worker)

	// A left session: its token no longer authenticates.
	if r := e.call(t, e.indep.token, LeavePath, "leave-indep", nil); r.status != http.StatusOK {
		t.Fatalf("leave: %d %s", r.status, r.raw)
	}
	refusedAs(t, e.ensureName(t, e.indep.token, map[string]any{"client": "claude"}), http.StatusUnauthorized, "invalid_token")
}

// A paused member and a paused team ensure as usual: the route reads no
// pause, starts no turn and changes no session.
func TestEnsureTeamNameWhilePaused(t *testing.T) {
	e, h := setupNames(t)
	for _, p := range []struct{ path, agent string }{{opapi.MemberPausePath, e.worker.agent.ID}, {opapi.TeamPausePath, ""}} {
		var res opapi.PauseResult
		if got := e.adminCall(t, http.MethodPost, p.path, e.opToken, nil,
			opapi.PauseRequest{TeamID: e.team.ID, AgentID: p.agent}, &res); got.status != http.StatusOK {
			t.Fatalf("%s: %d %s", p.path, got.status, got.raw)
		}
		if r := e.ensureName(t, e.worker.token, map[string]any{"client": "claude"}); r.status != http.StatusOK {
			t.Fatalf("paused by %s: %d %s", p.path, r.status, r.raw)
		}
	}
	if h.calls() != 2 {
		t.Fatalf("the hub was asked %d times", h.calls())
	}
	e.sessionUnchanged(t, e.worker)
}

// Each answer of the hub, as the member's side is told it (the table "The
// hub's answers to the ensure" of pull request 358).
func TestEnsureTeamNameHubAnswers(t *testing.T) {
	e, h := setupNames(t)
	notOnList := &hubteams.Error{Code: hubteams.CodeTeamNamesUnsupported, PeerList: true,
		Reason: "team.names is not on the list of the credential in peer_token_file"}
	for _, c := range []struct {
		err       error
		status    int
		code      string
		retryable bool
		message   string
	}{
		{&hubteams.Error{Code: hubteams.CodeTeamNamesUnsupported, Reason: "the hub's aimem has no team.names operation yet"},
			http.StatusNotImplemented, "team_names_unsupported", false,
			"The hub registers no team names yet: its aimem has no team.names operation."},
		{notOnList, http.StatusNotImplemented, "team_names_unsupported", false,
			"The hub registers no team names yet: team.names is not on the list of the credential in peer_token_file; " +
				"the operator issues the credential again with it."},
		{&hubteams.Error{Code: "redemption_unknown"}, http.StatusForbidden, "redemption_unknown", false, ""},
		{&hubteams.Error{Code: "user_disabled"}, http.StatusForbidden, "user_disabled", false, ""},
		{&hubteams.Error{Code: "owner_mismatch"}, http.StatusConflict, "owner_mismatch", false, ""},
		{&hubteams.Error{Code: "name_taken", Message: "the hub name worker.crew is registered with another origin"},
			http.StatusConflict, "name_taken", false, "the hub name worker.crew is registered with another origin"},
		{&hubteams.Error{Code: "name_taken"}, http.StatusConflict, "name_taken", false, "The hub name is registered with another origin."},
		{&hubteams.Error{Code: "name_invalid", Message: "a name is 1 to 64 characters long"}, http.StatusConflict, "name_invalid", false,
			"a name is 1 to 64 characters long"},
		{&hubteams.Error{Code: "name_disabled"}, http.StatusForbidden, "name_disabled", false, ""},
		{&hubteams.Error{Code: "not_found"}, http.StatusConflict, "team_not_registered", false,
			"The hub has no profile of this service for the team, or one made without a name."},
		{&hubteams.Error{Code: "profile_disabled"}, http.StatusForbidden, "profile_disabled", false, ""},
		{&hubteams.Error{Code: "peer_unauthenticated"}, http.StatusBadGateway, "hub_peer_refused", false,
			"The hub refused aicrewd's peer credential (peer_unauthenticated); the operator checks the peer registration and its credential."},
		{&hubteams.Error{Code: "tls_required"}, http.StatusBadGateway, "hub_peer_refused", false, ""},
		{&hubteams.Error{Code: "invalid_request"}, http.StatusBadGateway, "hub_refused_request", false, ""},
		{&hubteams.Error{Code: "rate_limited", Retryable: true, RetryAfter: 7 * time.Second}, http.StatusTooManyRequests, "rate_limited", true, ""},
		{&hubteams.Error{Code: "identity_unavailable", Retryable: true}, http.StatusServiceUnavailable, "identity_unavailable", true, ""},
		{&hubteams.Error{Code: "request_in_progress", Retryable: true, RetryAfter: 2 * time.Second}, http.StatusServiceUnavailable,
			"request_in_progress", true, ""},
		{&hubteams.Error{Code: hubteams.CodeUnavailable, Retryable: true, Reason: "timeout"}, http.StatusServiceUnavailable,
			"name_outcome_unknown", true, "The hub did not answer (timeout): the outcome is unknown, and the hub may have " +
				"registered the name. Ensure again: a repeat answers the same name."},
		{&hubteams.Error{Code: hubteams.CodeUnavailable, Retryable: true, Reason: "credential_file"}, http.StatusServiceUnavailable,
			"name_outcome_unknown", true, "aicrewd could not read its peer credential file; nothing was sent to the hub. " +
				"The operator checks the binding's peer_token_file; then ensure again."},
		{&hubteams.Error{Code: "name_inactive"}, http.StatusServiceUnavailable, "name_outcome_unknown", true,
			"The hub's answer is not one aicrewd knows (name_inactive): the outcome is unknown. Ensure again: a repeat answers the same name."},
	} {
		h.err = c.err
		r := e.ensureName(t, e.worker.token, map[string]any{"client": "claude"})
		if r.status != c.status || r.body["code"] != c.code || r.body["retryable"] != c.retryable ||
			(c.message != "" && r.body["message"] != c.message) {
			t.Errorf("%v: %d %s", c.err, r.status, r.raw)
		}
		if c.retryable && r.body["next_action"] != teamNameRetry {
			t.Errorf("%v: next action %q", c.err, r.body["next_action"])
		}
		if lower := strings.ToLower(fmt.Sprint(r.body["next_action"], " ", r.body["message"])); strings.Contains(lower, "key") &&
			!strings.Contains(lower, "takes no key") || strings.Contains(lower, "secret") {
			t.Errorf("%v: the refusal speaks of a key or secrets: %s", c.err, r.raw)
		}
		if c.code == "rate_limited" && r.header.Get("Retry-After") != "7" {
			t.Errorf("rate limited: Retry-After %q", r.header.Get("Retry-After"))
		}
		if strings.Contains(r.raw, "redemption-worker") {
			t.Errorf("%v: the answer carries the redemption: %s", c.err, r.raw)
		}
	}
	e.sessionUnchanged(t, e.worker)
}
