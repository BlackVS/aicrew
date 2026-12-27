package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/hubteams"
	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

// The removal of a member and the rebind of an agent, which disable the
// member's hub name before they change the store (aicrew task R7).

// lifeHub is a stand-in hub that keeps names as aimem does: one name per
// membership, formed from the label at the first ensure and the origin's
// alone; an ensure enables a name that a peer disabled, for its owner only.
type lifeHub struct {
	*mailHub
	mu    sync.Mutex
	names map[string]*lifeName // by team and agent
	log   []string             // every ensure and disable the hub got
	// onEnsure and onDisable, when set, run before the hub acts, outside its
	// lock; an error is the answer and the hub does nothing.
	onEnsure, onDisable func(ctx context.Context, agent string) error
	// lost is the answer to a disable the hub took.
	lost error
	// says is the state a disable answers in place of the name's.
	says string
	// perOp is a binding of per-operation files.
	perOp bool
}

func (h *lifeHub) CanEnsureNames() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.perOp
}

type lifeName struct{ name, owner, state string }

func (h *lifeHub) hook(ctx context.Context, verb, agent string) error {
	h.mu.Lock()
	h.log = append(h.log, verb+" "+agent)
	f := h.onEnsure
	if verb == "disable" {
		f = h.onDisable
	}
	h.mu.Unlock()
	if f == nil {
		return nil
	}
	return f(ctx, agent)
}

