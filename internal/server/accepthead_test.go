package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/forgeident"
	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

// anyHead is a full commit SHA for the route tests whose hub has no forge
// identity set: the accept is recorded with no head checked.
const anyHead = "5555555555555555555555555555555555555555"

// otherHead is a head the coordinator did not review.
const otherHead = "6666666666666666666666666666666666666666"

// acceptEnv is a running attempt with a submitted result, its pull request
// 7 observed (when pull) and the hub's forge identity for the project set
// (when identity), served by a fake Gitea.
type acceptEnv struct {
	*coordEnv
	f   *gateForge
	id  string
	seq int64
}

func newAcceptEnv(t *testing.T, pull, identity bool) acceptEnv {
	t.Helper()
	f := &gateForge{}
	fs := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(fs.Close)
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, fs.Listener.Addr().String())
	}
	client := &forge.Client{HTTP: &http.Client{Transport: &http.Transport{DialContext: dial,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}}
	e := setupCoordinationWith(t, true, WithGateForge(client))
	ctx := context.Background()
	id := e.runningOffer(t)
	if pull {
		if _, err := e.store.ObservePullWithToken(ctx, e.worker.token, store.PullObservation{Host: "git.example.test",
			Repository: "crew/project-example", Number: 7, URL: "https://git.example.test/crew/project-example/pulls/7",
			State: "open", Head: "work/task-1", HeadCommit: strings.Repeat("4", 40), Checks: forge.ChecksNone, Baseline: true}); err != nil {
			t.Fatal(err)
		}
	}
	seq := e.submit(t, id, "submit-1")
	if identity {
		e.setIdentity(t, "gitea", "git.example.test")
	}
	return acceptEnv{coordEnv: e, f: f, id: id, seq: seq}
}

func (e *coordEnv) setIdentity(t *testing.T, kind, host string) {
	t.Helper()
	if _, err := e.srv.ForgeIdentities().Set(context.Background(), e.op, "set-"+kind+"-"+host, forgeident.SetInput{
		ProjectID: "project-example", Forge: kind, Host: host, Kind: store.IdentityToken, Account: "crew-hub",
		Secret: []byte("hub-token-0001")}); err != nil {
		t.Fatal(err)
	}
}

// review calls the review route as token with body.
func (e acceptEnv) review(t *testing.T, token, key string, body map[string]any) reply {
	t.Helper()
	if _, ok := body["result_seq"]; !ok {
		body["result_seq"] = e.seq
	}
	return e.call(t, token, AttemptsPath+"/"+e.id+"/review", key, body)
}

// pullReads counts the hub's reads of pull request 7.
func (e acceptEnv) pullReads() int {
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	n := 0
	for _, p := range e.f.paths {
		if strings.HasSuffix(p, "/pulls/7") {
			n++
		}
	}
	return n
}

// stored is the attempt's phase and accepted head in the store.
func (e acceptEnv) stored(t *testing.T) (store.AttemptPhase, string) {
	t.Helper()
	a, err := e.store.GetAttempt(context.Background(), e.id)
	if err != nil {
		t.Fatal(err)
	}
	return a.Phase, a.AcceptedHead
}

// refused checks a refusal's status, code and exact sentence, and that
// nothing was recorded.
func (e acceptEnv) refused(t *testing.T, got reply, status int, code, message string) {
	t.Helper()
	var env struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(got.raw), &env); err != nil || got.status != status || env.Code != code || env.Message != message {
		t.Fatalf("got %d %s\n want %d %s %q", got.status, got.raw, status, code, message)
	}
	if phase, head := e.stored(t); phase != store.PhaseSubmitted || head != "" {
		t.Fatalf("recorded: %s %q", phase, head)
	}
}

