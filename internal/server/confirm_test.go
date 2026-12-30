package server

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

// tokenRoutes are the member routes that take a session token, each of which
// confirms the token's session. POST /v1/crew/token does so for the handle
// refresh, whose form carries the token.
var tokenRoutes = strings.Fields(`
GET:/v1/crew/session POST:/v1/crew/session/leave POST:/v1/crew/steps/end POST:/v1/crew/team-name
GET:/v1/crew/projects GET:/v1/crew/requirements GET:/v1/crew/capabilities POST:/v1/crew/capabilities
GET:/v1/crew/inbox GET:/v1/crew/inbox/pending POST:/v1/crew/inbox/ack
POST:/v1/crew/pause-obeyed POST:/v1/crew/holds POST:/v1/crew/turns GET:/v1/crew/turns/totals
GET:/v1/crew/attempts POST:/v1/crew/attempts POST:/v1/crew/attempts/claim
POST:/v1/crew/attempts/{id}/accept POST:/v1/crew/attempts/{id}/answer POST:/v1/crew/attempts/{id}/confirm-delivery
POST:/v1/crew/attempts/{id}/confirm-stop POST:/v1/crew/attempts/{id}/decline POST:/v1/crew/attempts/{id}/finalize
GET:/v1/crew/attempts/{id}/handoff POST:/v1/crew/attempts/{id}/handoff POST:/v1/crew/attempts/{id}/release
POST:/v1/crew/attempts/{id}/review POST:/v1/crew/attempts/{id}/settle POST:/v1/crew/attempts/{id}/stop
POST:/v1/crew/attempts/{id}/withdraw POST:/v1/crew/attempts/{id}/work
GET:/v1/crew/escalations POST:/v1/crew/escalations POST:/v1/crew/pulls POST:/v1/crew/automations
POST:/v1/crew/token`)

// otherRoutes are the member routes without a session token. A token sent to
// one all the same confirms nothing.
var otherRoutes = strings.Fields(`POST:/v1/crew/challenges POST:/v1/crew/introspect POST:/v1/crew/coordination
POST:/v1/crew/invitations/begin POST:/v1/crew/invitations/complete`)

