package hubteams

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const (
	reviewTask    = "01a268a3-300f-7000-a8ba-73204a8ef072"
	reviewProject = "pilot"
)

// reviewEntry is one entry as aimem v0.21.0 answers it (the shape observed
// on a disposable hub, probe R1 of task 01a2607b-34e1).
func reviewEntry(seq int, edit func(map[string]any)) map[string]any {
	e := map[string]any{
		"id": "01a268a3-30e7-7000-bb44-112d06816" + string(rune('0'+seq)) + "da", "task_id": reviewTask,
		"task_sequence": seq, "sequence": seq,
		"writer":  map[string]any{"kind": "user", "user_id": "u-1", "token_id": "t-1", "name": "e2e-indep"},
		"team":    map[string]any{"service_id": service, "team_id": teamID},
		"context": map[string]any{"mode": "team", "role": "independent"},
		"at":      "2026-12-12T05:04:15Z", "changed": nil,
		"record": map[string]any{"pull_request": "https://git.example.test/e2e/repo/pulls/1",
			"subject": map[string]any{"kind": "head", "value": strings.Repeat("ab", 20)},
			"verdict": "READY_FOR_HUMAN_MERGE", "level": "high", "owner_risk": nil, "body": "probe review"},
		"project": reviewProject, "writer_roles": []string{"reviewer"},
	}
	if edit != nil {
		edit(e)
	}
	return e
}

func reviewHub(t *testing.T, answer func() any) *hub {
	return newHub(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/identity/peers/"+service+"/review-reads/"+teamID+"/tasks/"+reviewProject+"/"+reviewTask ||
			r.Header.Get("Authorization") != "Bearer "+reviewTok || r.Header.Get(VersionHeader) != "1" {
			refuse(w, http.StatusForbidden, "peer_forbidden")
			return
		}
		json.NewEncoder(w).Encode(answer())
	})
}

func readAnswer(entries ...map[string]any) map[string]any {
	if entries == nil {
		entries = []map[string]any{}
	}
	return map[string]any{"service_id": service, "team_id": teamID, "project": reviewProject, "task_id": reviewTask, "reviews": entries}
}

// ReadTaskReviews sends review.read's credential and the version header
// under the team's per-task path, and returns every entry with its roles
// and changed mark.
func TestReadTaskReviews(t *testing.T) {
	h := reviewHub(t, func() any {
		return readAnswer(reviewEntry(1, nil), reviewEntry(2, func(e map[string]any) {
			e["changed"] = map[string]any{"form": "edited", "by": "admin", "at": "2026-12-12T05:04:15Z"}
			e["writer_roles"] = []string{}
		}))
	})
	got, err := h.client(t).ReadTaskReviews(context.Background(), teamID, reviewProject, reviewTask)
	if err != nil {
		t.Fatal(err)
	}
	// changed and owner_risk sent as null, and attempt_id absent (aimem
	// omits it when the record names no attempt), read as valid.
	if got.Reviews[0].Record.OwnerRisk != nil || got.Reviews[0].Record.AttemptID != "" {
		t.Fatalf("null owner_risk or absent attempt_id: %+v", got.Reviews[0].Record)
	}
	// An attempt_id sent as a string is kept.
	hs := reviewHub(t, func() any {
		return readAnswer(reviewEntry(1, func(e map[string]any) { e["record"].(map[string]any)["attempt_id"] = "att-1" }))
	})
	if gs, err := hs.client(t).ReadTaskReviews(context.Background(), teamID, reviewProject, reviewTask); err != nil || gs.Reviews[0].Record.AttemptID != "att-1" {
		t.Fatalf("a string attempt_id: %v %+v", err, gs)
	}
	if len(got.Reviews) != 2 || got.Reviews[0].IsChanged() || !got.Reviews[1].IsChanged() ||
		len(got.Reviews[0].WriterRoles) != 1 || got.Reviews[1].WriterRoles == nil || got.Reviews[0].Writer.UserID != "u-1" ||
		got.Reviews[0].Record.Subject.Value != strings.Repeat("ab", 20) {
		t.Fatalf("%+v", got)
	}
}