// The head argument's states that are refused before any read, in every
// column of the forge read: no forge identity, an identity set, and no
// pull request recorded.
func TestAcceptHeadShapeFirst(t *testing.T) {
	cols := map[string][2]bool{"no identity set": {true, false}, "identity set": {true, true}, "no pull request": {false, true}}
	rows := map[string]struct {
		body map[string]any
		text string
	}{
		"absent":        {map[string]any{"decision": "accept"}, acceptNoHead},
		"empty":         {map[string]any{"decision": "accept", "head": ""}, acceptNoHead},
		"abbreviated":   {map[string]any{"decision": "accept", "head": gateHead[:7]}, acceptHeadShape},
		"39 digits":     {map[string]any{"decision": "accept", "head": gateHead[:39]}, acceptHeadShape},
		"41 digits":     {map[string]any{"decision": "accept", "head": gateHead + "3"}, acceptHeadShape},
		"63 digits":     {map[string]any{"decision": "accept", "head": strings.Repeat("3", 63)}, acceptHeadShape},
		"65 digits":     {map[string]any{"decision": "accept", "head": strings.Repeat("3", 65)}, acceptHeadShape},
		"upper case":    {map[string]any{"decision": "accept", "head": strings.ToUpper(strings.Repeat("ab", 20))}, acceptHeadShape},
		"spaces":        {map[string]any{"decision": "accept", "head": " " + gateHead}, acceptHeadShape},
		"not hex":       {map[string]any{"decision": "accept", "head": strings.Repeat("g", 40)}, acceptHeadShape},
		"a rework head": {map[string]any{"decision": "rework", "head": gateHead}, reworkNamesHead},
	}
	for cn, c := range cols {
		t.Run(cn, func(t *testing.T) {
			e := newAcceptEnv(t, c[0], c[1])
			for rn, r := range rows {
				t.Run(rn, func(t *testing.T) {
					e.refused(t, e.review(t, e.lead.token, "k-"+strings.ReplaceAll(rn, " ", "-"), r.body), http.StatusBadRequest, "invalid_request", r.text)
					if n := e.pullReads(); n != 0 {
						t.Fatalf("%d forge reads for a malformed head", n)
					}
				})
			}
		})
	}
}

// A full SHA by the forge read: equal, another head, refused or no
// answer, no pull request recorded, merged, closed, no full head.
func TestAcceptHeadByTheForgeRead(t *testing.T) {
	accept := map[string]any{"decision": "accept", "head": gateHead}
	t.Run("equal: recorded", func(t *testing.T) {
		e := newAcceptEnv(t, true, true)
		got := e.review(t, e.lead.token, "k", accept)
		var v attemptView
		if err := json.Unmarshal([]byte(got.raw), &v); err != nil || got.status != http.StatusOK || v.AcceptedHead != gateHead || v.Note != "" {
			t.Fatalf("accept: %d %s", got.status, got.raw)
		}
		if phase, head := e.stored(t); phase != store.PhaseAccepted || head != gateHead {
			t.Fatalf("stored: %s %q", phase, head)
		}
	})
	t.Run("another head", func(t *testing.T) {
		e := newAcceptEnv(t, true, true)
		e.f.pull(otherHead, "", 0)
		e.refused(t, e.review(t, e.lead.token, "k", accept), http.StatusConflict, "accept_refused",
			fmt.Sprintf(acceptMoved, 7, otherHead, gateHead))
	})
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(fmt.Sprintf("the forge answers %d", status), func(t *testing.T) {
			e := newAcceptEnv(t, true, true)
			e.f.pull("", "", status)
			e.refused(t, e.review(t, e.lead.token, "k", accept), http.StatusServiceUnavailable, "forge_unavailable",
				fmt.Sprintf(acceptUnread, 7))
		})
	}
	t.Run("the forge does not answer", func(t *testing.T) {
		e := newAcceptEnv(t, true, true)
		e.setIdentityHostUnreachable(t)
		e.refused(t, e.review(t, e.lead.token, "k", accept), http.StatusServiceUnavailable, "forge_unavailable",
			fmt.Sprintf(acceptUnread, 7))
	})
	t.Run("no pull request recorded", func(t *testing.T) {
		e := newAcceptEnv(t, false, true)
		e.refused(t, e.review(t, e.lead.token, "k", accept), http.StatusConflict, "accept_refused",
			fmt.Sprintf(acceptNoPull, e.id))
		if n := e.pullReads(); n != 0 {
			t.Fatalf("%d forge reads with no pull request", n)
		}
	})
	t.Run("merged at the head: recorded", func(t *testing.T) {
		e := newAcceptEnv(t, true, true)
		e.f.pull("", "merged", 0)
		if got := e.review(t, e.lead.token, "k", accept); got.status != http.StatusOK {
			t.Fatalf("accept: %d %s", got.status, got.raw)
		}
		if phase, head := e.stored(t); phase != store.PhaseAccepted || head != gateHead {
			t.Fatalf("stored: %s %q", phase, head)
		}
	})
	t.Run("merged at another head", func(t *testing.T) {
		e := newAcceptEnv(t, true, true)
		e.f.pull(otherHead, "merged", 0)
		e.refused(t, e.review(t, e.lead.token, "k", accept), http.StatusConflict, "accept_refused",
			fmt.Sprintf(acceptMoved, 7, otherHead, gateHead))
	})
	t.Run("closed", func(t *testing.T) {
		e := newAcceptEnv(t, true, true)
		e.f.pull("", "closed", 0)
		e.refused(t, e.review(t, e.lead.token, "k", accept), http.StatusConflict, "accept_refused", fmt.Sprintf(acceptClosed, 7))
	})
	t.Run("no full head from the forge", func(t *testing.T) {
		e := newAcceptEnv(t, true, true)
		e.f.pull("3333333", "", 0)
		e.refused(t, e.review(t, e.lead.token, "k", accept), http.StatusServiceUnavailable, "forge_unavailable",
			fmt.Sprintf(acceptNoFullHead, 7))
	})
	t.Run("an identity that cannot be used", func(t *testing.T) {
		e := newAcceptEnv(t, true, false)
		e.setIdentity(t, "gitea", "other.example.test")
		e.refused(t, e.review(t, e.lead.token, "k", accept), http.StatusServiceUnavailable, "forge_unavailable",
			fmt.Sprintf(acceptIDUnusable, "project-example"))
	})
	t.Run("an identity of another forge kind", func(t *testing.T) {
		e := newAcceptEnv(t, true, false)
		e.setIdentity(t, "github", "git.example.test")
		e.refused(t, e.review(t, e.lead.token, "k", accept), http.StatusServiceUnavailable, "forge_unavailable",
			fmt.Sprintf(acceptIDUnusable, "project-example"))
	})
	t.Run("not the coordinator: no forge read", func(t *testing.T) {
		e := newAcceptEnv(t, true, true)
		got := e.review(t, e.worker.token, "k", accept)
		if got.status != http.StatusForbidden || !strings.Contains(got.raw, `"attempt_forbidden"`) {
			t.Fatalf("the worker: %d %s", got.status, got.raw)
		}
		if n := e.pullReads(); n != 0 {
			t.Fatalf("%d forge reads for the worker", n)
		}
	})
}