func (h *lifeHub) EnsureTeamName(ctx context.Context, team, agent string, req hubteams.TeamNameRequest) (hubteams.TeamName, error) {
	if err := h.hook(ctx, "ensure", agent); err != nil {
		return hubteams.TeamName{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	key := team + "/" + agent
	n, created := h.names[key], false
	if n == nil {
		for k, o := range h.names {
			if o.name == req.Label+".crew" && k != key {
				return hubteams.TeamName{}, &hubteams.Error{Code: "name_taken", Message: "the hub name " + o.name + " is registered with another origin"}
			}
		}
		n, created = &lifeName{name: req.Label + ".crew", owner: req.RedemptionID}, true
		h.names[key] = n
	}
	if n.owner != req.RedemptionID { // one redemption per user in these tests
		return hubteams.TeamName{}, hubErr("owner_mismatch")
	}
	n.state = "active"
	return hubteams.TeamName{Name: n.name, Address: "hub:" + n.name, State: n.state, OriginTeam: team, OriginAgent: agent, Created: created}, nil
}

func (h *lifeHub) DisableTeamName(ctx context.Context, team, agent string) (hubteams.TeamName, error) {
	if err := h.hook(ctx, "disable", agent); err != nil {
		return hubteams.TeamName{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.names[team+"/"+agent]
	if n == nil {
		return hubteams.TeamName{}, hubErr("name_not_found")
	}
	n.state = "disabled"
	if h.lost != nil {
		return hubteams.TeamName{}, h.lost
	}
	state := n.state
	if h.says != "" {
		state = h.says
	}
	return hubteams.TeamName{Name: n.name, Address: "hub:" + n.name, State: state, OriginTeam: team, OriginAgent: agent}, nil
}

func (h *lifeHub) on(ensure, disable func(context.Context, string) error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onEnsure, h.onDisable = ensure, disable
}

func (h *lifeHub) answer(lost error, says string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lost, h.says = lost, says
}

// state is the name's state on the hub, "" for no name.
func (h *lifeHub) state(team, agent string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := h.names[team+"/"+agent]; n != nil {
		return n.state
	}
	return ""
}

func (h *lifeHub) set(team, agent, state string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.names[team+"/"+agent].state = state
}

// asked are the ensures and disables since the last call of asked.
func (h *lifeHub) asked() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := strings.Join(h.log, ", ")
	h.log = nil
	return out
}

type lifeEnv struct {
	*coordEnv
	h *lifeHub
	v *fakeVerifier
	n int
}

// setupLife is the team of setupCoordinationWith with every member's name
// ensured, the rights given, and an aimem that vouches for what vouch says.
func setupLife(t *testing.T) *lifeEnv {
	t.Helper()
	e := &lifeEnv{h: &lifeHub{mailHub: newMailHub(), names: map[string]*lifeName{}}, v: &fakeVerifier{ids: map[string]store.VerifiedIdentity{}}}
	e.coordEnv = setupCoordinationWith(t, true, WithHub(coordHubAlias, coordHub, e.h), func(s *Server) { s.verifier = e.v })
	for _, m := range []member{e.lead, e.worker, e.indep} {
		e.ensured(t, m.token, http.StatusOK, "")
	}
	e.srv.rightsPass(context.Background())
	e.h.asked()
	e.woken()
	return e
}

func (e *lifeEnv) ensured(t *testing.T, token string, status int, code string) reply {
	t.Helper()
	r := e.ensureName(t, token, map[string]any{"client": "claude"})
	if r.status != status || (code != "" && r.body["code"] != code) {
		t.Fatalf("ensure: %d %s, want %d %s", r.status, r.raw, status, code)
	}
	return r
}

func (e *lifeEnv) remove(t *testing.T, agent string) (opapi.MemberRemoval, reply) {
	t.Helper()
	var out opapi.MemberRemoval
	r := e.adminCall(t, http.MethodPost, opapi.MemberRemovePath, e.opToken, nil, opapi.MemberRemoveRequest{TeamID: e.team.ID, AgentID: agent}, &out)
	return out, r
}

// removeRefused is a refused removal of the worker, whose message holds each
// of says.
func (e *lifeEnv) removeRefused(t *testing.T, status int, code string, says ...string) reply {
	t.Helper()
	_, r := e.remove(t, e.worker.agent.ID)
	if r.status != status || r.body["code"] != code {
		t.Fatalf("remove: %d %s, want %d %s", r.status, r.raw, status, code)
	}
	for _, s := range says {
		if msg, _ := r.body["message"].(string); !strings.Contains(msg, s) {
			t.Fatalf("the refusal %q lacks %q", msg, s)
		}
	}
	return r
}

// woken reports whether the rights' worker was woken since the last call.
func (e *lifeEnv) woken() bool {
	select {
	case <-e.srv.rightsKick:
		return true
	default:
		return false
	}
}

// opened releases a held hub call at the test's end too, so that a failed
// test does not leave the service waiting for it.
func opened(t *testing.T) (gate chan struct{}, open func()) {
	gate = make(chan struct{})
	open = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(open)
	return gate, open
}

// hubWait is until when aicrewd's own calls to the hub wait, by its store.
func (e *lifeEnv) hubWait(t *testing.T) (n int) {
	t.Helper()
	db, err := sql.Open("sqlite", e.storePath+"?_pragma=busy_timeout(60000)")
	if err == nil {
		defer db.Close()
		err = db.QueryRow(`SELECT COUNT(*) FROM right_hubs WHERE hub = ? AND not_before != ''`, coordHubAlias).Scan(&n)
	}
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// dump is what an act may change in the store: the memberships, links,
// sessions, names, directions, rights, invitations and challenges.
func (e *lifeEnv) dump(t *testing.T) string {
	t.Helper()
	db, err := sql.Open("sqlite", e.storePath+"?_pragma=busy_timeout(60000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var out strings.Builder
	for _, q := range []string{
		`SELECT team_id || agent_id || role || removed || revision FROM memberships ORDER BY 1`,
		`SELECT id || label || revision || COALESCE(linked_user_id, '') || COALESCE(linked_token_id, '') FROM agents ORDER BY 1`,
		`SELECT id || state || generation FROM sessions ORDER BY 1`,
		`SELECT team_id || agent_id || name FROM team_names ORDER BY 1`,
		`SELECT team_id || from_kind || from_ref || to_kind || to_ref || enabled FROM team_directions ORDER BY 1`,
		`SELECT to_agent || to_name || sender || given FROM team_rights ORDER BY 1`,
		`SELECT id || state || revision FROM invitations ORDER BY 1`,
		`SELECT id || state FROM challenges ORDER BY 1`,
	} {
		rows, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(&out, s)
		}
		rows.Close()
		fmt.Fprintln(&out, "--")
	}
	return out.String()
}

func (e *lifeEnv) same(t *testing.T, what, before string) {
	t.Helper()
	if now := e.dump(t); now != before {
		t.Fatalf("%s changed the store:\n%s\nbefore:\n%s", what, now, before)
	}
}

// enter starts a new session of the agent as user, and returns its token.
func (e *lifeEnv) enter(t *testing.T, agent, user, team string) string {
	t.Helper()
	ctx := context.Background()
	e.n++
	ch, err := e.store.IssueAgentChallenge(ctx, store.Caller{}, fmt.Sprintf("life-%d", e.n), agent)
	if err != nil {
		t.Fatal(err)
	}
	receipt := e.vouch(user)
	_, secrets, err := e.store.EnterSession(ctx, e.v, fmt.Sprintf("life-enter-%d", e.n), ch.ID, store.NewSecret(receipt), team, coordService)
	if err != nil {
		t.Fatal(err)
	}
	confirmToken(t, e.store, secrets.Token.Reveal())
	return secrets.Token.Reveal()
}

// vouch is a receipt aimem redeems as user.
func (e *lifeEnv) vouch(user string) string {
	e.n++
	receipt := fmt.Sprintf("amr1_%043d", e.n)
	e.v.mu.Lock()
	defer e.v.mu.Unlock()
	e.v.ids[receipt] = store.VerifiedIdentity{HubID: coordHub, UserID: "user-" + user, TokenID: "token-" + user, RedemptionID: "redemption-" + user}
	return receipt
}

func (e *lifeEnv) rightsOf(agent string) string {
	e.h.mailHub.mu.Lock()
	defer e.h.mailHub.mu.Unlock()
	var out []string
	for k := range e.h.rights {
		if strings.HasSuffix(k, ">"+agent) || strings.HasPrefix(k, "worker.crew>") {
			out = append(out, k)
		}
	}
	return strings.Join(out, " ")
}

// The plain removal: the hub's disable, then the membership and the session,
// then the rights. The removed member's ensure does not reach the hub. A
// repeat disables a name that was enabled in between and changes nothing
// in the store.
func TestRemovalDisablesTheNameFirst(t *testing.T) {
	e := setupLife(t)
	id := e.worker.agent.ID
	if e.rightsOf(id) == "" {
		t.Fatal("the worker has no right to withdraw")
	}
	before := e.dump(t)
	e.h.on(nil, func(context.Context, string) error {
		e.same(t, "the removal, before the hub's answer,", before)
		return nil
	})
	got, r := e.remove(t, id)
	if want := (opapi.MemberRemoval{TeamID: e.team.ID, AgentID: id, Label: "worker", HubName: "disabled", Name: "worker.crew"}); r.status != http.StatusOK || got != want {
		t.Fatalf("remove: %d %s", r.status, r.raw)
	}
	e.h.on(nil, nil)
	if asked := e.h.asked(); asked != "disable "+id || e.h.state(e.team.ID, id) != "disabled" {
		t.Fatalf("the hub was asked %q, the name is %s", asked, e.h.state(e.team.ID, id))
	}
	if !e.woken() {
		t.Fatal("the removal did not wake the rights' worker")
	}
	e.ensured(t, e.worker.token, http.StatusUnauthorized, "invalid_token")
	e.srv.rightsPass(context.Background())
	if left := e.rightsOf(id); left != "" || e.h.asked() != "" {
		t.Fatalf("after the removal: rights %q", left)
	}
	var st opapi.TeamState
	e.adminCall(t, http.MethodGet, opapi.TeamStatePath, e.opToken, map[string][]string{"id": {e.team.ID}}, nil, &st)
	if len(st.Members) != 2 || len(st.Removed) != 1 || st.Removed[0] != (opapi.RemovedMember{AgentID: id, Label: "worker"}) {
		t.Fatalf("state: %+v", st)
	}

	// The named limit: a late ensure enabled the name. The repeat repairs it.
	e.h.set(e.team.ID, id, "active")
	before = e.dump(t)
	got, r = e.remove(t, id)
	if r.status != http.StatusOK || !got.AlreadyRemoved || got.HubName != "disabled" || e.h.state(e.team.ID, id) != "disabled" {
		t.Fatalf("the repeat: %d %s", r.status, r.raw)
	}
	e.same(t, "the repeat", before)

	// Added again, the same user's ensure enables the same name.
	if _, err := e.store.AddMember(context.Background(), e.op, "again", e.team.ID, id, store.RoleWorker); err != nil {
		t.Fatal(err)
	}
	if r := e.ensured(t, e.enter(t, id, "worker", e.team.ID), http.StatusOK, ""); r.body["name"] != "worker.crew" || r.body["created"] != false {
		t.Fatalf("the ensure after the re-add: %s", r.raw)
	}
	e.srv.rightsPass(context.Background())
	if e.rightsOf(id) == "" {
		t.Fatal("no right was given again")
	}
}

// Open work refuses the removal before any hub call. Work offered while the
// hub answers refuses it too: the member stays, its name disabled until its
// next ensure, and the removal can be repeated.
func TestRemovalAndOpenWork(t *testing.T) {
	e := setupLife(t)
	id := e.worker.agent.ID
	e.h.on(nil, func(context.Context, string) error {
		_, err := e.offer(t, "o-1", "task-1")
		return err
	})
	e.removeRefused(t, http.StatusConflict, "work_outstanding", "was not removed", leftDisabled)
	e.h.on(nil, nil)
	if m, err := e.store.ListMembers(context.Background(), e.team.ID); err != nil || len(m) != 3 {
		t.Fatalf("members %+v, %v", m, err)
	}
	if e.h.state(e.team.ID, id) != "disabled" {
		t.Fatal("the name is not disabled")
	}
	e.ensured(t, e.worker.token, http.StatusOK, "")
	if e.h.state(e.team.ID, id) != "active" {
		t.Fatal("the next ensure did not enable the name")
	}
	e.h.asked()
	before := e.dump(t)
	r := e.removeRefused(t, http.StatusConflict, "work_outstanding")
	if strings.Contains(r.raw, "disabled") || e.h.asked() != "" {
		t.Fatalf("open work: %s", r.raw)
	}
	e.same(t, "a removal over open work", before)
}

// Each way in which the hub does not say that the name is disabled refuses
// the removal and leaves the store as it was; a hub without the name, and a
// team without a hub, do not.
func TestRemovalAndTheHubsAnswer(t *testing.T) {
	limited := &hubteams.Error{Code: "rate_limited", RetryAfter: 1500 * time.Millisecond}
	for name, c := range map[string]struct {
		err    error
		lost   error
		says   string
		status int
		code   string
		text   string
	}{
		"no answer":            {err: &hubteams.Error{Code: hubteams.CodeUnavailable, Reason: "timeout"}, status: 503, code: "name_outcome_unknown", text: "(timeout)"},
		"a lost answer":        {lost: &hubteams.Error{Code: hubteams.CodeUnavailable, Reason: "timeout"}, status: 503, code: "name_outcome_unknown", text: "it may be disabled or not"},
		"another state":        {says: "active", status: 503, code: "name_outcome_unknown", text: "(state)"},
		"an unknown code":      {err: hubErr("later_code"), status: 503, code: "name_outcome_unknown", text: "(later_code)"},
		"not a hub error":      {err: io.ErrUnexpectedEOF, status: 503, code: "name_outcome_unknown", text: "Repeat"},
		"no credential file":   {err: &hubteams.Error{Code: hubteams.CodeUnavailable, Reason: "credential_file"}, status: 503, code: "name_outcome_unknown", text: "peer_token_file"},
		"limited":              {err: limited, status: 429, code: "rate_limited", text: "Repeat after a short wait"},
		"no team.names":        {err: hubErr(hubteams.CodeTeamNamesUnsupported), status: 501, code: "team_names_unsupported", text: "older than 0.28.0"},
		"a refused credential": {err: hubErr("peer_unauthenticated"), status: 502, code: "hub_peer_refused", text: "(peer_unauthenticated)"},
		"a refused request":    {err: hubErr("invalid_request"), status: 502, code: "hub_refused_request", text: "defect of aicrewd"},
	} {
		t.Run(name, func(t *testing.T) {
			e := setupLife(t)
			before := e.dump(t)
			e.h.answer(c.lost, c.says)
			if c.err != nil {
				e.h.on(nil, func(context.Context, string) error { return c.err })
			}
			r := e.removeRefused(t, c.status, c.code, "The member was not removed.", c.text)
			if retry := r.header.Get("Retry-After"); (retry == "2") != (c.code == "rate_limited") {
				t.Fatalf("Retry-After %q", retry)
			}
			e.same(t, "a refused disable", before)
			if waits := e.hubWait(t) == 1; waits != (c.code == "rate_limited") {
				t.Fatalf("aicrewd's own calls wait for the hub: %v", waits)
			}
			e.sessionUnchanged(t, e.worker)
			// The refusal is repeated away.
			e.h.answer(nil, "")
			e.h.on(nil, nil)
			if got, r := e.remove(t, e.worker.agent.ID); r.status != http.StatusOK || got.AlreadyRemoved || got.HubName != "disabled" {
				t.Fatalf("the repeat: %d %s", r.status, r.raw)
			}
		})
	}
	e := setupLife(t)
	for name, c := range map[string]struct {
		hubs map[string]hubBinding
		code string
		text string
	}{
		"no binding":    {map[string]hubBinding{}, "hub_not_configured", "aicrew hub add"},
		"no team calls": {map[string]hubBinding{coordHubAlias: {id: coordHub}}, "hub_not_configured", "aicrew hub add"},
		"per operation": {map[string]hubBinding{coordHubAlias: {id: coordHub, teams: &namesHub{grantingHub: &grantingHub{}, perOp: true}}}, "team_names_no_credential", "one peer credential"},
	} {
		// Straight to the store's act: the service reads its bindings only
		// at the start.
		s := &Server{store: e.store, log: slog.New(slog.DiscardHandler), hubs: c.hubs}
		_, _, err := s.disableName(context.Background(), coordHubAlias, e.team.ID, e.worker.agent.ID)
		w := httptest.NewRecorder()
		if code := s.removalFail(w, err, false); code != c.code || w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), c.text) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if e.h.asked() != "" {
		t.Fatal("the hub was asked")
	}
	// The hub has no name for the membership.
	e.h.mu.Lock()
	delete(e.h.names, e.team.ID+"/"+e.worker.agent.ID)
	e.h.mu.Unlock()
	if got, r := e.remove(t, e.worker.agent.ID); r.status != http.StatusOK || got.HubName != "no_name" || got.Name != "" {
		t.Fatalf("no name: %d %s", r.status, r.raw)
	}
	e.h.asked()
	// A team without a hub.
	alone, err := e.store.CreateTeam(context.Background(), e.op, "alone", store.NewTeam{Name: "alone"})
	if err == nil {
		_, err = e.store.AddMember(context.Background(), e.op, "alone-1", alone.ID, e.indep.agent.ID, store.RoleWorker)
	}
	if err != nil {
		t.Fatal(err)
	}
	var got opapi.MemberRemoval
	r := e.adminCall(t, http.MethodPost, opapi.MemberRemovePath, e.opToken, nil, opapi.MemberRemoveRequest{TeamID: alone.ID, AgentID: e.indep.agent.ID}, &got)
	if r.status != http.StatusOK || got.HubName != "no_hub" || e.h.asked() != "" {
		t.Fatalf("no hub: %d %s", r.status, r.raw)
	}
	// The other membership of the agent keeps its name.
	if e.h.state(e.team.ID, e.indep.agent.ID) != "active" {
		t.Fatal("leaving one team disabled the name of the other")
	}
}

// Requests that name no membership, and callers that are not the operator.
func TestRemovalRefusedAtTheRoute(t *testing.T) {
	e := setupLife(t)
	before := e.dump(t)
	call := func(token string, body any) reply {
		return e.adminCall(t, http.MethodPost, opapi.MemberRemovePath, token, nil, body, nil)
	}
	for name, body := range map[string]any{
		"no agent":  map[string]string{"team_id": e.team.ID},
		"no team":   map[string]string{"agent_id": e.worker.agent.ID},
		"a label":   map[string]string{"team_id": e.team.ID, "agent_id": e.worker.agent.ID, "label": "worker"},
		"not an ID": map[string]int{"team_id": 1},
	} {
		if r := call(e.opToken, body); r.status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, r.status, r.raw)
		}
	}
	for name, body := range map[string]opapi.MemberRemoveRequest{
		"the label as the ID": {TeamID: e.team.ID, AgentID: "worker"},
		"another team":        {TeamID: "team-x", AgentID: e.worker.agent.ID},
	} {
		if r := call(e.opToken, body); r.status != http.StatusNotFound {
			t.Errorf("%s: %d %s", name, r.status, r.raw)
		}
	}
	for _, token := range []string{"", e.worker.token, e.lead.token} {
		if r := call(token, opapi.MemberRemoveRequest{TeamID: e.team.ID, AgentID: e.worker.agent.ID}); r.status != http.StatusUnauthorized {
			t.Errorf("a caller that is not the operator: %d %s", r.status, r.raw)
		}
	}
	if e.h.asked() != "" {
		t.Fatal("the hub was asked")
	}
	e.same(t, "a refused request", before)
}

// background runs f and hands over its answer.
func (e *lifeEnv) background(f func() reply) chan reply {
	out := make(chan reply, 1)
	go func() { out <- f() }()
	return out
}

func answered(t *testing.T, what string, ch chan reply) reply {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(hangGuard):
		t.Fatalf("%s did not answer", what)
		return reply{}
	}
}

