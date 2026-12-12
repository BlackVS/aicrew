package server

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/BlackVS/aicrew/internal/hubteams"
	"github.com/BlackVS/aicrew/internal/opapi"
)

// A per-task review read whose entry names its attempt as an explicit null
// is malformed: through the status route, the attempt's internal review is
// unknown, where the same entry without the field counts the reviewer's
// READY (task 01a2694d-2df0, part 1).
func TestTeamStateNullAttemptID(t *testing.T) {
	const pull, head = "https://git.example.test/crew/project-example/pulls/7", "0123456789abcdef0123456789abcdef01234567"
	for name, c := range map[string]struct {
		attempt       any
		omit          bool
		repeat        bool
		state, reason string
	}{
		"attempt_id omitted":          {omit: true, state: "ready"},
		"attempt_id an explicit null": {attempt: nil, state: opapi.ReviewUnknown, reason: "hub_unavailable:shape"},
		// A null hidden by a later attempt_id naming this attempt: the
		// repeated key refuses the read.
		"attempt_id null, then this attempt": {omit: true, repeat: true, state: opapi.ReviewUnknown, reason: "hub_unavailable:shape"},
	} {
		t.Run(name, func(t *testing.T) {
			var attempt atomic.Value
			attempt.Store("")
			hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// .../review-reads/{team}/tasks/{project}/{task}
				parts := strings.Split(r.URL.Path, "/")
				n := len(parts)
				record := map[string]any{"pull_request": pull, "subject": map[string]any{"kind": "head", "value": head},
					"verdict": "READY_FOR_HUMAN_MERGE", "level": "high", "owner_risk": nil, "body": "review"}
				if !c.omit {
					record["attempt_id"] = c.attempt
				}
				raw, _ := json.Marshal(map[string]any{"service_id": coordService, "team_id": parts[n-4],
					"project": parts[n-2], "task_id": parts[n-1], "reviews": []any{map[string]any{
						"id": "01a2694d-0000-7000-8000-000000000001", "task_id": parts[n-1], "task_sequence": 1, "sequence": 1,
						"writer":  map[string]any{"kind": "user", "user_id": "user-indep", "token_id": "token-indep", "name": "indep"},
						"team":    map[string]any{"service_id": coordService, "team_id": parts[n-4]},
						"context": map[string]any{"mode": "team", "role": "independent"},
						"at":      "2026-12-12T08:00:00Z", "changed": nil, "record": record,
						"project": parts[n-2], "writer_roles": []string{"reviewer"}}}})
				if c.repeat {
					raw = []byte(strings.Replace(string(raw), `"body":`,
						`"attempt_id":null,"attempt_id":"`+attempt.Load().(string)+`","body":`, 1))
				}
				w.Write(raw)
			}))
			t.Cleanup(hub.Close)
			sum := sha256.Sum256(hub.Certificate().RawSubjectPublicKeyInfo)
			tok := filepath.Join(t.TempDir(), "review.token")
			writePrivate(t, tok, "aimem_peer_"+strings.Repeat("a", 64))
			client, err := hubteams.New(hubteams.Config{BaseURL: hub.URL, ServiceID: coordService, TLSMode: "spki_sha256",
				TLSValue: "sha256-" + base64.StdEncoding.EncodeToString(sum[:]), ReviewTokenFile: tok})
			if err != nil {
				t.Fatal(err)
			}
			e := setupCoordination(t)
			id := e.runningOffer(t)
			attempt.Store(id)
			obs := map[string]any{"host": "git.example.test", "repository": "crew/project-example", "number": 7,
				"url": pull, "state": "open", "head": "work/task-1", "head_commit": head, "labels": []string{},
				"checks": "pending", "comments": 0}
			if got := e.call(t, e.worker.token, PullsPath, "", obs); got.status != http.StatusOK {
				t.Fatalf("the pull request: %d %s", got.status, got.raw)
			}
			e.hub.mu.Lock()
			e.hub.reviewClient = client
			e.hub.mu.Unlock()
			var list []opapi.TeamState
			got := e.adminCall(t, http.MethodGet, opapi.TeamStatesPath, e.opToken, nil, nil, &list)
			if got.status != http.StatusOK || len(list) != 1 {
				t.Fatalf("team states: %d %s", got.status, got.raw)
			}
			for _, m := range list[0].Members {
				if m.AgentID != e.worker.agent.ID {
					continue
				}
				if a := m.OpenAttempt; a == nil || a.ID != id || a.InternalReview == nil ||
					a.InternalReview.State != c.state || a.InternalReview.Reason != c.reason {
					t.Fatalf("the worker's attempt: %s", got.raw)
				}
				return
			}
			t.Fatalf("no worker: %s", got.raw)
		})
	}
}