// setIdentityHostUnreachable points the fake forge's pull request at a
// connection that is closed at once: the forge gives no answer.
func (e acceptEnv) setIdentityHostUnreachable(t *testing.T) {
	t.Helper()
	e.f.pull("", "", -1)
}

// The column "no identity set": the shape is still checked first (above);
// a full SHA is recorded as no head, the answer says why, and G2 answers
// person for it.
func TestAcceptWithNoIdentitySet(t *testing.T) {
	e := newAcceptEnv(t, true, false)
	got := e.review(t, e.lead.token, "k", map[string]any{"decision": "accept", "head": gateHead})
	var v attemptView
	if err := json.Unmarshal([]byte(got.raw), &v); err != nil || got.status != http.StatusOK || v.AcceptedHead != "" ||
		v.Note != fmt.Sprintf(noteNoIdentity, "project-example") {
		t.Fatalf("accept: %d %s", got.status, got.raw)
	}
	if phase, head := e.stored(t); phase != store.PhaseAccepted || head != "" {
		t.Fatalf("stored: %s %q", phase, head)
	}
	if n := e.pullReads(); n != 0 {
		t.Fatalf("%d forge reads with no identity", n)
	}
	// With an identity set later, the gate check reads the forge and G2
	// answers person for the accept that names no head.
	e.setIdentity(t, "gitea", "git.example.test")
	e.wantG2(t, "person", "the accept of attempt "+e.id+" names no head the hub checked: it was recorded before "+
		"the hub read accepted heads, or without a forge identity for project project-example")
}

// wantG2 runs the gate check through its route and checks G2.
func (e acceptEnv) wantG2(t *testing.T, value, text string) {
	t.Helper()
	var a opapi.GateAnswer
	got := e.adminCall(t, http.MethodGet, opapi.GatePath, e.opToken, url.Values{"attempt": {e.id}}, nil, &a)
	if got.status != http.StatusOK {
		t.Fatalf("gate: %d %s", got.status, got.raw)
	}
	n := 0
	for _, g := range a.Gates {
		if g.Gate != "G2 accepted result" {
			continue
		}
		n++
		if g.Value != value || g.Text != text {
			t.Fatalf("G2: %s %s\n want %s %s", g.Value, g.Text, value, text)
		}
	}
	if n != 1 {
		t.Fatalf("G2 appears %d times, want once: %s", n, got.raw)
	}
}