// Any entry in a form aicrewd does not know refuses the whole read: an
// entry is never skipped.
func TestReadTaskReviewsUnknownForm(t *testing.T) {
	cases := map[string]func(map[string]any){
		"an unknown field":        func(e map[string]any) { e["superseded"] = true },
		"an unknown record field": func(e map[string]any) { e["record"].(map[string]any)["weight"] = 2 },
		"an unknown verdict":      func(e map[string]any) { e["record"].(map[string]any)["verdict"] = "LGTM" },
		"an unknown level":        func(e map[string]any) { e["record"].(map[string]any)["level"] = "huge" },
		"an unknown subject kind": func(e map[string]any) {
			e["record"].(map[string]any)["subject"] = map[string]any{"kind": "artifact", "value": "x"}
		},
		"an abbreviated head": func(e map[string]any) {
			e["record"].(map[string]any)["subject"] = map[string]any{"kind": "head", "value": "abababab"}
		},
		"no pull request":                  func(e map[string]any) { delete(e["record"].(map[string]any), "pull_request") },
		"an unknown role":                  func(e map[string]any) { e["writer_roles"] = []string{"owner"} },
		"no writer_roles":                  func(e map[string]any) { delete(e, "writer_roles") },
		"a user without an id":             func(e map[string]any) { e["writer"].(map[string]any)["user_id"] = "" },
		"an unknown mode":                  func(e map[string]any) { e["context"] = map[string]any{"mode": "robot"} },
		"another task":                     func(e map[string]any) { e["task_id"] = "other" },
		"a changed mark that is no object": func(e map[string]any) { e["changed"] = "yes" },
		// Every field aimem v0.21.0 always sends, absent (the architect's
		// list for row B): absence is refused, never read as a zero value.
		"no changed":        func(e map[string]any) { delete(e, "changed") },
		"no owner_risk":     func(e map[string]any) { delete(e["record"].(map[string]any), "owner_risk") },
		"no writer":         func(e map[string]any) { delete(e, "writer") },
		"no writer kind":    func(e map[string]any) { delete(e["writer"].(map[string]any), "kind") },
		"no user_id":        func(e map[string]any) { delete(e["writer"].(map[string]any), "user_id") },
		"no team":           func(e map[string]any) { delete(e, "team") },
		"no team_id":        func(e map[string]any) { delete(e["team"].(map[string]any), "team_id") },
		"no subject":        func(e map[string]any) { delete(e["record"].(map[string]any), "subject") },
		"no verdict":        func(e map[string]any) { delete(e["record"].(map[string]any), "verdict") },
		"no record":         func(e map[string]any) { delete(e, "record") },
		"no task_sequence":  func(e map[string]any) { delete(e, "task_sequence") },
		"null writer_roles": func(e map[string]any) { e["writer_roles"] = nil },
		// attempt_id: aimem omits it or sends a string; an explicit null
		// would read as no attempt.
		"a null attempt_id": func(e map[string]any) { e["record"].(map[string]any)["attempt_id"] = nil },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			h := reviewHub(t, func() any { return readAnswer(reviewEntry(1, nil), reviewEntry(2, edit)) })
			_, err := h.client(t).ReadTaskReviews(context.Background(), teamID, reviewProject, reviewTask)
			if Code(err) != CodeUnavailable {
				t.Fatalf("got %v", err)
			}
		})
	}
	for name, answer := range map[string]map[string]any{
		"another team":    func() map[string]any { a := readAnswer(); a["team_id"] = "other"; return a }(),
		"no reviews":      func() map[string]any { a := readAnswer(); delete(a, "reviews"); return a }(),
		"out of order":    readAnswer(reviewEntry(2, nil), reviewEntry(1, nil)),
		"another service": func() map[string]any { a := readAnswer(); a["service_id"] = "other"; return a }(),
	} {
		t.Run(name, func(t *testing.T) {
			h := reviewHub(t, func() any { return answer })
			if _, err := h.client(t).ReadTaskReviews(context.Background(), teamID, reviewProject, reviewTask); Code(err) != CodeUnavailable {
				t.Fatalf("got %v", err)
			}
		})
	}
	more := make([]map[string]any, 0, MaxTaskReviews+1)
	for i := 1; i <= MaxTaskReviews+1; i++ {
		more = append(more, reviewEntry(i, nil))
	}
	h := reviewHub(t, func() any { return readAnswer(more...) })
	if _, err := h.client(t).ReadTaskReviews(context.Background(), teamID, reviewProject, reviewTask); Code(err) != CodeUnavailable {
		t.Fatalf("more than %d records: %v", MaxTaskReviews, err)
	}
}

// The hub's refusals keep their code; without the credential nothing is
// sent.
func TestReadTaskReviewsRefused(t *testing.T) {
	h := newHub(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		refuse(w, http.StatusNotFound, "task_not_found")
	})
	if _, err := h.client(t).ReadTaskReviews(context.Background(), teamID, reviewProject, reviewTask); Code(err) != "task_not_found" {
		t.Fatalf("got %v", err)
	}
	c := h.client(t)
	c.cfg.ReviewTokenFile = ""
	before := len(h.seen)
	if _, err := c.ReadTaskReviews(context.Background(), teamID, reviewProject, reviewTask); Code(err) != "no_credential" || len(h.seen) != before {
		t.Fatalf("got %v", err)
	}
}

