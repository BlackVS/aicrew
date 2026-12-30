package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// askEnd asks for the end of the step begun under key.
func (e *coordEnv) askEnd(t *testing.T, token, key string) reply {
	t.Helper()
	return e.call(t, token, EndStepPath, key, nil)
}

// ends fails unless got is the answer state with exactly fields.
func ends(t *testing.T, got reply, state string, fields map[string]string) {
	t.Helper()
	if got.status != http.StatusOK || got.body["state"] != state || len(got.body) != 1+len(fields) {
		t.Fatalf("the end: %d %s, want %s with %v", got.status, got.raw, state, fields)
	}
	for k, v := range fields {
		if got.body[k] != v {
			t.Fatalf("the end's %s is %v, want %q: %s", k, got.body[k], v, got.raw)
		}
	}
}

// exec changes the store behind the service.
func (e *coordEnv) exec(t *testing.T, query string) {
	t.Helper()
	db, err := sql.Open("sqlite", e.storePath+"?_pragma=busy_timeout(60000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query); err != nil {
		t.Fatal(err)
	}
}

// The three answers through the route: the fields each has, a closed key's
// refusal of the begin, and the key in no answer and no log line.
func TestEndStepRoute(t *testing.T) {
	e := setupCoordination(t)
	const key, unused = "step-0123456789abcdef", "step-fedcba9876543210"
	ends(t, e.askEnd(t, e.indep.token, unused), "not_begun", nil)
	ends(t, e.askEnd(t, e.indep.token, unused), "not_begun", nil)
	closed := e.call(t, e.indep.token, ClaimPath, unused, e.claimBody("task-1"))
	refused(t, closed, http.StatusConflict, "key_closed")
	if next, _ := closed.body["next_action"].(string); closed.body["retryable"] != false || !strings.Contains(next, "new Idempotency-Key") {
		t.Fatalf("a closed key's refusal: %s", closed.raw)
	}

	got := e.call(t, e.indep.token, ClaimPath, key, e.claimBody("task-1"))
	st, id := stepOf(t, got), attemptOf(t, got)
	step := map[string]string{"attempt_id": id, "request_key": st.RequestKey, "operation": "claim"}
	pend := e.askEnd(t, e.indep.token, key)
	ends(t, pend, "pending", step)
	if code := e.aimem.send(t, e.task("task-1"), st); code != "" {
		t.Fatalf("aimem refused the claim after the question: %s", code)
	}
	settled(t, e.settleAs(t, e.indep, id, st, "unknown", ""), "committed", "running")
	step["outcome"] = "committed"
	done := e.askEnd(t, e.indep.token, key)
	ends(t, done, "settled", step)
	for _, text := range []string{closed.raw, pend.raw, done.raw, e.logs.String()} {
		if strings.Contains(text, key) || strings.Contains(text, unused) {
			t.Fatalf("a begin's key is repeated: %s", text)
		}
	}
	if !strings.Contains(e.logs.String(), "POST "+EndStepPath) && !strings.Contains(e.logs.String(), "POST "+ClaimPath) {
		t.Fatal("the log names no route")
	}
}

// A settled offer whose worker is paused says so, as its settle would.
func TestEndStepSaysThatTheWorkerIsPaused(t *testing.T) {
	e := setupCoordination(t)
	id, st := e.begun(t)
	settled(t, e.settleAs(t, e.lead, id, st, "committed", ""), "committed", "offered")
	saysPaused(t, e.askEnd(t, e.lead.token, "offer-1"), "")
	e.setPause(t, "p-member", e.worker.agent.ID, true)
	saysPaused(t, e.askEnd(t, e.lead.token, "offer-1"), "member")
}