// The window the threat model names: a head pushed between the route's
// forge read and the store step is recorded as accepted at the head the
// coordinator reviewed, never at the pushed one, and G2 fails at the next
// check. Then the coordinator re-accepts at the new head, which replaces
// it, and G2 passes.
func TestAcceptHeadPushedAfterTheRead(t *testing.T) {
	e := newAcceptEnv(t, true, true)
	// The worker pushes after the hub read pull request 7 and before the
	// store step: the hook runs once the fake answered with gateHead.
	e.f.mu.Lock()
	e.f.after = func() { e.f.pull(otherHead, "", 0) }
	e.f.mu.Unlock()
	if got := e.review(t, e.lead.token, "review-1", map[string]any{"decision": "accept", "head": gateHead}); got.status != http.StatusOK {
		t.Fatalf("accept: %d %s", got.status, got.raw)
	}
	if e.pullReads() != 1 {
		t.Fatalf("pull reads %d", e.pullReads())
	}
	if _, head := e.stored(t); head != gateHead {
		t.Fatalf("stored %q", head)
	}
	e.wantG2(t, "fail", "pull request 7 is at "+otherHead+", not at the head the coordinator accepted ("+gateHead+
		"): the coordinator reviews it again")

	// A replay of the recorded accept after the move answers the refusal;
	// the record stands.
	got := e.review(t, e.lead.token, "review-1", map[string]any{"decision": "accept", "head": gateHead})
	if got.status != http.StatusConflict || !strings.Contains(got.raw, fmt.Sprintf(acceptMoved, 7, otherHead, gateHead)) {
		t.Fatalf("replay: %d %s", got.status, got.raw)
	}
	if phase, head := e.stored(t); phase != store.PhaseAccepted || head != gateHead {
		t.Fatalf("stored after the replay: %s %q", phase, head)
	}

	// The re-accept at the new head, in phase accepted, replaces it.
	if got := e.review(t, e.lead.token, "review-2", map[string]any{"decision": "accept", "head": otherHead}); got.status != http.StatusOK {
		t.Fatalf("re-accept: %d %s", got.status, got.raw)
	}
	if _, head := e.stored(t); head != otherHead {
		t.Fatalf("stored %q", head)
	}
	e.wantG2(t, "pass", "accepted result 1 of attempt "+e.id+" at "+otherHead+`, pull request 7 on its branch "work/task-1"`)
}

// The worker's launcher reports another pull request for the attempt while
// the hub reads the first one: the store step finds the attempt's pull
// request changed and records nothing.
func TestAcceptPullChangedDuringTheRead(t *testing.T) {
	e := newAcceptEnv(t, true, true)
	e.f.mu.Lock()
	e.f.after = func() {
		if _, err := e.store.ObservePullWithToken(context.Background(), e.worker.token, store.PullObservation{
			Host: "git.example.test", Repository: "crew/project-example", Number: 8,
			URL: "https://git.example.test/crew/project-example/pulls/8", State: "open", Head: "work/task-1",
			HeadCommit: gateHead, Checks: forge.ChecksNone, Baseline: true}); err != nil {
			t.Error(err)
		}
	}
	e.f.mu.Unlock()
	e.refused(t, e.review(t, e.lead.token, "k", map[string]any{"decision": "accept", "head": gateHead}),
		http.StatusConflict, "accept_refused", acceptPullMoved)
}

// The server as aicrewd builds it, with no forge client given: the accept's
// read goes through forge.HubClient, and a forge host that does not answer
// is the 503 with nothing recorded.
func TestAcceptWithTheServiceForgeClient(t *testing.T) {
	e := setupCoordinationWith(t, true)
	ctx := context.Background()
	id := e.runningOffer(t)
	if _, err := e.store.ObservePullWithToken(ctx, e.worker.token, store.PullObservation{Host: "git.example.test",
		Repository: "crew/project-example", Number: 7, URL: "https://git.example.test/crew/project-example/pulls/7",
		State: "open", Head: "work/task-1", HeadCommit: gateHead, Checks: forge.ChecksNone, Baseline: true}); err != nil {
		t.Fatal(err)
	}
	seq := e.submit(t, id, "submit-1")
	e.setIdentity(t, "gitea", "git.example.test")
	a := acceptEnv{coordEnv: e, f: &gateForge{}, id: id, seq: seq}
	a.refused(t, a.review(t, e.lead.token, "k", map[string]any{"decision": "accept", "head": gateHead}),
		http.StatusServiceUnavailable, "forge_unavailable", fmt.Sprintf(acceptUnread, 7))
	if phase, head := a.stored(t); phase != store.PhaseSubmitted || head != "" {
		t.Fatalf("recorded: %s %q", phase, head)
	}
}
