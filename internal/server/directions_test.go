package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/hubteams"
	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

// mailHub is a stand-in hub that keeps rights as aimem does, by the
// recipient's membership and the sender's name. fail answers a call's error
// before the hub acts, lose after it did.
type mailHub struct {
	*namesHub
	mu     sync.Mutex
	rights map[string]bool
	calls  []string
	fail   func(call string) error
	lose   func(call string) error
}

func newMailHub() *mailHub {
	return &mailHub{namesHub: &namesHub{grantingHub: &grantingHub{grants: []string{"project-example"}}}, rights: map[string]bool{}}
}

func (h *mailHub) right(verb, agent, sender string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := sender + ">" + agent
	call := verb + " " + key
	h.calls = append(h.calls, call)
	if h.fail != nil {
		if err := h.fail(call); err != nil {
			return err
		}
	}
	if verb == "give" {
		h.rights[key] = true
	} else {
		delete(h.rights, key)
	}
	if h.lose != nil {
		return h.lose(call)
	}
	return nil
}

func (h *mailHub) GiveTeamNameRight(_ context.Context, _, agent, sender string) (hubteams.TeamNameRight, error) {
	return hubteams.TeamNameRight{}, h.right("give", agent, sender)
}
func (h *mailHub) WithdrawTeamNameRight(_ context.Context, _, agent, sender string) error {
	return h.right("withdraw", agent, sender)
}

func (h *mailHub) set(fail, lose func(string) error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fail, h.lose = fail, lose
}

func (h *mailHub) took() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

func always(err error) func(string) error { return func(string) error { return err } }

func hubErr(code string) *hubteams.Error { return &hubteams.Error{Code: code} }

type mailEnv struct {
	*coordEnv
	h   *mailHub
	mu  sync.Mutex
	now time.Time
}

// setupMail is the team of setupCoordinationWith with every member's hub
// name ensured and the worker driven by the test: a change does not wait
// for it.
func setupMail(t *testing.T) *mailEnv {
	t.Helper()
	m := &mailEnv{h: newMailHub(), now: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)}
	m.coordEnv = setupCoordinationWith(t, true, WithHub(coordHubAlias, coordHub, m.h), func(s *Server) {
		s.rightsWait = 0
		s.rightsClock = m.clock
	})
	for _, who := range []member{m.lead, m.worker, m.indep} {
		if r := m.ensureName(t, who.token, map[string]any{"client": "claude"}); r.status != http.StatusOK {
			t.Fatalf("ensure: %d %s", r.status, r.raw)
		}
	}
	return m
}

func (m *mailEnv) clock() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.now
}

// pass moves the clock past the budget's minute and runs one pass.
func (m *mailEnv) pass(after time.Duration) {
	m.mu.Lock()
	m.now = m.now.Add(after)
	m.mu.Unlock()
	m.srv.rightsPass(context.Background())
}

