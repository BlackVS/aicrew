package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

func (e *coordEnv) endSession(t *testing.T, token string, body any, out any) reply {
	t.Helper()
	return e.adminCall(t, http.MethodPost, opapi.MemberEndSessionPath, token, nil, body, out)
}

func (e *coordEnv) active(t *testing.T, m member) bool {
	t.Helper()
	sess, err := e.store.GetSession(context.Background(), m.sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	return sess.State == store.SessionActive
}

// The route never acts without a session ID: none of the three spellings of
// a missing one means "whatever is active".
func TestEndSessionWithoutASessionID(t *testing.T) {
	e := setupCoordination(t)
	team, agent := e.team.ID, e.worker.agent.ID
	for name, body := range map[string]map[string]any{
		"absent": {"team_id": team, "agent_id": agent},
		"empty":  {"team_id": team, "agent_id": agent, "session_id": ""},
		"null":   {"team_id": team, "agent_id": agent, "session_id": nil},
	} {
		t.Run(name, func(t *testing.T) {
			adminRefused(t, e.endSession(t, e.opToken, body, nil), http.StatusBadRequest, opapi.CodeInvalid)
			if !e.active(t, e.worker) {
				t.Fatal("the member's session was ended")
			}
		})
	}
}

// The operator's end of a member's session: its answers, what the ended
// token can do, and that the member's launcher can enter again.
func TestEndSessionRoute(t *testing.T) {
	e := setupCoordination(t)
	ctx := context.Background()
	req := opapi.MemberEndSessionRequest{TeamID: e.team.ID, AgentID: e.worker.agent.ID, SessionID: e.worker.sess.ID}
	edit := func(f func(*opapi.MemberEndSessionRequest)) opapi.MemberEndSessionRequest { r := req; f(&r); return r }

	_, architect, err := e.store.IssueArchitectCredential(ctx, e.op, "arch", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	for name, token := range map[string]string{"none": "", "member": e.worker.token, "coordinator": e.lead.token, "architect": architect} {
		if got := e.endSession(t, token, req, nil); got.status != http.StatusUnauthorized || got.body["code"] != opapi.CodeUnauthorized {
			t.Fatalf("%s: %d %s", name, got.status, got.raw)
		}
		e.srv.admin.failures = newLimiter(AdminFailuresPerMinute, 1)
	}
	for name, c := range map[string]struct {
		body   any
		status int
		code   string
	}{
		"no team":                  {edit(func(r *opapi.MemberEndSessionRequest) { r.TeamID = "" }), 400, opapi.CodeInvalid},
		"no agent":                 {edit(func(r *opapi.MemberEndSessionRequest) { r.AgentID = "" }), 400, opapi.CodeInvalid},
		"an unknown field":         {map[string]string{"team_id": req.TeamID, "agent_id": req.AgentID, "session_id": req.SessionID, "force": "1"}, 400, opapi.CodeInvalid},
		"a number for a session":   {map[string]any{"team_id": req.TeamID, "agent_id": req.AgentID, "session_id": 1}, 400, opapi.CodeInvalid},
		"an unknown team":          {edit(func(r *opapi.MemberEndSessionRequest) { r.TeamID = "nope" }), 404, opapi.CodeNotFound},
		"an unknown agent":         {edit(func(r *opapi.MemberEndSessionRequest) { r.AgentID = "nope" }), 404, opapi.CodeNotFound},
		"an unknown session":       {edit(func(r *opapi.MemberEndSessionRequest) { r.SessionID = "nope" }), 404, opapi.CodeNotFound},
		"another member's session": {edit(func(r *opapi.MemberEndSessionRequest) { r.SessionID = e.lead.sess.ID }), 404, opapi.CodeNotFound},
	} {
		if got := e.endSession(t, e.opToken, c.body, nil); got.status != c.status || got.body["code"] != c.code {
			t.Fatalf("%s: %d %s", name, got.status, got.raw)
		}
	}
	if !e.active(t, e.worker) || !e.active(t, e.lead) {
		t.Fatal("a refused call ended a session")
	}

	var res opapi.MemberSessionEnd
	want := opapi.MemberSessionEnd{TeamID: req.TeamID, AgentID: req.AgentID, SessionID: req.SessionID, Ended: true}
	if got := e.endSession(t, e.opToken, req, &res); got.status != http.StatusOK || res != want {
		t.Fatalf("the end: %d %s", got.status, got.raw)
	}
	if s := e.teamState(t)[req.AgentID]; s.Session != nil || s.State != opapi.StateOffline {
		t.Fatalf("the member after it: %+v", s)
	}
	if got := e.get(t, e.worker.token, SessionPath); got.status != http.StatusUnauthorized {
		t.Fatalf("the ended session's token: %d %s", got.status, got.raw)
	}
	if !strings.Contains(e.logs.String(), `"action":"member.end-session","outcome":"ok","id":"`+req.SessionID+`"`) {
		t.Fatal("the log does not name the ended session")
	}
	res = opapi.MemberSessionEnd{}
	want.Ended = false
	if got := e.endSession(t, e.opToken, req, &res); got.status != http.StatusOK || res != want {
		t.Fatalf("a repeat: %d %s", got.status, got.raw)
	}
	fresh, err := e.store.StartSession(ctx, e.worker.caller, "again", req.TeamID)
	if err != nil {
		t.Fatal(err)
	}
	if got := e.endSession(t, e.opToken, req, nil); got.status != http.StatusConflict || got.body["code"] != opapi.CodeRevisionConflict ||
		!strings.Contains(got.raw, fresh.ID) {
		t.Fatalf("the old session beside the new one: %d %s", got.status, got.raw)
	}
	if sess, err := e.store.GetSession(ctx, fresh.ID); err != nil || sess.State != store.SessionActive {
		t.Fatalf("the new session: %+v %v", sess, err)
	}
}

// The refusal that a locked-out member's launcher logs names the command.
func TestSessionActiveNamesTheCommand(t *testing.T) {
	e := setupCoordination(t)
	_, err := e.store.StartSession(context.Background(), e.worker.caller, "second", e.team.ID)
	if !errors.Is(err, store.ErrSessionActive) {
		t.Fatal(err)
	}
	next := sessionRefusals["session_active"].nextAction
	if !strings.Contains(next, "aicrew member end-session --team-name TEAM --agent AGENT") || strings.Contains(next, "new proof") {
		t.Fatalf("next action: %q", next)
	}
}