// arrived waits until the hub got the held call of an act, and fails when
// the act ends without one.
func arrived[T any](t *testing.T, inside chan struct{}, act chan T) {
	t.Helper()
	select {
	case <-inside:
	case <-act:
		t.Fatal("the act ended and the hub was not called")
	case <-time.After(hangGuard):
		t.Fatal("the hub was not called")
	}
}

// notYet fails when ch is answered while the other act is held: a short
// look, which can only miss a fault and never report a false one.
func notYet(t *testing.T, what string, ch chan reply) {
	t.Helper()
	select {
	case r := <-ch:
		t.Fatalf("%s did not wait: %d %s", what, r.status, r.raw)
	case <-time.After(50 * time.Millisecond):
	}
}

// One act at a time on an agent's name: an ensure that comes during a
// removal waits, and is refused after it without a hub call, or goes on
// when the removal is refused. An ensure for another agent does not wait.
func TestAnEnsureDuringARemoval(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprint("refused ", refused), func(t *testing.T) {
			e := setupLife(t)
			id := e.worker.agent.ID
			inside := make(chan struct{})
			gate, open := opened(t)
			e.h.on(nil, func(context.Context, string) error {
				close(inside)
				<-gate
				if refused {
					return hubErr("rate_limited")
				}
				return nil
			})
			removal := e.background(func() reply { _, r := e.remove(t, id); return r })
			arrived(t, inside, removal)
			ensure := e.background(func() reply { return e.ensureName(t, e.worker.token, map[string]any{"client": "claude"}) })
			second := e.background(func() reply { _, r := e.remove(t, id); return r })
			e.ensured(t, e.indep.token, http.StatusOK, "")
			notYet(t, "the ensure", ensure)
			notYet(t, "the second removal", second)
			if asked := e.h.asked(); asked != "disable "+id+", ensure "+e.indep.agent.ID {
				t.Fatalf("the hub was asked %q", asked)
			}
			e.h.on(nil, nil) // the second removal's disable
			open()
			r, en, sec := answered(t, "the removal", removal), answered(t, "the ensure", ensure), answered(t, "the second", second)
			if refused {
				// The second removal succeeds; the ensure got its turn before
				// it or was refused after it.
				if r.status != http.StatusTooManyRequests || sec.status != http.StatusOK || (en.status != http.StatusOK && en.body["code"] != "invalid_token") {
					t.Fatalf("%d %s / %d %s / %d %s", r.status, r.raw, en.status, en.raw, sec.status, sec.raw)
				}
			} else if r.status != http.StatusOK || en.body["code"] != "invalid_token" || sec.status != http.StatusOK || !strings.Contains(sec.raw, `"already_removed":true`) {
				t.Fatalf("%d %s / %d %s / %d %s", r.status, r.raw, en.status, en.raw, sec.status, sec.raw)
			}
			if !refused && strings.Contains(e.h.asked(), "ensure") {
				t.Fatal("the removed member's ensure reached the hub")
			}
			if e.h.state(e.team.ID, id) != "disabled" {
				t.Fatal("the name is active after the removal")
			}
		})
	}
}