// What the request may look like. A refused one closes nothing: the key
// begins afterwards.
func TestEndStepShape(t *testing.T) {
	e := setupCoordination(t)
	send := func(method, path, contentType, body string, keys ...string) reply {
		t.Helper()
		req, err := http.NewRequest(method, e.url(path), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+e.indep.token)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if keys != nil {
			req.Header["Idempotency-Key"] = keys
		}
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		out := reply{status: resp.StatusCode, header: resp.Header, raw: string(raw)}
		_ = json.Unmarshal(raw, &out.body)
		return out
	}
	const asJSON = "application/json"
	for name, keys := range map[string][]string{"absent": nil, "empty": {""}, "twice": {"k-1", "k-1"}, "with a space": {"k 1"},
		"not ASCII": {"k-\u00e9"}, "too long": {strings.Repeat("k", 129)}} {
		if got := send(http.MethodPost, EndStepPath, "", "", keys...); got.status != http.StatusBadRequest || got.body["code"] != "invalid_request" {
			t.Errorf("the key %s: %d %s", name, got.status, got.raw)
		}
	}
	for name, b := range map[string][2]string{"a field": {asJSON, `{"key":"k-1"}`}, "null": {asJSON, "null"}, "an array": {asJSON, "[]"},
		"no JSON": {asJSON, "{"}, "another content type": {"text/plain", "{}"}, "no content type": {"", "{}"}} {
		if got := send(http.MethodPost, EndStepPath, b[0], b[1], "k-1"); got.status != http.StatusBadRequest || got.body["code"] != "invalid_request" {
			t.Errorf("the body %s: %d %s", name, got.status, got.raw)
		}
	}
	refused(t, send(http.MethodGet, EndStepPath, "", "", "k-1"), http.StatusMethodNotAllowed, "method_not_allowed")
	status, raw := e.head(t, fmt.Sprintf("POST %s HTTP/1.1\r\nHost: x\r\nContent-Length: %d\r\n\r\n", EndStepPath, MaxBodyBytes+1))
	big := reply{status: status, raw: string(raw)}
	_ = json.Unmarshal(raw, &big.body)
	refused(t, big, http.StatusRequestEntityTooLarge, "request_too_large")
	stepOf(t, e.call(t, e.indep.token, ClaimPath, "k-1", e.claimBody("task-1")))
	for name, got := range map[string]reply{"no body": send(http.MethodPost, EndStepPath, "", "", "k-2"),
		"an empty object": send(http.MethodPost, EndStepPath, asJSON, "{}", "k-2"),
		"a query":         send(http.MethodPost, EndStepPath+"?key=k-1", "", "", "k-2"),
		"the longest key": send(http.MethodPost, EndStepPath, "", "", strings.Repeat("k", 128))} {
		if got.status != http.StatusOK || got.body["state"] != "not_begun" {
			t.Errorf("%s: %d %s", name, got.status, got.raw)
		}
	}
}

// A token that stands for no live session asks nothing and closes nothing.
func TestEndStepToken(t *testing.T) {
	e := setupCoordination(t)
	dead := func(what, token string) {
		t.Helper()
		if got := e.askEnd(t, token, "k-1"); got.status != http.StatusUnauthorized || got.body["code"] != "invalid_token" {
			t.Fatalf("%s: %d %s", what, got.status, got.raw)
		}
	}
	dead("no token", "")
	dead("a malformed token", "nothing")
	dead("an unknown token", "ast1_"+strings.Repeat("A", 43))
	old := e.indep.token
	e.indep.token = e.resume(t, e.indep)
	dead("the token before a resume", old)
	stepOf(t, e.call(t, e.indep.token, ClaimPath, "k-1", e.claimBody("task-1")))
	ends(t, e.askEnd(t, e.worker.token, "k-2"), "not_begun", nil)
	if _, err := e.store.StopSession(context.Background(), e.op, "stop-worker", e.worker.sess.ID); err != nil {
		t.Fatal(err)
	}
	dead("a stopped session, asking about its closed key", e.worker.token)
	e.exec(t, `UPDATE session_tokens SET expires_at = '`+time.Now().Add(-time.Hour).UTC().Format("2006-01-02T15:04:05.000000000Z")+`'`)
	dead("an expired token", e.indep.token)
}

