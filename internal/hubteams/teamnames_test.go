package hubteams

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	nameTeam  = "01a28e94-0000-7000-8000-000000000001"
	nameAgent = "01a28e94-0000-7000-8000-000000000002"
	namePath  = "/v1/identity/peers/" + service + "/team-names/" + nameTeam + "/members/" + nameAgent
)

var nameReq = TeamNameRequest{RedemptionID: "01a0dbee-0000-7000-8000-00000000d001", Label: "builder", Client: "claude-code", Role: "worker"}

const nameAnswer = `{"name":"builder.crew","address":"hub:builder.crew","state":"active","origin_team":"` + nameTeam +
	`","origin_agent":"` + nameAgent + `","created":true}`

// An ensure is a PUT under this peer's path with the one peer credential,
// the version header and the four fields, and answers the hub's name.
func TestEnsureTeamName(t *testing.T) {
	var body map[string]string
	hb := newHub(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
		if r.Method != http.MethodPut || r.URL.EscapedPath() != namePath || r.Header.Get("Authorization") != "Bearer "+peerTok ||
			r.Header.Get(VersionHeader) != "1" || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "unexpected request", http.StatusTeapot)
			return
		}
		if err := json.Unmarshal(b, &body); err != nil {
			t.Errorf("body: %v", err)
		}
		w.Write([]byte(nameAnswer))
	})
	n, err := hb.peerClient(t).EnsureTeamName(context.Background(), nameTeam, nameAgent, nameReq)
	if err != nil {
		t.Fatal(err)
	}
	want := TeamName{Name: "builder.crew", Address: "hub:builder.crew", State: "active", OriginTeam: nameTeam, OriginAgent: nameAgent, Created: true}
	if n != want {
		t.Fatalf("name = %+v", n)
	}
	if len(body) != 4 || body["redemption_id"] != nameReq.RedemptionID || body["label"] != "builder" ||
		body["client"] != "claude-code" || body["role"] != "worker" {
		t.Fatalf("body = %v", body)
	}
}

// What is refused before any call: a binding of per-operation files, a team
// or agent ID or a sender the path cannot carry, an empty redemption.
func TestTeamNamesRefusedBeforeACall(t *testing.T) {
	hb := newHub(t, func(w http.ResponseWriter, r *http.Request, _ []byte) { w.Write([]byte(nameAnswer)) })
	ctx := context.Background()
	perOp := hb.client(t)
	if perOp.CanEnsureNames() {
		t.Fatal("a per-operation binding can ensure names")
	}
	_, err := perOp.EnsureTeamName(ctx, nameTeam, nameAgent, nameReq)
	var e *Error
	if Code(err) != CodeNoTeamNames || !errorAs(err, &e) ||
		e.Reason != "the hub binding has no credential that can carry team.names: move it to one peer credential (aicrew hub add)" {
		t.Fatalf("per-operation ensure: %v", err)
	}
	if _, err := perOp.DisableTeamName(ctx, nameTeam, nameAgent); Code(err) != CodeNoTeamNames {
		t.Fatalf("per-operation disable: %v", err)
	}
	if _, err := perOp.GiveTeamNameRight(ctx, nameTeam, nameAgent, "x.crew"); Code(err) != CodeNoTeamNames {
		t.Fatalf("per-operation give: %v", err)
	}
	if err := perOp.WithdrawTeamNameRight(ctx, nameTeam, nameAgent, "x.crew"); Code(err) != CodeNoTeamNames {
		t.Fatalf("per-operation withdraw: %v", err)
	}
	c := hb.peerClient(t)
	for name, call := range map[string]func() error{
		"empty team":  func() error { _, err := c.EnsureTeamName(ctx, "", nameAgent, nameReq); return err },
		"team with /": func() error { _, err := c.EnsureTeamName(ctx, "a/b", nameAgent, nameReq); return err },
		"empty agent": func() error { _, err := c.EnsureTeamName(ctx, nameTeam, "", nameReq); return err },
		"agent ..":    func() error { _, err := c.EnsureTeamName(ctx, nameTeam, "..", nameReq); return err },
		"empty redemption": func() error {
			r := nameReq
			r.RedemptionID = ""
			_, err := c.EnsureTeamName(ctx, nameTeam, nameAgent, r)
			return err
		},
		"empty sender":  func() error { _, err := c.GiveTeamNameRight(ctx, nameTeam, nameAgent, ""); return err },
		"sender with /": func() error { return c.WithdrawTeamNameRight(ctx, nameTeam, nameAgent, "a/b") },
	} {
		if err := call(); Code(err) != "invalid_request" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(hb.seen) != 0 {
		t.Fatalf("%d calls reached the hub", len(hb.seen))
	}
}

// A hub without the operation, and a credential whose list lacks it, are
// both "the hub registers no team names yet".
func TestTeamNamesUnsupported(t *testing.T) {
	cases := map[string]func(w http.ResponseWriter){
		// aimem 0.26.0 and 0.27.0, internal/server/server.go:833.
		"older hub, 403": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error":"peer credential is not authorized for this endpoint"}` + "\n"))
		},
		"404 without an envelope": func(w http.ResponseWriter) { http.NotFound(w, nil) },
		"not on the list":         func(w http.ResponseWriter) { refuse(w, http.StatusForbidden, "peer_forbidden") },
	}
	for name, h := range cases {
		hb := newHub(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) { h(w) })
		_, err := hb.peerClient(t).EnsureTeamName(context.Background(), nameTeam, nameAgent, nameReq)
		if Code(err) != CodeTeamNamesUnsupported {
			t.Errorf("%s: %v", name, err)
		}
		if name == "not on the list" && NotOnList(err) != "team.names is not on the list of the credential in peer_token_file" {
			t.Errorf("%s: the reason %q", name, NotOnList(err))
		}
	}
	// Another status without an envelope is no answer, not "unsupported".
	hb := newHub(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) { http.Error(w, "busy", http.StatusBadGateway) })
	if _, err := hb.peerClient(t).EnsureTeamName(context.Background(), nameTeam, nameAgent, nameReq); Code(err) != CodeUnavailable {
		t.Fatalf("502 without an envelope: %v", err)
	}
}