// A removal that comes during an ensure waits for the hub's answer to it,
// also when the member hangs up.
func TestARemovalDuringAnEnsure(t *testing.T) {
	e := setupLife(t)
	id := e.worker.agent.ID
	inside, ended := make(chan struct{}), make(chan error, 1)
	gate, open := opened(t)
	e.h.on(func(ctx context.Context, _ string) error {
		close(inside)
		<-gate
		ended <- ctx.Err()
		return nil
	}, nil)
	ctx, hangUp := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.url(TeamNamePath), strings.NewReader(`{"client":"claude"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.worker.token)
	gone := make(chan struct{})
	go func() {
		if resp, err := e.client.Do(req); err == nil {
			resp.Body.Close()
		}
		close(gone)
	}()
	arrived(t, inside, gone)
	hangUp()
	<-gone
	removal := e.background(func() reply { _, r := e.remove(t, id); return r })
	notYet(t, "the removal", removal)
	open()
	if err := <-ended; err != nil {
		t.Fatalf("the member's hang-up ended the hub's call: %v", err)
	}
	if r := answered(t, "the removal", removal); r.status != http.StatusOK || e.h.state(e.team.ID, id) != "disabled" {
		t.Fatalf("%d %s, the name is %s", r.status, r.raw, e.h.state(e.team.ID, id))
	}
}

// A caller that hangs up while the hub holds the disable does not end the
// act: the hub's answer is read, and the removal and the rebind are done.
func TestACallerThatHangsUp(t *testing.T) {
	for _, act := range []string{"removal", "rebind"} {
		t.Run(act, func(t *testing.T) {
			e := setupLife(t)
			id := e.worker.agent.ID
			path, token, body := opapi.MemberRemovePath, e.opToken, map[string]string{"team_id": e.team.ID, "agent_id": id}
			if act == "rebind" {
				code, ch := e.rebind(t, "new")
				path, token, body = InvitationCompletePath, "", map[string]string{"code": code, "challenge_id": ch, "receipt": e.vouch("new")}
			}
			inside, ended := make(chan struct{}), make(chan error, 1)
			gate, open := opened(t)
			e.h.on(nil, func(ctx context.Context, _ string) error {
				close(inside)
				<-gate
				ended <- ctx.Err()
				return nil
			})
			raw, _ := json.Marshal(body)
			ctx, hangUp := context.WithCancel(context.Background())
			defer hangUp()
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.url(path), strings.NewReader(string(raw)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "hang-up")
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			gone := make(chan error, 1)
			go func() {
				resp, err := e.client.Do(req)
				if err == nil {
					resp.Body.Close()
				}
				gone <- err
			}()
			arrived(t, inside, gone)
			hangUp()
			if err := <-gone; !errors.Is(err, context.Canceled) {
				t.Fatalf("the caller did not hang up: %v", err)
			}
			time.Sleep(50 * time.Millisecond) // the service sees the closed connection; a shorter look only misses a fault
			open()
			if err := <-ended; err != nil {
				t.Fatalf("the hang-up ended the hub's call: %v", err)
			}
			// The act holds the agent's name until it is done.
			wait, cancel := context.WithTimeout(context.Background(), hangGuard)
			defer cancel()
			release, err := e.store.HoldAgentName(wait, id)
			if err != nil {
				t.Fatal(err)
			}
			release()
			m, err := e.store.MemberToRemove(context.Background(), e.op, e.team.ID, id)
			if err != nil {
				t.Fatal(err)
			}
			a, err := e.store.GetAgent(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			if m.Removed != (act == "removal") || (a.Linked.UserID == "user-new") != (act == "rebind") || e.h.state(e.team.ID, id) != "disabled" {
				t.Fatalf("removed %v, linked to %s, the name is %s", m.Removed, a.Linked.UserID, e.h.state(e.team.ID, id))
			}
		})
	}
}

// A direction whose sender is the member's own hub name ends in the act's
// commit: by the name the hub answered when aicrewd has no record of it, by
// the record when the hub has no name. A refused act leaves it on, before the
// disable and after it. Another team's direction stays.
func TestANamedSenderAndTheAct(t *testing.T) {
	ctx := context.Background()
	for _, act := range []string{"removal", "rebind"} {
		for _, known := range []string{"by both", "by the hub", "by aicrewd", "by neither"} {
			t.Run(act+", the name is known "+known, func(t *testing.T) {
				e := setupLife(t)
				id := e.worker.agent.ID
				db, err := sql.Open("sqlite", e.storePath+"?_pragma=busy_timeout(60000)")
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				// An outside name until the worker's ensure is recorded.
				if _, err := db.Exec(`DELETE FROM team_names WHERE agent_id = ?`, id); err != nil {
					t.Fatal(err)
				}
				other, err := e.store.CreateTeam(ctx, e.op, "other", store.NewTeam{Name: "other", Hub: coordHubAlias})
				if err != nil {
					t.Fatal(err)
				}
				named := store.Direction{From: store.DirectionEnd{Kind: store.EndName, Ref: "worker.crew"}, To: store.DirectionEnd{Kind: store.EndAll}, On: true}
				for _, team := range []string{e.team.ID, other.ID} {
					if _, err := e.store.SetDirection(ctx, e.op, "named-"+team, team, named); err != nil {
						t.Fatal(err)
					}
				}
				isOn := func(team string) bool {
					d, err := e.store.GetTeamDirections(ctx, e.op, team)
					if err != nil {
						t.Fatal(err)
					}
					return slices.Contains(d.Directions, named)
				}
				if known == "by both" || known == "by aicrewd" {
					e.ensured(t, e.worker.token, http.StatusOK, "")
				}
				if known == "by aicrewd" || known == "by neither" {
					e.h.mu.Lock()
					delete(e.h.names, e.team.ID+"/"+id)
					e.h.mu.Unlock()
				}
				e.srv.rightsPass(ctx)
				if !strings.Contains(e.rightsOf(id), "worker.crew>") {
					t.Fatalf("no right to withdraw: %q", e.rightsOf(id))
				}
				var code, ch string
				if act == "rebind" {
					code, ch = e.rebind(t, "new")
				}
				do := func(key string) reply {
					if act == "rebind" {
						return e.redeem(t, key, code, ch, "new")
					}
					_, r := e.remove(t, id)
					return r
				}
				before := e.dump(t)
				e.h.on(nil, func(context.Context, string) error {
					return &hubteams.Error{Code: hubteams.CodeUnavailable, Reason: "timeout"}
				})
				if r := do("r1"); r.body["code"] != "name_outcome_unknown" {
					t.Fatalf("no answer: %d %s", r.status, r.raw)
				}
				e.same(t, "an act the hub did not answer", before)
				e.h.on(nil, func(context.Context, string) error {
					_, err := e.offer(t, "o-1", "task-1")
					return err
				})
				if r := do("r1"); r.body["code"] != "work_outstanding" || !isOn(e.team.ID) {
					t.Fatalf("work offered meanwhile: %d %s, on %v", r.status, r.raw, isOn(e.team.ID))
				}
				e.h.on(nil, nil)
				if _, err := db.Exec(`DELETE FROM attempts`); err != nil {
					t.Fatal(err)
				}
				if r := do("r1"); r.status != http.StatusOK {
					t.Fatalf("the act: %d %s", r.status, r.raw)
				}
				e.srv.rightsPass(ctx)
				// A name that neither knows was never the member's.
				kept := known == "by neither"
				if isOn(e.team.ID) != kept || strings.Contains(e.rightsOf(id), "worker.crew>") != kept || !isOn(other.ID) {
					t.Fatalf("after the act: on %v, rights %q, the other team's on %v", isOn(e.team.ID), e.rightsOf(id), isOn(other.ID))
				}
			})
		}
	}
}

// The membership removed and added again while the hub answers is not
// removed.
func TestRemovalOfAChangedMembership(t *testing.T) {
	e := setupLife(t)
	ctx, id := context.Background(), e.worker.agent.ID
	e.h.on(nil, func(context.Context, string) error {
		m, err := e.store.MemberToRemove(ctx, e.op, e.team.ID, id)
		if err == nil {
			err = e.store.RemoveMember(ctx, e.op, "between", e.team.ID, id, m.Revision, "")
		}
		if err == nil {
			_, err = e.store.AddMember(ctx, e.op, "between-2", e.team.ID, id, store.RoleWorker)
		}
		return err
	})
	e.removeRefused(t, http.StatusConflict, "revision_conflict", leftDisabled)
}

// aicrewd stopped between the disable and the commit of a removal or a rebind:
// the member and its link stay, and its ensure, the rebind's completion and
// the removal all work after the start.
func TestAStopBetweenTheDisableAndTheCommit(t *testing.T) {
	e := setupLife(t)
	id := e.worker.agent.ID
	code, ch := e.rebind(t, "new")
	if _, _, err := e.srv.disableName(context.Background(), coordHubAlias, e.team.ID, id); err != nil {
		t.Fatal(err)
	}
	e.cancel()
	err := <-e.done
	e.done <- err
	e.store.Close()
	st, err := store.Open(context.Background(), e.storePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srv, err := New(e.srv.cfg, st, slog.New(slog.DiscardHandler), WithHub(coordHubAlias, coordHub, e.h), func(s *Server) { s.verifier = e.v })
	if err != nil {
		t.Fatal(err)
	}
	ask := func(path, token string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Idempotency-Key", "after-the-start")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(w, r)
		return w
	}
	if w := ask(TeamNamePath, e.worker.token, map[string]string{"client": "claude"}); w.Code != http.StatusOK || e.h.state(e.team.ID, id) != "active" {
		t.Fatalf("the ensure after the start: %d %s", w.Code, w.Body)
	}
	e.h.set(e.team.ID, id, "disabled") // as the stop inside the rebind left it
	if w := ask(InvitationCompletePath, "", map[string]string{"code": code, "challenge_id": ch, "receipt": e.vouch("new")}); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"rebound":true`) || e.h.state(e.team.ID, id) != "disabled" {
		t.Fatalf("the rebind after the start: %d %s", w.Code, w.Body)
	}
	e.h.set(e.team.ID, id, "active")
	if w := ask(opapi.MemberRemovePath, e.opToken, opapi.MemberRemoveRequest{TeamID: e.team.ID, AgentID: id}); w.Code != http.StatusOK || e.h.state(e.team.ID, id) != "disabled" {
		t.Fatalf("the removal after the start: %d %s", w.Code, w.Body)
	}
}