// stand are the rights on the hub, by the members' labels.
func (m *mailEnv) stand() string {
	m.h.mu.Lock()
	defer m.h.mu.Unlock()
	names := strings.NewReplacer(m.lead.agent.ID, "lead", m.worker.agent.ID, "worker", m.indep.agent.ID, "indep")
	var out []string
	for k := range m.h.rights {
		out = append(out, names.Replace(k))
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func (m *mailEnv) wantStand(t *testing.T, what, want string) {
	t.Helper()
	if got := m.stand(); got != want {
		t.Fatalf("%s: the hub has %q, want %q", what, got, want)
	}
}

func (m *mailEnv) show(t *testing.T) opapi.TeamDirections {
	t.Helper()
	return directionsAnswer(t, m.ask(t, http.MethodGet, "?id="+m.team.ID, ""))
}

func (m *mailEnv) turn(t *testing.T, from, to string, on bool) opapi.TeamDirections {
	t.Helper()
	return directionsAnswer(t, m.post(t, directionBody(m.team.ID, from, to, on)))
}

func (m *mailEnv) post(t *testing.T, body string) reply {
	t.Helper()
	return m.ask(t, http.MethodPost, "", body)
}

// ensureRefused is the worker's ensure, which the hub refuses as limited,
// with a time when after is not 0.
func (m *mailEnv) ensureRefused(t *testing.T, after time.Duration) {
	t.Helper()
	answer := func(err error) {
		m.h.namesHub.mu.Lock()
		defer m.h.namesHub.mu.Unlock()
		m.h.err = err
	}
	answer(&hubteams.Error{Code: "rate_limited", Retryable: true, RetryAfter: after})
	defer answer(nil)
	n := m.h.namesHub.calls()
	r := m.ensureName(t, m.worker.token, map[string]any{"client": "claude"})
	refusedAs(t, r, http.StatusTooManyRequests, "rate_limited")
	want := ""
	if after > 0 {
		want = strconv.Itoa(int(after.Seconds()))
	}
	if got := r.header.Get("Retry-After"); got != want || m.h.namesHub.calls() != n+1 {
		t.Fatalf("the member's Retry-After is %q, want the hub's %q; %d calls", got, want, m.h.namesHub.calls()-n)
	}
}

// ask calls the directions route as the operator.
func (m *mailEnv) ask(t *testing.T, method, query, body string) reply {
	t.Helper()
	req, err := http.NewRequest(method, m.url(opapi.TeamDirectionsPath)+query, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+m.opToken)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := m.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return reply{status: resp.StatusCode, raw: string(raw)}
}

func directionBody(team, from, to string, on bool) string {
	end := func(s string) string {
		kind, ref, _ := strings.Cut(s, ":")
		return fmt.Sprintf(`{"kind":%q,"ref":%q}`, kind, ref)
	}
	return fmt.Sprintf(`{"team_id":%q,"from":%s,"to":%s,"on":%v}`, team, end(from), end(to), on)
}

func directionsAnswer(t *testing.T, r reply) opapi.TeamDirections {
	t.Helper()
	var d opapi.TeamDirections
	if r.status != http.StatusOK || json.Unmarshal([]byte(r.raw), &d) != nil {
		t.Fatalf("directions: %d %s", r.status, r.raw)
	}
	return d
}

// The default gives the coordinator its rights after the ensures; a
// direction goes on and off, and the hub ends as the table says.
func TestDirectionsReachTheHub(t *testing.T) {
	m := setupMail(t)
	if d := m.show(t); d.Directions[0].Rights != 2 || d.Directions[0].Given != 0 || !d.Directions[0].Default {
		t.Fatalf("before a pass: %+v", d)
	}
	m.pass(0)
	m.wantStand(t, "the default", "lead.crew>indep lead.crew>worker")
	if d := m.show(t); d.Directions[0].Given != 2 || d.Problem != "" || len(d.Withdrawing) != 0 {
		t.Fatalf("after a pass: %+v", d)
	}
	n := m.h.took()
	m.pass(time.Minute)
	if m.h.took() != n {
		t.Fatal("a pass with nothing due called the hub")
	}
	d := m.turn(t, "member:worker", "coordinator", true)
	if v := d.Directions[1]; !v.Changed || !v.On || v.From.Ref != m.worker.agent.ID || v.From.Label != "worker" || d.Directions[0].Changed {
		t.Fatalf("on: %+v", d)
	}
	m.pass(time.Minute)
	m.wantStand(t, "on", "lead.crew>indep lead.crew>worker worker.crew>lead")
	if d := m.turn(t, "member:worker", "coordinator", false); len(d.Directions[1].Withdrawing) != 1 || len(d.Withdrawing) != 1 {
		t.Fatalf("off before the pass: %+v", d)
	}
	m.pass(time.Minute)
	m.wantStand(t, "off", "lead.crew>indep lead.crew>worker")
	m.turn(t, "all", "all", true)
	if d := m.turn(t, "coordinator", "all", false); len(d.Directions[0].Kept) != 2 || d.Directions[0].Kept[0].By[0].From.Kind != "all" {
		t.Fatalf("kept by all -> all: %+v", d.Directions[0])
	}
}

// The route's refusals change nothing and never repeat the input.
func TestDirectionsRouteRefuses(t *testing.T) {
	m := setupMail(t)
	for name, c := range map[string]struct {
		body   string
		status int
	}{
		"no team":      {directionBody("", "all", "all", true), 400},
		"unknown team": {directionBody("nowhere", "all", "all", true), 404},
		"no on":        {`{"team_id":"` + m.team.ID + `","from":{"kind":"all"},"to":{"kind":"all"}}`, 400},
		"no ends":      {`{"team_id":"` + m.team.ID + `","on":true}`, 400},
		"another field": {`{"team_id":"` + m.team.ID +
			`","from":{"kind":"all","label":"x"},"to":{"kind":"all"},"on":true}`, 400},
		"an empty body": {``, 400},
		"a bad name":    {directionBody(m.team.ID, "name:BAD-INPUT", "all", true), 400},
		"a bad member":  {directionBody(m.team.ID, "member:BAD-INPUT", "all", true), 400},
		"a bad kind":    {directionBody(m.team.ID, "BAD-INPUT", "all", true), 400},
	} {
		if r := m.post(t, c.body); r.status != c.status || strings.Contains(r.raw, "BAD-INPUT") {
			t.Errorf("%s: %d %s", name, r.status, r.raw)
		}
	}
	for query, status := range map[string]int{"": 400, "?id=": 400, "?id=nowhere": 404} {
		if r := m.ask(t, http.MethodGet, query, ""); r.status != status {
			t.Errorf("show%s: %d %s", query, r.status, r.raw)
		}
	}
	if d := m.show(t); len(d.Directions) != 1 {
		t.Fatalf("a refused direction was stored: %+v", d)
	}
}

// A call whose answer was lost after the hub acted ends right: given again
// while the direction is on, withdrawn when it goes off.
func TestALostAnswerIsSettled(t *testing.T) {
	m := setupMail(t)
	m.h.set(nil, always(hubErr(hubteams.CodeUnavailable)))
	m.pass(0)
	m.wantStand(t, "the give whose answer was lost", "lead.crew>indep")
	if d := m.show(t); d.Problem != hubteams.CodeUnavailable || d.Directions[0].Given != 0 {
		t.Fatalf("after a lost answer: %+v", d)
	}
	if d := m.turn(t, "coordinator", "all", false); len(d.Withdrawing) != 1 {
		t.Fatalf("off after a lost give: %+v", d)
	}
	m.h.set(nil, nil)
	m.pass(time.Minute)
	m.wantStand(t, "off", "")
	if d := m.show(t); len(d.Withdrawing) != 0 || d.Problem != "" {
		t.Fatalf("settled: %+v", d)
	}
}

// A hub that does not answer, or takes no right, gets one call in a pass;
// a refusal of the whole hub is left alone for a wait that grows, a limit
// for the hub's Retry-After. A change of a direction ends aicrewd's own wait
// and never the hub's, and a repeat ends none.
func TestAHubThatTakesNoRight(t *testing.T) {
	limited := hubErr("rate_limited")
	limited.RetryAfter = 5 * time.Minute
	for _, c := range []struct {
		err     *hubteams.Error
		problem string
		wait    time.Duration
	}{
		{hubErr(hubteams.CodeUnavailable), hubteams.CodeUnavailable, 0},
		{limited, "rate_limited", 5 * time.Minute},
		{hubErr("rate_limited"), "rate_limited", 0},
		{hubErr(hubteams.CodeTeamNamesUnsupported), hubteams.CodeTeamNamesUnsupported, time.Minute},
		{hubErr("peer_unauthenticated"), "hub_peer_refused", time.Minute},
		{&hubteams.Error{Code: hubteams.CodeUnavailable, Reason: "credential_file"}, "peer_credential_unreadable", 0},
		{hubErr("a code of a later hub"), hubteams.CodeUnavailable, 0},
	} {
		t.Run(c.problem+" "+c.err.Code, func(t *testing.T) {
			m := setupMail(t)
			m.h.set(always(c.err), nil)
			m.pass(0)
			if n := m.h.took(); n != 1 {
				t.Fatalf("%d calls in one pass", n)
			}
			if d := m.show(t); d.Problem != c.problem || len(d.Directions[0].Refused) != 0 {
				t.Fatalf("shown: %+v", d)
			}
			if c.wait > 0 {
				m.pass(c.wait - time.Second)
				if n := m.h.took(); n != 1 {
					t.Fatalf("called before %v", c.wait)
				}
			}
			m.pass(time.Second)
			if n := m.h.took(); n != 2 {
				t.Fatalf("%d calls after the wait", n)
			}
			m.h.set(nil, nil)
			if c.wait > 0 {
				m.turn(t, "coordinator", "all", true)
				m.turn(t, "member:worker", "coordinator", false)
				m.pass(0)
				m.wantStand(t, "after a repeat", "")
			}
			m.turn(t, "member:worker", "coordinator", true)
			m.pass(0)
			if c.err.RetryAfter > 0 {
				m.wantStand(t, "a change before the hub's time", "")
				m.pass(c.wait - time.Second)
				m.wantStand(t, "a second before the hub's time", "")
				m.pass(time.Second)
			}
			m.wantStand(t, "after a change", "lead.crew>indep lead.crew>worker worker.crew>lead")
			if d := m.show(t); d.Problem != "" {
				t.Fatalf("the problem stayed: %+v", d)
			}
		})
	}
}

// A refusal of one right holds up no other; name_not_found completes a
// withdrawal.
func TestARefusalOfOneRight(t *testing.T) {
	for _, code := range []string{"name_inactive", "name_not_found", "profile_disabled"} {
		t.Run(code, func(t *testing.T) {
			m := setupMail(t)
			m.h.set(func(call string) error {
				if call == "give lead.crew>"+m.worker.agent.ID {
					return hubErr(code)
				}
				return nil
			}, nil)
			m.pass(0)
			m.wantStand(t, "one refused", "lead.crew>indep")
			if v := m.show(t).Directions[0]; v.Given != 1 || len(v.Refused) != 1 || v.Refused[0] != (opapi.TeamRight{From: "lead.crew",
				To: "worker.crew", Refusal: code}) {
				t.Fatalf("shown: %+v", v)
			}
			m.h.set(always(hubErr(code)), nil)
			m.turn(t, "coordinator", "all", false)
			m.pass(time.Minute)
			if left := len(m.show(t).Withdrawing); (left == 0) != (code == "name_not_found") {
				t.Fatalf("%d withdrawals left", left)
			}
		})
	}
}

// A binding of per-operation files gets no call, and the table says why.
func TestDirectionsWithoutTheCredential(t *testing.T) {
	m := setupMail(t)
	alone, err := m.store.CreateTeam(context.Background(), m.op, "team-alone", store.NewTeam{Name: "alone"})
	if err != nil {
		t.Fatal(err)
	}
	if d := directionsAnswer(t, m.ask(t, http.MethodGet, "?id="+alone.ID, "")); d.Problem != "team_without_hub" {
		t.Fatalf("a team without a hub: %+v", d)
	}
	m.h.perOp = true
	m.pass(0)
	if d := m.show(t); d.Problem != hubteams.CodeNoTeamNames || m.h.took() != 0 {
		t.Fatalf("%+v, %d calls", d, m.h.took())
	}
}

// A minute takes at most rightsPerMinute calls to a hub, and the next ones
// take the rest.
func TestTheWorkersBudget(t *testing.T) {
	m := setupMail(t)
	const outside = 2 * rightsPerMinute
	for i := range outside {
		m.turn(t, fmt.Sprintf("name:n%d", i), "member:worker", true)
	}
	total := outside + 2
	for want := rightsPerMinute; want < total; want += rightsPerMinute {
		m.pass(time.Minute)
		m.pass(time.Second)
		if n := m.h.took(); n != want {
			t.Fatalf("%d calls, want %d", n, want)
		}
	}
	m.pass(time.Minute)
	if n := m.h.took(); n != total {
		t.Fatalf("%d calls in all, want %d", n, total)
	}
}

// restart is another aicrewd on the same store and hub, whose worker runs.
// The answer wakes it and returns once its pass has ended.
func (m *mailEnv) restart(t *testing.T) (*Server, func(after time.Duration)) {
	t.Helper()
	s, err := New(m.srv.cfg, m.store, m.srv.log, WithHub(coordHubAlias, coordHub, m.h))
	if err != nil {
		t.Fatal(err)
	}
	s.rightsClock, s.rightsEvery = m.clock, 10*hangGuard
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.runRights(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	pass := func(after time.Duration) {
		t.Helper()
		m.mu.Lock()
		m.now = m.now.Add(after)
		m.mu.Unlock()
		ended := make(chan struct{})
		s.rights.mu.Lock()
		s.rights.waiting = append(s.rights.waiting, ended)
		s.rights.mu.Unlock()
		s.kickRights()
		select {
		case <-ended:
		case <-time.After(hangGuard):
			t.Fatal("the worker made no pass")
		}
	}
	pass(0)
	return s, pass
}

// A restart forgets the minute's calls, so the first minute has none.
func TestARestartKeepsTheBudget(t *testing.T) {
	m := setupMail(t)
	for i := range rightsPerMinute {
		m.turn(t, fmt.Sprintf("name:n%d", i), "member:worker", true)
	}
	m.pass(0)
	if n := m.h.took(); n != rightsPerMinute {
		t.Fatalf("%d calls before the restart", n)
	}
	_, pass := m.restart(t)
	pass(time.Minute - time.Second)
	if n := m.h.took(); n != rightsPerMinute {
		t.Fatalf("%d calls in the first minute after the restart", n-rightsPerMinute)
	}
	pass(time.Second)
	if n := m.h.took(); n != rightsPerMinute+2 {
		t.Fatalf("%d calls in all", n)
	}
}

// The hub's Retry-After outlasts a restart, also one that comes while the
// answer is read, and the table says why nothing is applied.
func TestARestartKeepsTheHubsTime(t *testing.T) {
	for _, code := range []string{"rate_limited", "identity_unavailable"} {
		t.Run(code, func(t *testing.T) {
			m := setupMail(t)
			limited := hubErr(code)
			limited.RetryAfter = 5 * time.Minute
			ctx, stop := context.WithCancel(context.Background())
			m.h.set(func(string) error { stop(); return limited }, nil)
			m.srv.rightsPass(ctx)
			m.h.set(nil, nil)
			s, pass := m.restart(t)
			pass(5*time.Minute - time.Second)
			if n := m.h.took(); n != 1 {
				t.Fatalf("%d calls before the hub's time", n-1)
			}
			w := httptest.NewRecorder()
			s.answerDirections(w, httptest.NewRequest(http.MethodGet, "/", nil), m.op, m.team.ID, nil)
			if d := directionsAnswer(t, reply{status: w.Code, raw: w.Body.String()}); d.Problem != "rate_limited" {
				t.Fatalf("shown: %+v", d)
			}
			pass(time.Second)
			m.wantStand(t, "after the hub's time", "lead.crew>indep lead.crew>worker")
		})
	}
}

// The wait after a refusal of the whole hub doubles up to 30 minutes, and
// an answer starts it anew.
func TestTheHubsWaitGrows(t *testing.T) {
	m := setupMail(t)
	refuse := always(hubErr("peer_unauthenticated"))
	m.h.set(refuse, nil)
	m.pass(0)
	n := 1
	for _, wait := range []time.Duration{1, 2, 4, 8, 16, 30, 30} {
		m.pass(wait*time.Minute - time.Second)
		if got := m.h.took(); got != n {
			t.Fatalf("called before %v", wait*time.Minute)
		}
		m.pass(time.Second)
		if n++; m.h.took() != n {
			t.Fatalf("not called after %v", wait*time.Minute)
		}
	}
	m.h.set(nil, nil)
	m.pass(30 * time.Minute)
	m.wantStand(t, "taken", "lead.crew>indep lead.crew>worker")
	m.turn(t, "member:worker", "coordinator", true)
	m.h.set(refuse, nil)
	m.pass(0)
	m.h.set(nil, nil)
	m.pass(time.Minute)
	m.wantStand(t, "a minute after a new refusal", "lead.crew>indep lead.crew>worker worker.crew>lead")
}

// The worker looks again by itself, with nothing that wakes it.
func TestTheWorkerLooksAgain(t *testing.T) {
	if RightsEvery != time.Minute {
		t.Fatalf("a pass every %v", RightsEvery)
	}
	m := setupMail(t)
	m.h.set(func(string) error {
		if len(m.h.calls) == 1 { // under the hub's lock
			return hubErr(hubteams.CodeUnavailable)
		}
		return nil
	}, nil)
	m.srv.rightsEvery, m.srv.rightsHold = time.Millisecond, 0
	select {
	case <-m.srv.rightsKick: // the ensures' wake
	default:
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.srv.runRights(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	const want = "lead.crew>indep lead.crew>worker"
	for start := time.Now(); m.stand() != want && time.Since(start) < hangGuard; {
		time.Sleep(5 * time.Millisecond)
	}
	m.wantStand(t, "with no wake", want)
}

// A changed name is logged once with both names, and the member is answered.
func TestAChangedNameIsLoggedOnce(t *testing.T) {
	m := setupMail(t)
	if _, err := m.store.RecordTeamName(context.Background(), store.ReconcilerCaller(), m.team.ID, m.worker.agent.ID, "before.crew"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if r := m.ensureName(t, m.worker.token, map[string]any{"client": "claude"}); r.status != http.StatusOK {
			t.Fatalf("ensure: %d %s", r.status, r.raw)
		}
	}
	const line = `"old":"before.crew","name":"worker.crew"`
	logs := m.logs.String()
	if n, all := strings.Count(logs, line), strings.Count(logs, "the hub answers another name"); n != 1 || all != 1 {
		t.Fatalf("%d lines with both names, %d lines of a changed name", n, all)
	}
}

// One hub that does not answer holds up no team of another hub.
func TestAnotherHubsTeamGoesOn(t *testing.T) {
	ctx := context.Background()
	m := setupMail(t)
	other := newMailHub()
	WithHub("other", "hub-other", other)(m.srv)
	team, err := m.store.CreateTeam(ctx, m.op, "team-2", store.NewTeam{Name: "second", Hub: "other"})
	if err != nil {
		t.Fatal(err)
	}
	for label, role := range map[string]store.Role{"boss": store.RoleCoordinator, "hand": store.RoleWorker} {
		a, err := m.store.CreateAgent(ctx, m.op, "agent-"+label, store.NewAgent{Label: label})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.store.AddMember(ctx, m.op, "member-"+label, team.ID, a.ID, role); err != nil {
			t.Fatal(err)
		}
		if _, err := m.store.RecordTeamName(ctx, store.ReconcilerCaller(), team.ID, a.ID, label+".second"); err != nil {
			t.Fatal(err)
		}
	}
	m.h.set(always(hubErr(hubteams.CodeUnavailable)), nil)
	m.pass(0)
	if m.h.took() != 1 || other.took() != 1 || len(other.rights) != 1 {
		t.Fatalf("%d calls to the hub that is down, %d to the other", m.h.took(), other.took())
	}
}

// An ensure wakes the worker: nothing else does here before the guard.
func TestAnEnsureWakesTheWorker(t *testing.T) {
	h := newMailHub()
	e := setupCoordinationWith(t, true, WithHub(coordHubAlias, coordHub, h), func(s *Server) {
		s.rightsEvery, s.rightsHold = 10*hangGuard, 0
	})
	m := &mailEnv{coordEnv: e, h: h}
	for _, who := range []member{e.lead, e.worker, e.indep} {
		if r := e.ensureName(t, who.token, map[string]any{"client": "claude"}); r.status != http.StatusOK {
			t.Fatalf("ensure: %d %s", r.status, r.raw)
		}
	}
	const want = "lead.crew>indep lead.crew>worker"
	for start := time.Now(); m.stand() != want && time.Since(start) < hangGuard; {
		time.Sleep(5 * time.Millisecond)
	}
	m.wantStand(t, "after the ensures", want)
}

// The ensure answers its member whatever becomes of the rights; the change
// of a direction waits for the pass that applies it.
func TestTheWorkerRuns(t *testing.T) {
	h := newMailHub()
	e := setupCoordinationWith(t, true, WithHub(coordHubAlias, coordHub, h), func(s *Server) {
		s.rightsEvery, s.rightsHold, s.rightsWait = hangGuard, 0, hangGuard
	})
	m := &mailEnv{coordEnv: e, h: h}
	h.set(always(hubErr(hubteams.CodeUnavailable)), nil)
	for _, who := range []member{e.lead, e.worker, e.indep} {
		if r := e.ensureName(t, who.token, map[string]any{"client": "claude"}); r.status != http.StatusOK {
			t.Fatalf("ensure: %d %s", r.status, r.raw)
		}
	}
	h.set(nil, nil)
	if d := m.turn(t, "member:worker", "coordinator", true); d.Directions[0].Given != 2 || d.Directions[1].Given != 1 {
		t.Fatalf("the answer of a change: %+v", d)
	}
	m.wantStand(t, "after the change", "lead.crew>indep lead.crew>worker worker.crew>lead")
}

// The hub's time that a member's ensure was given holds the calls for
// rights, a change of a direction included.
func TestAnEnsuresTimeHoldsTheRights(t *testing.T) {
	m := setupMail(t)
	m.pass(0)
	const before = "lead.crew>indep lead.crew>worker"
	m.wantStand(t, "the default", before)
	m.ensureRefused(t, 7*time.Second)
	m.pass(time.Second)
	m.turn(t, "member:worker", "coordinator", true)
	m.pass(0)
	n := m.h.took()
	if d := m.show(t); n != 2 || d.Problem != "rate_limited" || d.Directions[1].Given != 0 {
		t.Fatalf("%d calls, shown %+v", n, d)
	}
	m.pass(6*time.Second - time.Nanosecond)
	if m.h.took() != n {
		t.Fatal("called before the hub's time")
	}
	m.pass(time.Nanosecond)
	m.wantStand(t, "at the hub's time", before+" worker.crew>lead")
	if d := m.show(t); d.Problem != "" {
		t.Fatalf("the problem stayed: %+v", d)
	}
}

func TestAnEnsuresTimeOutlastsARestart(t *testing.T) {
	m := setupMail(t)
	m.ensureRefused(t, 5*time.Minute)
	_, pass := m.restart(t)
	pass(5*time.Minute - time.Second)
	if n := m.h.took(); n != 0 {
		t.Fatalf("%d calls before the hub's time", n)
	}
	pass(time.Second)
	m.wantStand(t, "after the hub's time", "lead.crew>indep lead.crew>worker")
}

// The pass under way stops at its next call.
func TestAnEnsureRefusedInAPass(t *testing.T) {
	m := setupMail(t)
	m.h.set(func(string) error { m.ensureRefused(t, 7*time.Second); return nil }, nil)
	m.pass(0)
	m.h.set(nil, nil)
	m.wantStand(t, "the call under way", "lead.crew>indep")
	if n := m.h.took(); n != 1 {
		t.Fatalf("%d calls in the pass", n)
	}
	m.pass(7 * time.Second)
	m.wantStand(t, "after the hub's time", "lead.crew>indep lead.crew>worker")
}

func TestAShorterTimeLeavesTheLonger(t *testing.T) {
	m := setupMail(t)
	m.ensureRefused(t, 5*time.Minute)
	m.ensureRefused(t, 7*time.Second)
	m.pass(5*time.Minute - time.Second)
	m.wantStand(t, "before the longer time", "")
	m.pass(time.Second)
	m.wantStand(t, "after the longer time", "lead.crew>indep lead.crew>worker")
}

func TestAnEnsureWithoutATimeHoldsNothing(t *testing.T) {
	m := setupMail(t)
	m.ensureRefused(t, 0)
	if d, err := m.store.GetTeamDirections(context.Background(), m.op, m.team.ID); err != nil || !d.NotBefore.IsZero() {
		t.Fatalf("recorded: %v, %v", d.NotBefore, err)
	}
	m.pass(0)
	m.wantStand(t, "right after", "lead.crew>indep lead.crew>worker")
}

// aicrewd holds its own calls only: while the time runs, whoever was given
// it, an ensure reaches the hub and gets the hub's answer.
func TestAnEnsurePassesWhileTheTimeRuns(t *testing.T) {
	for name, given := range map[string]func(*testing.T, *mailEnv){
		"to a call for a right": func(_ *testing.T, m *mailEnv) {
			limited := hubErr("rate_limited")
			limited.RetryAfter = 5 * time.Minute
			m.h.set(always(limited), nil)
			m.pass(0)
			m.h.set(nil, nil)
		},
		"to an ensure": func(t *testing.T, m *mailEnv) { m.ensureRefused(t, 5*time.Minute) },
	} {
		t.Run(name, func(t *testing.T) {
			m := setupMail(t)
			given(t, m)
			m.ensureRefused(t, 7*time.Second)
			n := m.h.namesHub.calls()
			if r := m.ensureName(t, m.worker.token, map[string]any{"client": "claude"}); r.status != http.StatusOK || m.h.namesHub.calls() != n+1 {
				t.Fatalf("the ensure: %d %s", r.status, r.raw)
			}
			m.pass(5*time.Minute - time.Second)
			m.wantStand(t, "the ensure ended the wait", "")
			m.pass(time.Second)
			m.wantStand(t, "after the hub's time", "lead.crew>indep lead.crew>worker")
		})
	}
}