// Each of the hub's team.names codes keeps its code; the hub's message is
// kept only as one plain line within its bound.
func TestTeamNamesRefusals(t *testing.T) {
	for _, code := range []string{"redemption_unknown", "user_disabled", "owner_mismatch", "name_taken", "name_invalid",
		"name_disabled", "name_inactive", "name_not_found", "not_found", "profile_disabled", "peer_unauthenticated",
		"invalid_request", "rate_limited", "identity_unavailable"} {
		hb := newHub(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) { refuse(w, http.StatusConflict, code) })
		_, err := hb.peerClient(t).EnsureTeamName(context.Background(), nameTeam, nameAgent, nameReq)
		var e *Error
		if Code(err) != code || !errorAs(err, &e) || e.Message != "m" || e.Status != http.StatusConflict {
			t.Errorf("%s: %v", code, err)
		}
	}
	for name, msg := range map[string]string{
		"a line break":     "the hub name a.b is registered\nwith another origin",
		"a control":        "the hub name \x1b[31ma.b",
		"a line separator": "a\u2028b",
		"over the bound":   strings.Repeat("x", maxMessage+1),
	} {
		hb := newHub(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]string{"code": "name_taken", "message": msg})
		})
		_, err := hb.peerClient(t).EnsureTeamName(context.Background(), nameTeam, nameAgent, nameReq)
		var e *Error
		if Code(err) != "name_taken" || !errorAs(err, &e) || e.Message != "" {
			t.Errorf("%s: %v (message %q)", name, err, e.Message)
		}
	}
}