// memberSession is the member's session as the store holds it.
func (e *apiEnv) memberSession(t *testing.T, entry reply) store.Session {
	t.Helper()
	sess, err := e.store.GetSession(context.Background(), entry.body["session"].(map[string]any)["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

func (e *apiEnv) exec(t *testing.T, stmt string) {
	t.Helper()
	db, err := sql.Open("sqlite", e.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(stmt); err != nil {
		t.Fatal(err)
	}
}

// sendRoute asks route with token, without a body or a key: whatever it
// answers, it was asked with that token.
func (e *apiEnv) sendRoute(t *testing.T, route, token string) reply {
	t.Helper()
	method, path, _ := strings.Cut(route, ":")
	if path == TokenPath {
		return e.exchange(t, "refresh", refreshForm(token))
	}
	return e.send(t, method, strings.Replace(path, "{id}", "01a2b39b-e8c5-7000-a61b-61826dd02b31", 1), "", "", token, "")
}

// Every member route of the route table is in one of the two lists, so a new
// one fails here until it is put in one, and does then what its list says:
// each entry replaces the last one's session exactly when nothing confirmed
// it.
func TestEveryTokenRouteConfirms(t *testing.T) {
	raw, err := os.ReadFile(routesFile)
	if err != nil {
		t.Fatal(err)
	}
	var routes []string
	for _, line := range strings.Split(strings.TrimSpace(strings.ReplaceAll(string(raw), "\r\n", "\n")), "\n") {
		if method, path, _ := strings.Cut(line, " "); strings.HasPrefix(path, "/v1/crew/") {
			routes = append(routes, method+":"+path)
		}
	}
	listed := slices.Concat(tokenRoutes, otherRoutes)
	slices.Sort(routes)
	slices.Sort(listed)
	if !slices.Equal(routes, listed) {
		t.Fatalf("the member routes are\n%s\nthis test lists\n%s", strings.Join(routes, "\n"), strings.Join(listed, "\n"))
	}
	if len(tokenRoutes) != 37 {
		t.Fatalf("%d token routes, want 37", len(tokenRoutes))
	}
	for _, route := range routes {
		t.Run(route, func(t *testing.T) {
			e := setupAPI(t)
			entry := e.enter(t, "enter")
			token := entry.body["access_token"].(string)
			got := e.sendRoute(t, route, token)
			if got.status == http.StatusNotFound && got.body["code"] == "not_found" {
				t.Fatalf("the route was not reached: %s", got.raw)
			}
			if sess := e.memberSession(t, entry); sess.Confirmed != slices.Contains(tokenRoutes, route) {
				t.Fatalf("confirmed %v after %d %s", sess.Confirmed, got.status, got.raw)
			}
		})
	}
}

// What carries no valid token of the session does not confirm it: the
// entry's repeat, a resume, the hub's introspection of the handle, a token
// on an operator route, on an unknown path or with a wrong method, a
// mangled token, and the refresh of another grant.
func TestWhatDoesNotConfirm(t *testing.T) {
	e := setupAPI(t)
	form := e.entryForm(t)
	first := e.exchange(t, "enter", form)
	entry := e.exchange(t, "enter", form) // the repeat of a lost answer
	if entry.status != http.StatusOK {
		t.Fatalf("the repeat: %d %s", entry.status, entry.raw)
	}
	token, handle := entry.body["access_token"].(string), entry.body["aimem_handle"].(string)
	if !e.handleActive(t, handle) {
		t.Fatal("the handle is not active")
	}
	for name, send := range map[string]func() reply{
		"the lost token":          func() reply { return e.send(t, "GET", SessionPath, "", "", first.body["access_token"].(string), "") },
		"no token":                func() reply { return e.send(t, "GET", SessionPath, "", "", "", "") },
		"the handle":              func() reply { return e.send(t, "GET", SessionPath, "", "", handle, "") },
		"a longer token":          func() reply { return e.send(t, "GET", SessionPath, "", "", token+"x", "") },
		"an operator route":       func() reply { return e.send(t, "GET", opapi.TeamStatesPath, "", "", token, "") },
		"an unknown path":         func() reply { return e.send(t, "GET", SessionPath+"/", "", "", token, "") },
		"a wrong method":          func() reply { return e.send(t, "PUT", SessionPath, "", "", token, "") },
		"the refresh of a handle": func() reply { return e.exchange(t, "refresh", refreshForm(handle)) },
	} {
		if got := send(); got.status < 400 {
			t.Fatalf("%s: %d %s", name, got.status, got.raw)
		}
		if e.memberSession(t, entry).Confirmed {
			t.Fatalf("%s confirmed the session", name)
		}
	}
	resume := e.entryForm(t)
	resume.Del("team_id")
	resume.Set("session_id", e.memberSession(t, entry).ID)
	if got := e.exchange(t, "resume", resume); got.status != http.StatusOK || e.memberSession(t, entry).Confirmed {
		t.Fatalf("the resume: %d %s", got.status, got.raw)
	}
}

// Over the routes: an unconfirmed session is replaced and shown as such, a
// confirmed one is neither until its token has ended, the refusal names both
// ways back, and the log names each replacement.
func TestReplacementOverHTTP(t *testing.T) {
	e := setupAPI(t)
	state := func() opapi.MemberState {
		t.Helper()
		st, err := e.store.GetTeamState(context.Background(), operatorOf(t), e.teamID)
		if err != nil {
			t.Fatal(err)
		}
		return e.srv.teamStateOf(st, requestNow()).Members[0]
	}
	one := e.enter(t, "one")
	if m := state(); m.State != opapi.StateUnconfirmed || m.Session == nil || !m.Session.Unconfirmed {
		t.Fatalf("after the entry: %+v", m)
	}
	two := e.enter(t, "two")
	s1, s2 := e.memberSession(t, one), e.memberSession(t, two)
	if s1.State != store.SessionEnded || s2.State != store.SessionActive {
		t.Fatalf("the sessions: %+v, %+v", s1, s2)
	}
	if log := e.logs.String(); !strings.Contains(log, `"replaced":"`+s1.ID+`","session":"`+s2.ID+`"`) {
		t.Fatalf("the log does not name the replacement:\n%s", log)
	}
	refused(t, e.send(t, "GET", SessionPath, "", "", one.body["access_token"].(string), ""), http.StatusUnauthorized, "invalid_token")
	if got := e.send(t, "GET", SessionPath, "", "", two.body["access_token"].(string), ""); got.status != http.StatusOK {
		t.Fatalf("the status: %d %s", got.status, got.raw)
	}
	if m := state(); m.State != opapi.StateWorking || m.Session.Unconfirmed {
		t.Fatalf("after the first request: %+v", m)
	}
	kept := e.exchange(t, "three", e.entryForm(t))
	refused(t, kept, http.StatusConflict, "session_active")
	for _, say := range []string{"no launcher has renewed it for 8 hours", "aicrew member end-session --team-name TEAM --agent AGENT"} {
		if !strings.Contains(kept.raw, say) {
			t.Fatalf("the refusal does not say %q: %s", say, kept.raw)
		}
	}
	// Its launcher renewed nothing before the end: the next entry replaces it.
	e.exec(t, `UPDATE session_tokens SET expires_at = '2001-01-01T00:00:00.000000000Z' WHERE session_id = '`+s2.ID+`'`)
	refused(t, e.send(t, "GET", SessionPath, "", "", two.body["access_token"].(string), ""), http.StatusUnauthorized, "invalid_token")
	s4 := e.memberSession(t, e.enter(t, "four"))
	if got := e.memberSession(t, two); got.State != store.SessionEnded || s4.State != store.SessionActive {
		t.Fatalf("after the end: %+v, %+v", got, s4)
	}
	if log := e.logs.String(); !strings.Contains(log, `"msg":"an entry replaced the agent's earlier session, which was never used or not renewed","agent":"`+
		s2.AgentID+`","replaced":"`+s2.ID+`","session":"`+s4.ID+`"`) {
		t.Fatalf("the log does not name the replacement:\n%s", log)
	}
}

// A confirmation that cannot be written refuses the request as retryable,
// and nothing of the route happens; the same request later confirms.
func TestConfirmationThatFailsRefusesTheRequest(t *testing.T) {
	e := setupAPI(t)
	entry := e.enter(t, "enter")
	token := entry.body["access_token"].(string)
	e.exec(t, `CREATE TRIGGER full BEFORE UPDATE OF confirmed ON sessions BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	leave := func() reply { return e.send(t, "POST", LeavePath, "application/json", "leave", token, "{}") }
	refresh := func() reply { return e.exchange(t, "refresh", refreshForm(token)) }
	for name, send := range map[string]func() reply{"leave": leave, "refresh": refresh} {
		got := send()
		refused(t, got, http.StatusServiceUnavailable, "identity_unavailable")
		if got.body["retryable"] != true || (name == "refresh") != (got.body["error"] == "temporarily_unavailable") {
			t.Fatalf("%s: %s", name, got.raw)
		}
	}
	for _, route := range tokenRoutes {
		if got := e.sendRoute(t, route, token); got.status != http.StatusServiceUnavailable || got.body["code"] != "identity_unavailable" || got.body["retryable"] != true {
			t.Errorf("%s: %d %s", route, got.status, got.raw)
		}
	}
	if sess := e.memberSession(t, entry); sess.State != store.SessionActive || sess.Confirmed {
		t.Fatalf("the session: %+v", sess)
	}
	e.exec(t, `DROP TRIGGER full`)
	if got := refresh(); got.status != http.StatusOK || !e.memberSession(t, entry).Confirmed {
		t.Fatalf("the refresh again: %d %s", got.status, got.raw)
	}
	if got := leave(); got.status != http.StatusOK {
		t.Fatalf("the leave again: %d %s", got.status, got.raw)
	}
}

func operatorOf(t *testing.T) store.Caller {
	t.Helper()
	op, err := store.OperatorCaller("op-test")
	if err != nil {
		t.Fatal(err)
	}
	return op
}