// Every act has one deadline, before the server's write deadline. An act
// whose time is over asks the hub nothing and changes nothing.
func TestActsOutOfTime(t *testing.T) {
	if nameActBudget >= writeTimeout {
		t.Fatalf("nameActBudget %v is not below writeTimeout %v", nameActBudget, writeTimeout)
	}
	e := setupLife(t)
	before := e.dump(t)
	// A request that did not pass the server's own entry has no time left.
	request := func(path, token, body string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		return r
	}
	w := httptest.NewRecorder()
	e.srv.removeMember(w, request(opapi.MemberRemovePath, "", fmt.Sprintf(`{"team_id":%q,"agent_id":%q}`, e.team.ID, e.worker.agent.ID)), e.op)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "request_in_progress") {
		t.Fatalf("the removal: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	e.srv.ensureTeamName(w, request(TeamNamePath, e.worker.token, `{"client":"claude"}`))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "the hub was not asked") {
		t.Fatalf("the ensure: %d %s", w.Code, w.Body)
	}
	// While another act holds the name, too.
	release, err := e.store.HoldAgentName(context.Background(), e.worker.agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	e.srv.ensureTeamName(w, request(TeamNamePath, e.worker.token, `{"client":"claude"}`))
	release()
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "request_in_progress") {
		t.Fatalf("the ensure behind another act: %d %s", w.Code, w.Body)
	}
	if e.h.asked() != "" {
		t.Fatal("the hub was asked")
	}
	e.same(t, "an act out of time", before)
}