// An answer that is not the name, read by exact keys with every key
// present, is no answer: its outcome is unknown.
func TestTeamNameAnswers(t *testing.T) {
	for name, answer := range map[string]string{
		"a key missing":    `{"name":"a.b","address":"hub:a.b","state":"active","origin_team":"t","origin_agent":"a"}`,
		"an unknown key":   strings.TrimSuffix(nameAnswer, "}") + `,"owner":"u"}`,
		"a repeated key":   strings.TrimSuffix(nameAnswer, "}") + `,"name":"other.b"}`,
		"a key in capital": strings.Replace(nameAnswer, `"name"`, `"Name"`, 1),
		"trailing data":    nameAnswer + " {}",
		"an empty name":    strings.Replace(nameAnswer, `"name":"builder.crew"`, `"name":""`, 1),
		"a null created":   strings.Replace(nameAnswer, `"created":true`, `"created":null`, 1),
		"not an object":    `"builder.crew"`,
	} {
		hb := newHub(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) { w.Write([]byte(answer)) })
		_, err := hb.peerClient(t).EnsureTeamName(context.Background(), nameTeam, nameAgent, nameReq)
		var e *Error
		if Code(err) != CodeUnavailable || !errorAs(err, &e) || !e.Retryable {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// No answer is an unknown outcome, retryable: a closed hub, a hub that does
// not answer within the call's budget, the caller's cancellation.
func TestTeamNameNoAnswer(t *testing.T) {
	hb := newHub(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) {})
	c := hb.peerClient(t)
	hb.srv.Close()
	if _, err := c.EnsureTeamName(context.Background(), nameTeam, nameAgent, nameReq); Code(err) != CodeUnavailable {
		t.Fatalf("a closed hub: %v", err)
	}

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	slow := newHub(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	sc := slow.peerClient(t)
	sc.budget = time.Millisecond
	_, err := sc.EnsureTeamName(context.Background(), nameTeam, nameAgent, nameReq)
	var e *Error
	if Code(err) != CodeUnavailable || !errorAs(err, &e) || e.Reason != "timeout" || !e.Retryable {
		t.Fatalf("past the budget: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := slow.peerClient(t).EnsureTeamName(ctx, nameTeam, nameAgent, nameReq); !errorAs(err, &e) || e.Reason != "cancelled" {
		t.Fatalf("a cancelled call: %v", err)
	}
}

// Disable, give and withdraw: their methods, paths and answers.
func TestTeamNameDisableAndRights(t *testing.T) {
	type want struct{ method, path, answer string }
	routes := map[string]want{
		"disable":  {http.MethodPost, namePath + "/disable", strings.Replace(strings.Replace(nameAnswer, "active", "disabled", 1), "true", "false", 1)},
		"give":     {http.MethodPut, namePath + "/rights/hub:sender.crew", `{"name":"builder.crew","sender":"sender.crew","given_at":"2026-12-21T00:00:00Z"}`},
		"withdraw": {http.MethodDelete, namePath + "/rights/hub:sender.crew", `{"withdrawn":true}`},
	}
	for name, wt := range routes {
		hb := newHub(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
			if r.Method != wt.method || r.URL.EscapedPath() != wt.path || len(b) != 0 || r.Header.Get("Authorization") != "Bearer "+peerTok {
				http.Error(w, "unexpected request", http.StatusTeapot)
				return
			}
			w.Write([]byte(wt.answer))
		})
		c, ctx := hb.peerClient(t), context.Background()
		var err error
		switch name {
		case "disable":
			var n TeamName
			n, err = c.DisableTeamName(ctx, nameTeam, nameAgent)
			if err == nil && (n.State != "disabled" || n.Created) {
				t.Errorf("disable: %+v", n)
			}
		case "give":
			var r TeamNameRight
			r, err = c.GiveTeamNameRight(ctx, nameTeam, nameAgent, "hub:sender.crew")
			if err == nil && r != (TeamNameRight{Name: "builder.crew", Sender: "sender.crew", GivenAt: "2026-12-21T00:00:00Z"}) {
				t.Errorf("give: %+v", r)
			}
		case "withdraw":
			err = c.WithdrawTeamNameRight(ctx, nameTeam, nameAgent, "hub:sender.crew")
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, answer := range map[string]string{"withdrawn false": `{"withdrawn":false}`, "withdrawn missing": `{}`} {
		hb := newHub(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) { w.Write([]byte(answer)) })
		if err := hb.peerClient(t).WithdrawTeamNameRight(context.Background(), nameTeam, nameAgent, "x.crew"); Code(err) != CodeUnavailable {
			t.Errorf("%s: %v", name, err)
		}
	}
	hb := newHub(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		refuse(w, http.StatusConflict, "name_inactive")
	})
	if _, err := hb.peerClient(t).GiveTeamNameRight(context.Background(), nameTeam, nameAgent, "x.crew"); Code(err) != "name_inactive" {
		t.Fatalf("give to an inactive name: %v", err)
	}
}

// A time of more than an hour, or none, is no Retry-After, for an ensure as
// for a right.
func TestTeamNamesRetryAfter(t *testing.T) {
	for header, want := range map[string]time.Duration{"3600": time.Hour, "3601": 0, "0": 0, "": 0, "soon": 0} {
		hb := newHub(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.Header().Set("Retry-After", header)
			refuse(w, http.StatusTooManyRequests, "rate_limited")
		})
		c, ctx := hb.peerClient(t), context.Background()
		_, ensure := c.EnsureTeamName(ctx, nameTeam, nameAgent, nameReq)
		_, give := c.GiveTeamNameRight(ctx, nameTeam, nameAgent, "x.crew")
		for _, err := range []error{ensure, give, c.WithdrawTeamNameRight(ctx, nameTeam, nameAgent, "x.crew")} {
			var e *Error
			if Code(err) != "rate_limited" || !errorAs(err, &e) || e.RetryAfter != want {
				t.Errorf("Retry-After %q: %v", header, err)
			}
		}
	}
}
