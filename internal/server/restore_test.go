package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

func (e *lifeEnv) restore(t *testing.T, agent string) (opapi.MemberRestoration, reply) {
	t.Helper()
	var out opapi.MemberRestoration
	r := e.adminCall(t, http.MethodPost, opapi.MemberRestorePath, e.opToken, nil, opapi.MemberRestoreRequest{TeamID: e.team.ID, AgentID: agent}, &out)
	return out, r
}

func (e *lifeEnv) mustRemove(t *testing.T, agent string) {
	t.Helper()
	if _, r := e.remove(t, agent); r.status != http.StatusOK {
		t.Fatalf("remove: %d %s", r.status, r.raw)
	}
	e.srv.rightsPass(context.Background())
}

func (e *lifeEnv) mustRestore(t *testing.T, agent string, already bool) opapi.MemberRestoration {
	t.Helper()
	got, r := e.restore(t, agent)
	if r.status != http.StatusOK || got.AgentID != agent || got.AlreadyMember != already {
		t.Fatalf("restore: %d %s", r.status, r.raw)
	}
	return got
}

// allRights are the rights that stand on the hub, sorted.
func (e *lifeEnv) allRights() []string {
	e.h.mailHub.mu.Lock()
	defer e.h.mailHub.mu.Unlock()
	var out []string
	for k := range e.h.rights {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (e *lifeEnv) stateOf(t *testing.T, agent string) opapi.MemberState {
	t.Helper()
	var st opapi.TeamState
	e.adminCall(t, http.MethodGet, opapi.TeamStatePath, e.opToken, map[string][]string{"id": {e.team.ID}}, nil, &st)
	for _, m := range st.Members {
		if m.AgentID == agent {
			return m
		}
	}
	t.Fatalf("agent %s is not a member: %+v", agent, st)
	return opapi.MemberState{}
}

// The plain restore: the member is back in its role without a call to the
// hub, with its pause, its unread note and its direction; its next entry has
// the hub enable the same name, and the same rights stand as before. A
// repeat changes nothing.
func TestRestoreBringsTheMemberBack(t *testing.T) {
	e := setupLife(t)
	ctx, id := context.Background(), e.worker.agent.ID
	if _, err := e.store.SetDirection(ctx, e.op, "to-lead", e.team.ID, store.Direction{From: store.DirectionEnd{Kind: store.EndMember, Ref: id},
		To: store.DirectionEnd{Kind: store.EndCoordinator}, On: true}); err != nil {
		t.Fatal(err)
	}
	e.srv.rightsPass(ctx)
	rights := e.allRights()
	if !slices.Contains(rights, "worker.crew>"+e.lead.agent.ID) || !slices.Contains(rights, "lead.crew>"+id) {
		t.Fatalf("rights before: %q", rights)
	}
	if _, err := e.store.SetPause(ctx, e.op, "hold", e.team.ID, id, true, "a check"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Nudge(ctx, e.op, "note", e.team.ID, id, "read this later"); err != nil {
		t.Fatal(err)
	}
	unread := e.stateOf(t, id).Unacknowledged
	e.mustRemove(t, id)
	e.h.asked()
	if left := e.rightsOf(id); left != "" {
		t.Fatalf("rights after the removal: %q", left)
	}

	got := e.mustRestore(t, id, false)
	if got.TeamID != e.team.ID || got.Label != "worker" || got.Role != "worker" || got.Name != "worker.crew" || got.Paused == nil ||
		got.Paused.Reason != "a check" || got.TeamPaused != nil {
		t.Fatalf("the answer: %+v", got)
	}
	if asked := e.h.asked(); asked != "" || e.h.state(e.team.ID, id) != "disabled" {
		t.Fatalf("the hub was asked %q, the name is %s", asked, e.h.state(e.team.ID, id))
	}
	if m := e.stateOf(t, id); m.Session != nil || m.Unacknowledged != unread || unread == 0 || m.Paused == nil || m.OpenAttempt != nil {
		t.Fatalf("the member after the restore: %+v, want %d unread", m, unread)
	}
	// The session from before the removal stays ended.
	e.ensured(t, e.worker.token, http.StatusUnauthorized, "invalid_token")

	before := e.dump(t)
	e.mustRestore(t, id, true)
	e.same(t, "the repeat", before)

	if r := e.ensured(t, e.enter(t, id, "worker", e.team.ID), http.StatusOK, ""); r.body["name"] != "worker.crew" || r.body["created"] != false {
		t.Fatalf("the ensure after the restore: %s", r.raw)
	}
	e.srv.rightsPass(ctx)
	if now := e.allRights(); !slices.Equal(now, rights) || e.h.state(e.team.ID, id) != "active" {
		t.Fatalf("rights %q, want %q; the name is %s", now, rights, e.h.state(e.team.ID, id))
	}
}

// The team's pause is said; a team without a hub has no name to say.
func TestRestoreInAPausedTeamWithoutAHub(t *testing.T) {
	e := setupLife(t)
	ctx, id := context.Background(), e.worker.agent.ID
	alone, err := e.store.CreateTeam(ctx, e.op, "alone", store.NewTeam{Name: "alone"})
	if err == nil {
		_, err = e.store.AddMember(ctx, e.op, "alone-1", alone.ID, id, store.RoleIndependent)
	}
	if err == nil {
		_, err = e.store.SetPause(ctx, e.op, "alone-2", alone.ID, "", true, "")
	}
	if err != nil {
		t.Fatal(err)
	}
	req := opapi.MemberRemoveRequest{TeamID: alone.ID, AgentID: id}
	if r := e.adminCall(t, http.MethodPost, opapi.MemberRemovePath, e.opToken, nil, req, nil); r.status != http.StatusOK {
		t.Fatalf("remove: %d %s", r.status, r.raw)
	}
	var got opapi.MemberRestoration
	r := e.adminCall(t, http.MethodPost, opapi.MemberRestorePath, e.opToken, nil, req, &got)
	if r.status != http.StatusOK || got.Role != "independent" || got.Name != "" || got.Paused != nil || got.TeamPaused == nil {
		t.Fatalf("restore: %d %s", r.status, r.raw)
	}
	// The agent's membership in the first team is not touched.
	if m := e.stateOf(t, id); m.Role != "worker" || m.Session == nil {
		t.Fatalf("the member of the other team: %+v", m)
	}
}

// Requests that name no membership: refused before the hold where the ID is
// absent, empty or too long, and changing nothing.
func TestRestoreRefusedAtTheRoute(t *testing.T) {
	e := setupLife(t)
	ctx, id := context.Background(), e.worker.agent.ID
	outside, err := e.store.CreateAgent(ctx, e.op, "outside", store.NewAgent{Label: "outside"})
	if err != nil {
		t.Fatal(err)
	}
	e.mustRemove(t, id)
	e.h.asked()
	before := e.dump(t)
	long, most := strings.Repeat("y", 257), strings.Repeat("z", 256)
	for name, c := range map[string]struct {
		body   any
		status int
		code   string
		says   string
	}{
		"no team":             {map[string]string{"agent_id": id}, 400, opapi.CodeInvalid, "name the team and the agent by ID"},
		"an empty team":       {map[string]string{"team_id": "", "agent_id": id}, 400, opapi.CodeInvalid, "name the team and the agent by ID"},
		"no agent":            {map[string]string{"team_id": e.team.ID}, 400, opapi.CodeInvalid, "name the team and the agent by ID"},
		"an empty agent":      {map[string]string{"team_id": e.team.ID, "agent_id": ""}, 400, opapi.CodeInvalid, "name the team and the agent by ID"},
		"nothing":             {map[string]string{}, 400, opapi.CodeInvalid, "name the team and the agent by ID"},
		"a null team":         {map[string]any{"team_id": nil, "agent_id": id}, 400, opapi.CodeInvalid, "name the team and the agent by ID"},
		"a null agent":        {map[string]any{"team_id": e.team.ID, "agent_id": nil}, 400, opapi.CodeInvalid, "name the team and the agent by ID"},
		"a long team":         {map[string]string{"team_id": long, "agent_id": id}, 400, opapi.CodeInvalid, "1 to 256 bytes"},
		"a long agent":        {map[string]string{"team_id": e.team.ID, "agent_id": long}, 400, opapi.CodeInvalid, "1 to 256 bytes"},
		"another field":       {map[string]string{"team_id": e.team.ID, "agent_id": id, "role": "coordinator"}, 400, opapi.CodeInvalid, "not the route's JSON object"},
		"a number":            {map[string]any{"team_id": e.team.ID, "agent_id": 1}, 400, opapi.CodeInvalid, "not the route's JSON object"},
		"the longest agent":   {map[string]string{"team_id": e.team.ID, "agent_id": most}, 404, opapi.CodeNotFound, "was never a member"},
		"a line in the agent": {map[string]string{"team_id": e.team.ID, "agent_id": "a\nb\x1b"}, 404, opapi.CodeNotFound, `"a\nb\x1b" was never a member`},
		"the label as the ID": {map[string]string{"team_id": e.team.ID, "agent_id": "worker"}, 404, opapi.CodeNotFound, "was never a member"},
		"a spaced agent":      {map[string]string{"team_id": e.team.ID, "agent_id": " " + id}, 404, opapi.CodeNotFound, "was never a member"},
		"an unknown team":     {map[string]string{"team_id": "team-x", "agent_id": id}, 404, opapi.CodeNotFound, "was never a member"},
		"never a member":      {map[string]string{"team_id": e.team.ID, "agent_id": outside.ID}, 404, opapi.CodeNotFound, "was never a member"},
	} {
		r := e.adminCall(t, http.MethodPost, opapi.MemberRestorePath, e.opToken, nil, c.body, nil)
		msg, _ := r.body["message"].(string)
		if r.status != c.status || r.body["code"] != c.code || !strings.Contains(msg, c.says) || strings.Contains(msg, "yyy") || strings.ContainsAny(msg, "\n\x1b") {
			t.Errorf("%s: %d %s", name, r.status, r.raw)
		}
	}
	if asked := e.h.asked(); asked != "" {
		t.Fatalf("the hub was asked %q", asked)
	}
	e.same(t, "a refused request", before)
}

// Only the operator's credential opens the route. Every other one gets the
// answer that the removal gives it, before the body is read, and changes
// nothing.
func TestRestoreCallers(t *testing.T) {
	e := setupLife(t)
	id := e.worker.agent.ID
	var architect opapi.ArchitectCredential
	if r := e.adminCall(t, http.MethodPost, opapi.ArchitectCredentialsPath, e.opToken, nil, opapi.ArchitectCredentialRequest{Label: "planning"}, &architect); architect.Bearer == "" {
		t.Fatalf("an architect credential: %d %s", r.status, r.raw)
	}
	ended := e.worker.token
	e.mustRemove(t, id)
	e.h.asked()
	e.srv.admin.failures = newLimiter(1000, 1)
	before := e.dump(t)
	good := opapi.MemberRestoreRequest{TeamID: e.team.ID, AgentID: id}
	for name, token := range map[string]string{
		"none": "", "unknown": "not-a-credential", "a member's session": e.indep.token, "the coordinator's session": e.lead.token,
		"the removed member's ended session": ended, "the hub's peer credential": e.bearer, "an architect's": architect.Bearer,
		"the operator's, cut": e.opToken[:len(e.opToken)-1], "the operator's, longer": e.opToken + "x",
	} {
		want := e.adminCall(t, http.MethodPost, opapi.MemberRemovePath, token, nil, good, nil)
		for what, body := range map[string]any{"the request": good, "a body that is none": map[string]int{"team_id": 1}} {
			got := e.adminCall(t, http.MethodPost, opapi.MemberRestorePath, token, nil, body, nil)
			if got.status != http.StatusUnauthorized || got.status != want.status || got.raw != want.raw {
				t.Errorf("%s, %s: %d %s; the removal answers %d %s", name, what, got.status, got.raw, want.status, want.raw)
			}
		}
	}
	if asked := e.h.asked(); asked != "" {
		t.Fatalf("the hub was asked %q", asked)
	}
	e.same(t, "a caller that is not the operator", before)
	e.mustRestore(t, id, false)
}

// Another agent has the removed member's label now. The hub's name stays the
// one's that had it first: the other agent is refused it before and after
// the restore, and no right is given between the two.
func TestRestoreWhileAnotherAgentHasTheLabel(t *testing.T) {
	e := setupLife(t)
	ctx, id := context.Background(), e.worker.agent.ID
	rights := e.allRights()
	e.mustRemove(t, id)
	other := e.joinAs(t, "worker", "replacement")
	token := e.enter(t, other, "replacement", e.team.ID)
	e.ensured(t, token, http.StatusConflict, "name_taken")

	if got := e.mustRestore(t, id, false); got.Name != "worker.crew" {
		t.Fatalf("the answer: %+v", got)
	}
	e.ensured(t, token, http.StatusConflict, "name_taken") // while the name is disabled
	if r := e.ensured(t, e.enter(t, id, "worker", e.team.ID), http.StatusOK, ""); r.body["name"] != "worker.crew" || r.body["created"] != false {
		t.Fatalf("the returned member's ensure: %s", r.raw)
	}
	e.ensured(t, token, http.StatusConflict, "name_taken")
	e.srv.rightsPass(ctx)
	if now := e.allRights(); !slices.Equal(now, rights) {
		t.Fatalf("rights %q, want those from before the removal %q", now, rights)
	}
	if e.h.state(e.team.ID, other) != "" {
		t.Fatal("the other agent has a hub name")
	}
}

// The other way round: the removed member never had a hub name, and the
// agent with its label got it. The returned member is refused it, and gets
// none of its rights.
func TestRestoreWhenTheOtherAgentHasTheName(t *testing.T) {
	e := setupLife(t)
	ctx := context.Background()
	first := e.joinAs(t, "late", "first") // in the team, never entered: no name
	e.mustRemove(t, first)
	second := e.joinAs(t, "late", "second")
	e.ensured(t, e.enter(t, second, "second", e.team.ID), http.StatusOK, "")
	e.srv.rightsPass(ctx)
	rights := e.allRights()
	if !slices.Contains(rights, "lead.crew>"+second) {
		t.Fatalf("rights %q", rights)
	}
	if got := e.mustRestore(t, first, false); got.Name != "" {
		t.Fatalf("the answer names a hub name: %+v", got)
	}
	r := e.ensured(t, e.enter(t, first, "first", e.team.ID), http.StatusConflict, "name_taken")
	e.srv.rightsPass(ctx)
	if now := e.allRights(); !slices.Equal(now, rights) || strings.Contains(r.raw, second) {
		t.Fatalf("rights %q, want %q; the refusal %s", now, rights, r.raw)
	}
}

// A removed coordinator comes back as one beside the coordinator that took
// its place; only one of them is in session.
func TestRestoreASecondCoordinator(t *testing.T) {
	e := setupLife(t)
	ctx := context.Background()
	e.mustRemove(t, e.lead.agent.ID)
	code, ch := e.invited(t, store.InvitationRequest{Purpose: store.PurposeJoin, Role: store.RoleCoordinator, Label: "lead-2"})
	r := e.redeem(t, "lead-2", code, ch, "second-lead")
	if r.status != http.StatusOK {
		t.Fatalf("join: %d %s", r.status, r.raw)
	}
	e.enter(t, r.body["agent_id"].(string), "second-lead", e.team.ID)
	if got := e.mustRestore(t, e.lead.agent.ID, false); got.Role != "coordinator" {
		t.Fatalf("the answer: %+v", got)
	}
	challenge, err := e.store.IssueAgentChallenge(ctx, store.Caller{}, "lead-back", e.lead.agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.store.EnterSession(ctx, e.v, "lead-back-enter", challenge.ID, store.NewSecret(e.vouch("lead")), e.team.ID, coordService); !errors.Is(err, store.ErrCoordinatorActive) {
		t.Fatalf("the returned coordinator's entry: %v", err)
	}
}

// A restore waits for a repeated removal that runs, and comes after it: were
// it not to wait, that removal could disable the name after the member's
// return.
func TestRestoreWaitsForARemoval(t *testing.T) {
	e := setupLife(t)
	id := e.worker.agent.ID
	e.mustRemove(t, id)
	inside := make(chan struct{})
	gate, open := opened(t)
	e.h.on(nil, func(context.Context, string) error {
		close(inside)
		<-gate
		return nil
	})
	removal := e.background(func() reply { _, r := e.remove(t, id); return r })
	arrived(t, inside, removal)
	restore := e.background(func() reply { _, r := e.restore(t, id); return r })
	notYet(t, "the restore", restore)
	open()
	if r := answered(t, "the removal", removal); r.status != http.StatusOK || !strings.Contains(r.raw, `"already_removed":true`) {
		t.Fatalf("the removal: %d %s", r.status, r.raw)
	}
	if r := answered(t, "the restore", restore); r.status != http.StatusOK || !strings.Contains(r.raw, `"already_member":false`) {
		t.Fatalf("the restore: %d %s", r.status, r.raw)
	}
	e.ensured(t, e.enter(t, id, "worker", e.team.ID), http.StatusOK, "")
	if e.h.state(e.team.ID, id) != "active" {
		t.Fatal("the name is disabled after the member's return")
	}
}

// What is said when the agent's hold or the store cannot answer.
func TestRestoreThatCannotBeMade(t *testing.T) {
	e := setupLife(t)
	id := e.worker.agent.ID
	e.mustRemove(t, id)
	before := e.dump(t)
	ask := func(h http.Handler) *httptest.ResponseRecorder {
		body, _ := json.Marshal(opapi.MemberRestoreRequest{TeamID: e.team.ID, AgentID: id})
		r := httptest.NewRequest(http.MethodPost, opapi.MemberRestorePath, strings.NewReader(string(body)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+e.opToken)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	// A request that did not pass the server's own entry has no time left.
	late := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { e.srv.restoreMember(w, r, e.op) })
	if w := ask(late); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), opapi.CodeInProgress) ||
		!strings.Contains(w.Body.String(), "the member was not restored. Repeat.") {
		t.Fatalf("out of time: %d %s", w.Code, w.Body)
	}
	release, err := e.store.HoldAgentName(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	w := ask(late)
	release()
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), opapi.CodeInProgress) {
		t.Fatalf("behind another act: %d %s", w.Code, w.Body)
	}
	e.same(t, "a restore that was not made", before)
	e.store.Close()
	if w := ask(e.srv.http.Handler); w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), opapi.CodeInternal) || strings.Contains(w.Body.String(), id) {
		t.Fatalf("with the store closed: %d %s", w.Code, w.Body)
	}
}