// ReadRoleHolders reads with team.read under the team's roles path.
func TestReadRoleHolders(t *testing.T) {
	answer := map[string]any{"team_id": teamID, "enabled": true, "holders": []map[string]any{
		{"user_id": "u-1", "user_name": "e2e-worker", "role": "reviewer", "source": "taken", "since": "2026-12-12T05:04:15Z",
			"until": "2026-12-12T06:04:15Z", "taking_id": "tk-1"},
		{"user_id": "u-2", "user_name": "e2e-indep", "role": "reviewer", "source": "assigned", "since": "2026-12-12T05:04:15Z"},
	}}
	h := newHub(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if r.URL.Path != "/v1/identity/peers/"+service+"/team-reads/"+teamID+"/roles" || r.Header.Get("Authorization") != "Bearer "+readTok {
			refuse(w, http.StatusForbidden, "peer_forbidden")
			return
		}
		json.NewEncoder(w).Encode(answer)
	})
	got, err := h.client(t).ReadRoleHolders(context.Background(), teamID)
	if err != nil || len(got.Holders) != 2 || got.Holders[0].Source != "taken" || got.Holders[0].Until == nil {
		t.Fatalf("%+v %v", got, err)
	}
	answer["holders"] = []map[string]any{{"user_id": "u-1", "role": "owner", "source": "assigned"}}
	if _, err := h.client(t).ReadRoleHolders(context.Background(), teamID); Code(err) != CodeUnavailable {
		t.Fatalf("an unknown role: %v", err)
	}
	answer["holders"] = []map[string]any{}
	answer["enabled"] = false
	if got, err := h.client(t).ReadRoleHolders(context.Background(), teamID); err != nil || len(got.Holders) != 0 || got.Enabled {
		t.Fatalf("a disabled profile: %+v %v", got, err)
	}
}

// A key repeated in one object, or spelled otherwise than aimem spells it,
// refuses the whole read: encoding/json keeps the last of repeated keys and
// matches keys regardless of case, so a later key would hide an earlier one
// (task 01a2694d-2df0). The replies are raw JSON, which a map cannot hold.
func TestReadTaskReviewsRepeatedKey(t *testing.T) {
	base, err := json.Marshal(readAnswer(reviewEntry(1, nil)))
	if err != nil {
		t.Fatal(err)
	}
	edit := func(old, new string) string {
		t.Helper()
		if !strings.Contains(string(base), old) {
			t.Fatalf("no %s in %s", old, base)
		}
		return strings.Replace(string(base), old, new, 1)
	}
	cases := map[string]string{
		"attempt_id null, then a string": edit(`"pull_request":`, `"attempt_id":null,"attempt_id":"att-1","pull_request":`),
		"attempt_id a string, then null": edit(`"pull_request":`, `"attempt_id":"att-1","attempt_id":null,"pull_request":`),
		"changed, then null":             edit(`"changed":null`, `"changed":{"form":"edited","at":"2026-12-12T05:04:15Z","by":"admin"},"changed":null`),
		"owner_risk, then null":          edit(`"owner_risk":null`, `"owner_risk":{"line":"risk"},"owner_risk":null`),
		"a key in capitals":              edit(`"pull_request":`, `"Attempt_ID":"att-1","pull_request":`),
		"a repeated top-level key":       edit(`"reviews":`, `"reviews":[],"reviews":`),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			h := reviewHub(t, func() any { return json.RawMessage(raw) })
			if _, err := h.client(t).ReadTaskReviews(context.Background(), teamID, reviewProject, reviewTask); Code(err) != CodeUnavailable {
				t.Fatalf("got %v", err)
			}
		})
	}
	h := reviewHub(t, func() any { return json.RawMessage(base) })
	if _, err := h.client(t).ReadTaskReviews(context.Background(), teamID, reviewProject, reviewTask); err != nil {
		t.Fatalf("the reply without a repeated key: %v", err)
	}
}

// The role-holder read shares the decoder: a repeated key refuses it too.
func TestReadRoleHoldersRepeatedKey(t *testing.T) {
	raw := `{"team_id":"` + teamID + `","enabled":true,"holders":[{"user_id":"u-1","user_name":"w","role":"reviewer",` +
		`"source":"assigned","since":"2026-12-12T05:04:15Z","role":"architect"}]}`
	h := newHub(t, func(w http.ResponseWriter, r *http.Request, _ []byte) { w.Write([]byte(raw)) })
	if _, err := h.client(t).ReadRoleHolders(context.Background(), teamID); Code(err) != CodeUnavailable {
		t.Fatalf("a repeated role: %v", err)
	}
}