// A control character in the key, which Go's HTTP client does not send, is
// written to the connection as it is: the request is refused and closes no
// key. The same bytes with a plain key are answered.
func TestEndStepControlCharacterInTheKey(t *testing.T) {
	e := setupCoordination(t)
	db, err := sql.Open("sqlite", e.storePath+"?_pragma=busy_timeout(60000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	written := func() (n int) {
		t.Helper()
		if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM receipts) + (SELECT COUNT(*) FROM audit)`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ask := func(key string) (int, string) {
		t.Helper()
		status, raw := e.head(t, fmt.Sprintf("POST %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nIdempotency-Key: %s\r\nContent-Length: 0\r\n\r\n",
			EndStepPath, e.indep.token, key))
		return status, string(raw)
	}
	before := written()
	status, raw := ask("a\x01b")
	by := "net/http, before the route"
	if strings.Contains(raw, `"invalid_request"`) {
		by = "the route's key check"
	}
	t.Logf("refused by %s: %d %q", by, status, raw)
	if after := written(); status != http.StatusBadRequest || after != before {
		t.Fatalf("a control character in the key: %d %q, %d rows written", status, raw, after-before)
	}
	if status, raw := ask("a-b"); status != http.StatusOK || !strings.Contains(raw, `"not_begun"`) || written() != before+2 {
		t.Fatalf("the same request with a plain key: %d %q, %d rows written", status, raw, written()-before)
	}
}

// A store that cannot answer is said so, as retryable, wherever it fails;
// nothing is closed, and the begin commits afterwards.
func TestEndStepStoreFails(t *testing.T) {
	for name, c := range map[string]struct{ broken, repaired string }{
		"at the receipts":   {`ALTER TABLE receipts RENAME TO receipts_away`, `ALTER TABLE receipts_away RENAME TO receipts`},
		"at the audit":      {`CREATE TRIGGER full BEFORE INSERT ON audit BEGIN SELECT RAISE(ABORT, 'disk full'); END`, `DROP TRIGGER full`},
		"at the closed key": {`CREATE TRIGGER full BEFORE INSERT ON receipts BEGIN SELECT RAISE(ABORT, 'disk full'); END`, `DROP TRIGGER full`},
	} {
		t.Run(name, func(t *testing.T) {
			e := setupCoordination(t)
			e.exec(t, c.broken)
			got := e.askEnd(t, e.indep.token, "k-1")
			refused(t, got, http.StatusServiceUnavailable, "identity_unavailable")
			if got.body["retryable"] != true {
				t.Fatalf("the refusal is not retryable: %s", got.raw)
			}
			e.exec(t, c.repaired)
			stepOf(t, e.call(t, e.indep.token, ClaimPath, "k-1", e.claimBody("task-1")))
		})
	}
	t.Run("at the step's outcome", func(t *testing.T) {
		e := setupCoordination(t)
		id, st := e.offerAndSettle(t, "k-1", "task-1", time.Now().Add(time.Hour))
		e.exec(t, `ALTER TABLE attempt_steps RENAME TO attempt_steps_away`)
		refused(t, e.askEnd(t, e.lead.token, "k-1"), http.StatusServiceUnavailable, "identity_unavailable")
		e.exec(t, `ALTER TABLE attempt_steps_away RENAME TO attempt_steps`)
		ends(t, e.askEnd(t, e.lead.token, "k-1"), "settled", map[string]string{"attempt_id": id, "request_key": st.RequestKey,
			"operation": "claim", "outcome": "committed"})
		e.exec(t, `DELETE FROM attempt_steps`)
		refused(t, e.askEnd(t, e.lead.token, "k-1"), http.StatusNotFound, "step_unknown")
	})
}