// Another agent with a removed member's label in the same team joins, and
// its ensure is refused with an advice that can be followed.
func TestAReplacementWithTheSameLabel(t *testing.T) {
	e := setupLife(t)
	if _, r := e.remove(t, e.worker.agent.ID); r.status != http.StatusOK {
		t.Fatalf("remove: %d %s", r.status, r.raw)
	}
	id := e.joinAs(t, "worker", "replacement")
	r := e.ensured(t, e.enter(t, id, "replacement", e.team.ID), http.StatusConflict, "name_taken")
	if r.body["message"] != "the hub name worker.crew is registered with another origin" ||
		r.body["next_action"] != "The operator renames the team (aicrew team rename); the names in use stay as they are." {
		t.Fatalf("the refusal: %s", r.raw)
	}
}

// redeem completes an invitation as user, under key.
func (e *lifeEnv) redeem(t *testing.T, key, code, challenge, user string) reply {
	t.Helper()
	return (&redeemEnv{running: e.running, v: e.v}).complete(t, key, code, challenge, e.vouch(user))
}

// invited issues an invitation and begins its redemption.
func (e *lifeEnv) invited(t *testing.T, req store.InvitationRequest) (code, challenge string) {
	t.Helper()
	secret, err := store.GenerateInvitationCode()
	if err != nil {
		t.Fatal(err)
	}
	e.n++
	req.HubID = coordHub
	if req.TeamID == "" {
		req.TeamID = e.team.ID
	}
	if _, err := e.store.IssueInvitation(context.Background(), e.op, fmt.Sprintf("invite-%d", e.n), req, secret); err != nil {
		t.Fatal(err)
	}
	r := (&redeemEnv{running: e.running, v: e.v}).begin(t, fmt.Sprintf("begin-%d", e.n), secret.Reveal())
	if r.status != http.StatusOK {
		t.Fatalf("begin: %d %s", r.status, r.raw)
	}
	return secret.Reveal(), r.body["challenge_id"].(string)
}

func (e *lifeEnv) joinAs(t *testing.T, label, user string) (agent string) {
	t.Helper()
	code, ch := e.invited(t, store.InvitationRequest{Purpose: store.PurposeJoin, Role: store.RoleWorker, Label: label})
	r := e.redeem(t, "join-"+user, code, ch, user)
	if r.status != http.StatusOK {
		t.Fatalf("join: %d %s", r.status, r.raw)
	}
	return r.body["agent_id"].(string)
}

// rebind invites the worker's agent to move to user.
func (e *lifeEnv) rebind(t *testing.T, user string) (code, challenge string) {
	t.Helper()
	return e.invited(t, store.InvitationRequest{Purpose: store.PurposeRebind, Role: store.RoleWorker,
		AgentID: e.worker.agent.ID, ExpectedUserID: "user-" + user})
}