// The invitation's way beside the restore, in each order. The code of a
// member that is present is accepted in its role alone.
func TestRestoreAndAnInvitation(t *testing.T) {
	for _, c := range []struct {
		name         string
		role         store.Role
		restoreFirst bool
		status       int
	}{
		{"restored, then redeemed", store.RoleWorker, true, http.StatusOK},
		{"restored, then redeemed in another role", store.RoleIndependent, true, http.StatusConflict},
		{"redeemed, then restored", store.RoleWorker, false, http.StatusOK},
		{"redeemed in another role, then restored", store.RoleIndependent, false, http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setupLife(t)
			id, role := e.worker.agent.ID, store.RoleWorker
			e.mustRemove(t, id)
			code, ch := e.invited(t, store.InvitationRequest{Purpose: store.PurposeJoin, Role: c.role, Label: "worker"})
			if c.restoreFirst {
				e.mustRestore(t, id, false)
			} else {
				role = c.role
			}
			r := e.redeem(t, "back", code, ch, "worker")
			if r.status != c.status || (r.status == http.StatusOK && r.body["agent_id"] != id) || (r.status != http.StatusOK && r.body["code"] != "role_conflict") {
				t.Fatalf("redeem: %d %s", r.status, r.raw)
			}
			if got := e.mustRestore(t, id, true); got.Role != string(role) {
				t.Fatalf("the restore at the end: %+v", got)
			}
			if m := e.stateOf(t, id); m.Role != string(role) {
				t.Fatalf("the member: %+v", m)
			}
		})
	}
}

// A rebind makes a removed agent a member too; the restore after it finds a
// member, and names no hub name: the old one is the earlier user's.
func TestRestoreAfterARebind(t *testing.T) {
	e := setupLife(t)
	id := e.worker.agent.ID
	e.mustRemove(t, id)
	code, ch := e.rebind(t, "new")
	if r := e.redeem(t, "r1", code, ch, "new"); r.status != http.StatusOK || r.body["rebound"] != true {
		t.Fatalf("rebind: %d %s", r.status, r.raw)
	}
	if got := e.mustRestore(t, id, true); got.Name != "" {
		t.Fatalf("the restore names the earlier user's hub name: %+v", got)
	}
}

// The removal again after a restore removes the member again: the trap that
// the command's text and the guide name.
func TestRemovalAfterARestoreRemovesAgain(t *testing.T) {
	e := setupLife(t)
	id := e.worker.agent.ID
	for i := range 2 {
		got, r := e.remove(t, id)
		if r.status != http.StatusOK || got.AlreadyRemoved {
			t.Fatalf("removal %d: %d %s", i, r.status, r.raw)
		}
		e.mustRestore(t, id, false)
		e.ensured(t, e.enter(t, id, "worker", e.team.ID), http.StatusOK, "")
	}
}
