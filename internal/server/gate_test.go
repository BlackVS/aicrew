package server

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/forgeident"
	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

// GET /v1/admin/gate answers the operator and an architect credential;
// the credential is checked before the attempt is looked up, so an unknown
// attempt is 404 only to a caller that may read it. An accepted attempt
// with no pull request observed answers every gate and never merge: the
// accept could name no head without a pull request the hub read, so G2
// answers person, and the forge's gates are not read.
func TestGateRoute(t *testing.T) {
	e := setupCoordination(t)
	ctx := context.Background()
	id := e.runningOffer(t)
	seq := e.submit(t, id, "submit-1")
	b, err := e.store.AuthenticateSessionToken(ctx, e.lead.token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.ReviewResult(ctx, e.lead.caller, "review-1", id, store.ResultReview{SessionID: b.SessionID,
		Generation: b.Generation, ResultSeq: seq, Decision: store.ReviewAccept}); err != nil {
		t.Fatal(err)
	}
	q := url.Values{"attempt": {id}}
	adminRefused(t, e.adminCall(t, http.MethodGet, opapi.GatePath, "", q, nil, nil), http.StatusUnauthorized, opapi.CodeUnauthorized)
	adminRefused(t, e.adminCall(t, http.MethodGet, opapi.GatePath, e.lead.token, q, nil, nil), http.StatusUnauthorized, opapi.CodeUnauthorized)
	adminRefused(t, e.adminCall(t, http.MethodGet, opapi.GatePath, "", url.Values{"attempt": {"no-such"}}, nil, nil),
		http.StatusUnauthorized, opapi.CodeUnauthorized)
	adminRefused(t, e.adminCall(t, http.MethodGet, opapi.GatePath, e.opToken, url.Values{"attempt": {"no-such"}}, nil, nil),
		http.StatusNotFound, opapi.CodeNotFound)
	adminRefused(t, e.adminCall(t, http.MethodGet, opapi.GatePath, e.opToken, url.Values{"attempt": {id}, "head": {"x"}}, nil, nil),
		http.StatusBadRequest, opapi.CodeInvalid)
	adminRefused(t, e.adminCall(t, http.MethodGet, opapi.GatePath, e.opToken, url.Values{"attempt": {id, id}}, nil, nil),
		http.StatusBadRequest, opapi.CodeInvalid)
	adminRefused(t, e.adminCall(t, http.MethodGet, opapi.GatePath, e.opToken, nil, nil, nil), http.StatusBadRequest, opapi.CodeInvalid)
	// A query that does not parse is refused before any read: the valid
	// pair is not looked up, and an unknown attempt is not 404.
	for _, raw := range []string{"?attempt=" + id + "&attempt=%ZZ", "?attempt=no-such&x=%ZZ", "?attempt=%ZZ"} {
		adminRefused(t, e.adminCall(t, http.MethodGet, opapi.GatePath+raw, e.opToken, nil, nil, nil),
			http.StatusBadRequest, opapi.CodeInvalid)
	}
	var a opapi.GateAnswer
	got := e.adminCall(t, http.MethodGet, opapi.GatePath, e.opToken, q, nil, &a)
	if got.status != http.StatusOK || a.AttemptID != id || a.Answer != opapi.GatePerson || len(a.Gates) != 14 || a.Head != "" {
		t.Fatalf("the operator: %d %s", got.status, got.raw)
	}
	if g := a.Gates[1]; g.Gate != "G2 accepted result" || g.Value != "person" || g.Text != "the accept of attempt "+id+
		" names no head the hub checked: it was recorded before the hub read accepted heads, or without a forge identity "+
		"for project project-example" {
		t.Fatalf("G2 %+v", g)
	}
	var cred opapi.ArchitectCredential
	if got := e.adminCall(t, http.MethodPost, opapi.ArchitectCredentialsPath, e.opToken, nil,
		opapi.ArchitectCredentialRequest{Label: "planning"}, &cred); got.status != http.StatusCreated {
		t.Fatalf("issue: %d %s", got.status, got.raw)
	}
	if got := e.adminCall(t, http.MethodGet, opapi.GatePath, cred.Bearer, q, nil, &a); got.status != http.StatusOK || a.AttemptID != id {
		t.Fatalf("the architect: %d %s", got.status, got.raw)
	}
}

// gateHead is the head the fake forge's pull request is at.
const gateHead = "3333333333333333333333333333333333333333"

// gateForge is a Gitea as the hub's identity reads it, at any host: the
// hub's account, the attempt's pull request 7 on its branch, and the
// repository; every other path is 404. paths records what was read.
type gateForge struct {
	mu    sync.Mutex
	paths []string
	// head, state and status change pull request 7's answer: its head
	// commit ("" is gateHead), its state ("" is open; "closed" or "merged")
	// and the HTTP status (0 is 200, -1 no answer at all).
	head, state string
	status      int
	// after runs once after pull request 7 was answered, as an event of a
	// member's host that lands between the hub's read and what follows it.
	after func()
}

// pull sets pull request 7's answer.
func (f *gateForge) pull(head, state string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.head, f.state, f.status = head, state, status
}

func (f *gateForge) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.paths = append(f.paths, r.Method+" "+r.URL.Path)
	head, state, status := f.head, f.state, f.status
	after := f.after
	if r.URL.Path == "/api/v1/repos/crew/project-example/pulls/7" {
		f.after = nil
	}
	f.mu.Unlock()
	if after != nil {
		defer after()
	}
	if head == "" {
		head = gateHead
	}
	answer := func(v any) {
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch r.URL.Path {
	case "/api/v1/user":
		answer(map[string]any{"login": "crew-hub"})
	case "/api/v1/repos/crew/project-example/pulls/7":
		if status < 0 { // no answer: the connection is closed at once
			if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = c.Close()
			}
			return
		}
		if status != 0 {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"message":"refused"}`))
			return
		}
		st, merged := "open", false
		switch state {
		case "closed":
			st = "closed"
		case "merged":
			st, merged = "closed", true
		}
		answer(map[string]any{"number": 7, "html_url": "https://git.example.test/crew/project-example/pulls/7",
			"title": "the change", "state": st, "merged": merged, "user": map[string]any{"login": "dev"},
			"head": map[string]any{"ref": "work/task-1", "sha": head, "repo": map[string]any{"full_name": "crew/project-example"}},
			"base": map[string]any{"ref": "main"}})
	case "/api/v1/repos/crew/project-example":
		answer(map[string]any{"default_branch": "main"})
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
	}
}

// The route reads the attempt the store holds: its repository, the pull
// request number the worker's launcher observed and its branch, with the
// hub's forge identity for the attempt's project; H is the head the hub
// read itself, not the one the launcher reported, and every read is a GET.
func TestGateRouteReadsTheForge(t *testing.T) {
	f := &gateForge{}
	fs := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	defer fs.Close()
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, fs.Listener.Addr().String())
	}
	client := &forge.Client{HTTP: &http.Client{Transport: &http.Transport{DialContext: dial,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}}
	e := setupCoordinationWith(t, true, WithGateForge(client))
	ctx := context.Background()
	id := e.runningOffer(t)
	if _, err := e.store.ObservePullWithToken(ctx, e.worker.token, store.PullObservation{Host: "git.example.test",
		Repository: "crew/project-example", Number: 7, URL: "https://git.example.test/crew/project-example/pulls/7",
		State: "open", Head: "work/task-1", HeadCommit: strings.Repeat("4", 40), Checks: forge.ChecksNone, Baseline: true}); err != nil {
		t.Fatal(err)
	}
	seq := e.submit(t, id, "submit-1")
	if _, err := e.srv.ForgeIdentities().Set(ctx, e.op, "set-1", forgeident.SetInput{ProjectID: "project-example",
		Forge: "gitea", Host: "git.example.test", Kind: store.IdentityToken, Account: "crew-hub",
		Secret: []byte("hub-token-0001")}); err != nil {
		t.Fatal(err)
	}
	// The accept names the head the forge shows the hub's identity.
	if got := e.call(t, e.lead.token, AttemptsPath+"/"+id+"/review", "review-1",
		map[string]any{"result_seq": seq, "decision": "accept", "head": gateHead}); got.status != http.StatusOK {
		t.Fatalf("accept: %d %s", got.status, got.raw)
	}
	// What the gate check must leave as it is: the team's recorded grants,
	// the attempt (its block state and revision) and the team's messages.
	stored := func() string {
		t.Helper()
		team, err := e.store.GetTeam(ctx, e.team.ID)
		if err != nil {
			t.Fatal(err)
		}
		att, err := e.store.GetAttempt(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", e.storePath)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var messages int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM messages WHERE team_id = ?`, e.team.ID).Scan(&messages); err != nil {
			t.Fatal(err)
		}
		g, _ := json.Marshal(struct {
			Grants  []store.TeamGrant
			State   string
			ReadAt  any
			Blocked any
			Rev     int64
			Msgs    int
		}{team.Grants, team.GrantsState, team.GrantsReadAt, att.Blocked, att.Revision, messages})
		return string(g)
	}
	before := stored()
	var a opapi.GateAnswer
	got := e.adminCall(t, http.MethodGet, opapi.GatePath, e.opToken, url.Values{"attempt": {id}}, nil, &a)
	if got.status != http.StatusOK || a.Head != gateHead || a.Number != 7 || a.Repository != "crew/project-example" ||
		a.Answer == opapi.GateMerge {
		t.Fatalf("the answer: %d %s", got.status, got.raw)
	}
	want := map[string]string{
		"G1 identity":        "pass the hub's forge identity for project project-example is usable (account crew-hub)",
		"G2 accepted result": `pass accepted result 1 of attempt ` + id + ` at ` + gateHead + `, pull request 7 on its branch "work/task-1"`,
		"G4 state and head":  "pass pull request 7 is open at " + gateHead,
		"G13 no stop":        "pass no stop of attempt " + id + " is requested",
	}
	seen := map[string]int{}
	for _, g := range a.Gates {
		seen[g.Gate]++
		if w, ok := want[g.Gate]; ok && g.Value+" "+g.Text != w {
			t.Errorf("%s: %s %s\n want %s", g.Gate, g.Value, g.Text, w)
		}
	}
	for gate := range want {
		if seen[gate] != 1 {
			t.Errorf("%s appears %d times, want once", gate, seen[gate])
		}
	}
	// G2 reads the hub's binding live, after the offer: a binding that
	// moved, a project no longer granted and a read that does not answer.
	g2 := func(name, wantValue, wantText string) {
		t.Helper()
		var b opapi.GateAnswer
		if got := e.adminCall(t, http.MethodGet, opapi.GatePath, e.opToken, url.Values{"attempt": {id}}, nil, &b); got.status != http.StatusOK {
			t.Fatalf("%s: %d %s", name, got.status, got.raw)
		}
		n := 0
		for _, g := range b.Gates {
			if g.Gate != "G2 accepted result" {
				continue
			}
			n++
			if g.Value != wantValue || g.Text != wantText {
				t.Errorf("%s: %s %s\n want %s %s", name, g.Value, g.Text, wantValue, wantText)
			}
		}
		if n != 1 {
			t.Errorf("%s: G2 appears %d times, want once", name, n)
		}
		if b.Answer == opapi.GateMerge {
			t.Errorf("%s: the answer is merge", name)
		}
	}
	e.hub.mu.Lock()
	e.hub.repoURL = "https://git.example.test/crew/elsewhere.git"
	e.hub.mu.Unlock()
	g2("the binding moved", "person", "attempt "+id+"'s repository is not the one the hub binds to project project-example now")
	e.hub.mu.Lock()
	e.hub.repoURL, e.hub.repoAccess = "", "read"
	e.hub.mu.Unlock()
	g2("the access changed", "person", "attempt "+id+"'s repository is not the one the hub binds to project project-example now")
	e.hub.mu.Lock()
	e.hub.repoAccess, e.hub.repoKind = "", "github"
	e.hub.mu.Unlock()
	g2("the kind changed", "person", "attempt "+id+"'s repository is not the one the hub binds to project project-example now")
	e.hub.mu.Lock()
	e.hub.repoKind, e.hub.bare = "", []string{"project-example"}
	e.hub.mu.Unlock()
	e.hub.set(false)
	g2("granted with no repository", "person", "the hub binds no repository of project project-example to the attempt's team now")
	e.hub.mu.Lock()
	e.hub.bare = nil
	e.hub.mu.Unlock()
	e.hub.set(false)
	g2("not granted", "person", "the hub binds no repository of project project-example to the attempt's team now")
	e.hub.set(true, "project-example")
	g2("the hub is down", "unknown", "the hub's binding of project project-example could not be read")
	e.hub.set(false, "project-example")
	if after := stored(); after != before {
		t.Errorf("the gate check changed the store:\n before %s\n after  %s", before, after)
	}
	// A step in flight, as the store says it (a pending key: the fixture
	// sets it directly, since no step leaves one behind without a stalled
	// aimem), reads G2 unknown.
	db, err := sql.Open("sqlite", e.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `UPDATE attempts SET pending_key = 'k-1' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	g2("a step in flight", "unknown", "a step of attempt "+id+" is in flight; the gate reads it once it settles")

	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.paths {
		if !strings.HasPrefix(p, "GET ") {
			t.Errorf("the gate check wrote: %s", p)
		}
	}
}

// sameBinding, the one comparison offer, claim and the gate check make: the
// same kind, URL and access, and no binding is never the same.
func TestSameBinding(t *testing.T) {
	r := &store.GrantRepository{Kind: "gitea", URL: "https://git.example.test/crew/app.git", Access: "write"}
	if !sameBinding(r, "gitea", r.URL, "write") {
		t.Fatal("the same binding")
	}
	for _, c := range [][3]string{{"github", r.URL, "write"}, {"gitea", r.URL + "/", "write"}, {"gitea", r.URL, "read"}, {"Gitea", r.URL, "write"}} {
		if sameBinding(r, c[0], c[1], c[2]) {
			t.Errorf("%v reads as the same binding", c)
		}
	}
	if sameBinding(nil, "", "", "") {
		t.Error("no binding reads as the same")
	}
}