// The plain rebind: every name of the agent is disabled, that of a team it
// was removed from included; then the link moves, and the old name's rights
// are withdrawn and none is given. The answer to a repeat asks the hub
// nothing. The new user has no name, and the old user's ensure is refused
// here.
func TestRebindDisablesEveryName(t *testing.T) {
	e := setupLife(t)
	ctx, id := context.Background(), e.worker.agent.ID
	other, err := e.store.CreateTeam(ctx, e.op, "other", store.NewTeam{Name: "other", Hub: coordHubAlias})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.AddMember(ctx, e.op, "other-1", other.ID, id, store.RoleWorker); err != nil {
		t.Fatal(err)
	}
	m, err := e.store.MemberToRemove(ctx, e.op, other.ID, id)
	if err == nil {
		err = e.store.RemoveMember(ctx, e.op, "other-2", other.ID, id, m.Revision, "")
	}
	if err != nil {
		t.Fatal(err)
	}
	e.h.mu.Lock()
	e.h.names[other.ID+"/"+id] = &lifeName{name: "worker.other", owner: "redemption-worker", state: "active"} // a late ensure's
	e.h.mu.Unlock()
	code, ch := e.rebind(t, "new")
	before := e.dump(t)
	e.h.on(nil, func(context.Context, string) error {
		e.same(t, "the rebind, before the hub's answers,", before)
		return nil
	})
	r := e.redeem(t, "r1", code, ch, "new")
	e.h.on(nil, nil)
	if r.status != http.StatusOK || r.body["rebound"] != true {
		t.Fatalf("rebind: %d %s", r.status, r.raw)
	}
	if asked := e.h.asked(); asked != "disable "+id+", disable "+id || e.h.state(e.team.ID, id) != "disabled" || e.h.state(other.ID, id) != "disabled" {
		t.Fatalf("the hub was asked %q", asked)
	}
	if !e.woken() {
		t.Fatal("the rebind did not wake the rights' worker")
	}
	e.h.mailHub.mu.Lock()
	e.h.mailHub.calls = nil
	e.h.mailHub.mu.Unlock()
	e.srv.rightsPass(ctx)
	e.h.mailHub.mu.Lock()
	calls := strings.Join(e.h.mailHub.calls, ", ")
	e.h.mailHub.mu.Unlock()
	if e.rightsOf(id) != "" || calls != "withdraw lead.crew>"+id {
		t.Fatalf("after the rebind: rights %q, calls %q", e.rightsOf(id), calls)
	}
	if again := e.redeem(t, "r1", code, ch, "new"); again.status != http.StatusOK || again.raw != r.raw || e.h.asked() != "" {
		t.Fatalf("the repeat: %d %s", again.status, again.raw)
	}
	e.ensured(t, e.worker.token, http.StatusUnauthorized, "invalid_token")
	if e.h.asked() != "" {
		t.Fatal("the earlier owner's ensure reached the hub")
	}
	e.ensured(t, e.enter(t, id, "new", e.team.ID), http.StatusConflict, "owner_mismatch")

	// The named limit's repair after a rebind: remove, then invite again.
	e.h.set(e.team.ID, id, "active")
	if got, r := e.remove(t, id); r.status != http.StatusOK || got.HubName != "disabled" || e.h.state(e.team.ID, id) != "disabled" {
		t.Fatalf("the repair: %d %s", r.status, r.raw)
	}
	if again := e.joinAs(t, "worker", "new"); again != id {
		t.Fatalf("the join after the repair is agent %s", again)
	}
}

// A hub that does not take a disable refuses the rebind: the link and the
// invitation stand, the names disabled before stay so until the next
// ensure, and the same completion works when the hub does.
func TestRebindRefusedByTheHub(t *testing.T) {
	e := setupLife(t)
	ctx, id := context.Background(), e.worker.agent.ID
	other, err := e.store.CreateTeam(ctx, e.op, "other", store.NewTeam{Name: "other", Hub: coordHubAlias})
	if err == nil {
		_, err = e.store.AddMember(ctx, e.op, "other-1", other.ID, id, store.RoleWorker)
	}
	if err != nil {
		t.Fatal(err)
	}
	code, ch := e.rebind(t, "new")
	before := e.dump(t)
	for n, want := range []struct {
		fail int
		err  error
		code string
		left bool
	}{
		{1, &hubteams.Error{Code: "rate_limited", RetryAfter: 1500 * time.Millisecond}, "rate_limited", false},
		{1, hubErr(hubteams.CodeUnavailable), "name_outcome_unknown", false},
		{1, hubErr(hubteams.CodeTeamNamesUnsupported), "team_names_unsupported", false},
		{2, hubErr(hubteams.CodeUnavailable), "name_outcome_unknown", true},
	} {
		e.h.set(e.team.ID, id, "active")
		calls := 0
		e.h.on(nil, func(context.Context, string) error {
			if calls++; calls == want.fail {
				return want.err
			}
			return nil
		})
		r := e.redeem(t, "r1", code, ch, "new")
		msg, _ := r.body["message"].(string)
		if r.body["code"] != want.code || !strings.HasPrefix(msg, "The agent was not moved") || strings.Contains(msg, leftDisabled) != want.left {
			t.Fatalf("case %d: %d %s", n, r.status, r.raw)
		}
		if (r.header.Get("Retry-After") == "2") != (want.code == "rate_limited") {
			t.Fatalf("case %d: Retry-After %q", n, r.header.Get("Retry-After"))
		}
		if next, _ := r.body["next_action"].(string); strings.Contains(next, "nsure") || strings.Contains(next, "without a hub name") {
			t.Fatalf("case %d: the next action is the ensure's: %s", n, next)
		}
		if left := e.h.state(e.team.ID, id) == "disabled"; left != want.left {
			t.Fatalf("case %d: the first name is %s", n, e.h.state(e.team.ID, id))
		}
		e.same(t, "a refused rebind", before)
	}
	e.h.on(nil, nil)
	e.ensured(t, e.worker.token, http.StatusOK, "")
	if e.h.state(e.team.ID, id) != "active" {
		t.Fatal("the owner's next ensure did not enable the name")
	}
	if r := e.redeem(t, "r1", code, ch, "new"); r.status != http.StatusOK || e.h.state(e.team.ID, id) != "disabled" {
		t.Fatalf("the repeat: %d %s", r.status, r.raw)
	}
}

// The name of the first team is disabled, the hub has none for the second,
// and work is offered meanwhile: the refusal still says what stays.
func TestRebindRefusedAfterOneOfTwoNames(t *testing.T) {
	e := setupLife(t)
	ctx, id := context.Background(), e.worker.agent.ID
	other, err := e.store.CreateTeam(ctx, e.op, "other", store.NewTeam{Name: "other", Hub: coordHubAlias})
	if err == nil {
		_, err = e.store.AddMember(ctx, e.op, "other-1", other.ID, id, store.RoleWorker)
	}
	if err != nil {
		t.Fatal(err)
	}
	code, ch := e.rebind(t, "new")
	calls := 0
	e.h.on(nil, func(context.Context, string) error {
		if calls++; calls == 2 {
			_, err := e.offer(t, "o-1", "task-1")
			return err
		}
		return nil
	})
	if r := e.redeem(t, "r1", code, ch, "new"); r.body["code"] != "work_outstanding" || !strings.Contains(r.raw, leftDisabled) {
		t.Fatalf("work offered meanwhile: %d %s", r.status, r.raw)
	}
}

// What the store refuses is refused before any disable; work offered while
// the hub answers is refused after it, with the link unchanged. A rebind to
// the user already linked disables nothing.
func TestRebindRefusedByTheStore(t *testing.T) {
	e := setupLife(t)
	id := e.worker.agent.ID
	e.joinAs(t, "taken", "taken")
	refuse := func(what, code string, r reply) {
		t.Helper()
		if r.body["code"] != code || e.h.asked() != "" || e.h.state(e.team.ID, id) != "active" || strings.Contains(r.raw, "disabled") {
			t.Fatalf("%s: %d %s", what, r.status, r.raw)
		}
	}
	code, ch := e.rebind(t, "taken")
	refuse("a user linked elsewhere", "identity_already_linked", e.redeem(t, "r1", code, ch, "taken"))
	code, ch = e.rebind(t, "new")
	refuse("another user", "identity_mismatch", e.redeem(t, "r2", code, ch, "stranger"))
	code, ch = e.invited(t, store.InvitationRequest{Purpose: store.PurposeRebind, Role: store.RoleIndependent, AgentID: id, ExpectedUserID: "user-new"})
	refuse("another role", "role_conflict", e.redeem(t, "r3", code, ch, "new"))

	code, ch = e.rebind(t, "worker")
	if r := e.redeem(t, "r4", code, ch, "worker"); r.status != http.StatusOK || r.body["rebound"] != false || e.h.asked() != "" {
		t.Fatalf("the user already linked: %d %s", r.status, r.raw)
	}

	code, ch = e.rebind(t, "new")
	e.h.on(nil, func(context.Context, string) error {
		_, err := e.offer(t, "o-1", "task-1")
		return err
	})
	r := e.redeem(t, "r5", code, ch, "new")
	e.h.on(nil, nil)
	if msg, _ := r.body["message"].(string); r.body["code"] != "work_outstanding" || !strings.Contains(msg, leftDisabled) {
		t.Fatalf("work offered meanwhile: %d %s", r.status, r.raw)
	}
	if a, err := e.store.GetAgent(context.Background(), id); err != nil || a.Linked.UserID != "user-worker" {
		t.Fatalf("the link: %+v, %v", a.Linked, err)
	}
	e.ensured(t, e.worker.token, http.StatusOK, "")
	e.h.asked()
	refuse("open work", "work_outstanding", e.redeem(t, "r5", code, ch, "new"))
}

// A refusal says that a name is disabled only when the hub answered so: a hub
// without the name disabled none.
func TestRefusedActsWithoutAName(t *testing.T) {
	e := setupLife(t)
	id := e.worker.agent.ID
	n := 0
	offer := func(context.Context, string) error {
		n++
		_, err := e.offer(t, fmt.Sprintf("o-%d", n), fmt.Sprintf("task-%d", n))
		return err
	}
	e.h.mu.Lock()
	delete(e.h.names, e.team.ID+"/"+id)
	e.h.mu.Unlock()
	code, ch := e.rebind(t, "new")
	e.h.on(nil, offer)
	r := e.redeem(t, "r1", code, ch, "new")
	if r.body["code"] != "work_outstanding" || strings.Contains(r.raw, "disabled") || n != 1 {
		t.Fatalf("the rebind: %d %s", r.status, r.raw)
	}

	e = setupLife(t)
	e.h.mu.Lock()
	delete(e.h.names, e.team.ID+"/"+e.worker.agent.ID)
	e.h.mu.Unlock()
	e.h.on(nil, offer)
	if r := e.removeRefused(t, http.StatusConflict, "work_outstanding"); strings.Contains(r.raw, "disabled") || n != 2 {
		t.Fatalf("the removal: %s", r.raw)
	}
}

// An ensure of the earlier owner that comes during a rebind waits for it. It
// does not reach the hub after a rebind that succeeds, and enables the name
// after one that is refused.
func TestAnEnsureDuringARebind(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprint("refused ", refused), func(t *testing.T) {
			e := setupLife(t)
			id := e.worker.agent.ID
			code, ch := e.rebind(t, "new")
			inside := make(chan struct{})
			gate, open := opened(t)
			if refused {
				e.h.answer(&hubteams.Error{Code: hubteams.CodeUnavailable, Reason: "timeout"}, "")
			}
			e.h.on(nil, func(context.Context, string) error { close(inside); <-gate; return nil })
			rebind := e.background(func() reply { return e.redeem(t, "r1", code, ch, "new") })
			arrived(t, inside, rebind)
			ensure := e.background(func() reply { return e.ensureName(t, e.worker.token, map[string]any{"client": "claude"}) })
			notYet(t, "the ensure", ensure)
			open()
			r, en := answered(t, "the rebind", rebind), answered(t, "the ensure", ensure)
			asked, state := e.h.asked(), e.h.state(e.team.ID, id)
			if refused {
				if r.body["code"] != "name_outcome_unknown" || en.status != http.StatusOK || state != "active" {
					t.Fatalf("%d %s / %d %s, the name is %s", r.status, r.raw, en.status, en.raw, state)
				}
				return
			}
			if r.status != http.StatusOK || en.body["code"] != "invalid_token" || asked != "disable "+id || state != "disabled" {
				t.Fatalf("%d %s / %d %s, the hub was asked %q, the name is %s", r.status, r.raw, en.status, en.raw, asked, state)
			}
		})
	}
}

// A binding that cannot carry team.names refuses both acts with the
// operator's step, and asks the hub nothing.
func TestActsWithoutTeamNames(t *testing.T) {
	e := setupLife(t)
	code, ch := e.rebind(t, "new")
	before := e.dump(t)
	e.h.mu.Lock()
	e.h.perOp = true
	e.h.mu.Unlock()
	e.removeRefused(t, http.StatusConflict, "team_names_no_credential", "one peer credential")
	if r := e.redeem(t, "r1", code, ch, "new"); r.body["code"] != "team_names_no_credential" || !strings.Contains(r.raw, "one peer credential") {
		t.Fatalf("the rebind: %d %s", r.status, r.raw)
	}
	if asked := e.h.asked(); asked != "" {
		t.Fatalf("the hub was asked %q", asked)
	}
	e.same(t, "an act without team.names", before)
}

// Leaving one team of two disables that membership's name only, and a team
// with members and names keeps its hub.
func TestOtherNamesStay(t *testing.T) {
	e := setupLife(t)
	ctx, id := context.Background(), e.worker.agent.ID
	other, err := e.store.CreateTeam(ctx, e.op, "other", store.NewTeam{Name: "other", Hub: coordHubAlias})
	if err == nil {
		_, err = e.store.AddMember(ctx, e.op, "other-1", other.ID, id, store.RoleWorker)
	}
	if err != nil {
		t.Fatal(err)
	}
	e.h.mu.Lock()
	e.h.names[other.ID+"/"+id] = &lifeName{name: "worker.other", owner: "redemption-worker", state: "active"}
	e.h.mu.Unlock()
	if _, err := e.store.SetTeamHub(ctx, e.op, "move", e.team.ID, "elsewhere"); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("a team moved to another hub: %v", err)
	}
	if got, r := e.remove(t, id); r.status != http.StatusOK || got.Name != "worker.crew" {
		t.Fatalf("remove: %d %s", r.status, r.raw)
	}
	if e.h.state(e.team.ID, id) != "disabled" || e.h.state(other.ID, id) != "active" {
		t.Fatalf("the names: %s and %s", e.h.state(e.team.ID, id), e.h.state(other.ID, id))
	}
	if m, err := e.store.ListMembers(ctx, other.ID); err != nil || len(m) != 1 {
		t.Fatalf("the other team: %+v, %v", m, err)
	}
}
