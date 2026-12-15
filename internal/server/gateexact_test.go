package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/gatecheck"
	"github.com/BlackVS/aicrew/internal/hubteams"
)

// G7's and G10's inputs through a real hub client and hubBoard (return 2
// of pull request 348): a key in another case, or in a Unicode fold
// encoding/json would match, is absent, so G10 reads no size and G7 no
// status; the exact key beside it is read; a key named twice leaves the
// size unread and the record absent.
func TestGateInputsThroughHubBoard(t *testing.T) {
	const record = `{"status":"set","external_review":"none","external_reviewer":null}`
	sizes := map[string]string{
		"exact":  `{"project":"proj","task_id":"task-exact","size":"S"}`,
		"upper":  `{"project":"proj","task_id":"task-upper","SIZE":"S"}`,
		"longs":  `{"project":"proj","task_id":"task-longs","ſize":"S"}`,
		"beside": `{"project":"proj","task_id":"task-beside","SIZE":"S","size":"XL"}`,
		"twice":  `{"project":"proj","task_id":"task-twice","size":"XL","size":"S"}`,
	}
	gates := map[string]string{
		"exact":  `"review_gates":` + record,
		"upper":  `"REVIEW_GATES":` + record,
		"longs":  `"review_gateſ":` + record,
		"beside": `"REVIEW_GATES":` + record + `,"review_gates":{"status":"not_set","external_review":null,"external_reviewer":null}`,
		"twice":  `"review_gates":{"status":"not_set","external_review":null,"external_reviewer":null},"review_gates":` + record,
	}
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(r.URL.Path, "/")
		last := parts[len(parts)-1]
		if strings.Contains(r.URL.Path, "/task-reads/") {
			w.Write([]byte(sizes[strings.TrimPrefix(last, "task-")]))
			return
		}
		w.Write([]byte(`{"team_id":"` + last + `","team_name":"crew","enabled":true,"projects":[{"project":"proj",` +
			`"repository":null,"process":null,` + gates[strings.TrimPrefix(last, "team-")] + `}]}`))
	}))
	t.Cleanup(hub.Close)
	sum := sha256.Sum256(hub.Certificate().RawSubjectPublicKeyInfo)
	tok := filepath.Join(t.TempDir(), "aimem-peer.token")
	writePrivate(t, tok, "aimem_peer_"+strings.Repeat("c", 64))
	client, err := hubteams.New(hubteams.Config{BaseURL: hub.URL, ServiceID: coordService, TLSMode: "spki_sha256",
		TLSValue: "sha256-" + base64.StdEncoding.EncodeToString(sum[:]), PeerTokenFile: tok})
	if err != nil {
		t.Fatal(err)
	}
	b := hubBoard{rc: client, g: client}
	ctx := context.Background()
	for id, want := range map[string]string{"exact": `"S"`, "upper": "", "longs": "", "beside": `"XL"`} {
		got, err := b.TaskSize(ctx, "proj", "task-"+id)
		if err != nil || string(got) != want {
			t.Errorf("G10 %s: %q %v, want %q", id, got, err, want)
		}
	}
	if got, err := b.TaskSize(ctx, "proj", "task-twice"); err == nil || err.Error() != "hub_unavailable:answer" {
		t.Errorf("G10 twice: %q %v, want hub_unavailable:answer", got, err)
	}
	set := gatecheck.ReviewGates{Status: "set", ExternalReview: "none"}
	for id, want := range map[string]gatecheck.ReviewGates{
		"exact":  set,
		"upper":  {},
		"longs":  {},
		"beside": {Status: "not_set"},
		"twice":  {},
	} {
		got, err := b.ReviewGates(ctx, "team-"+id, "proj")
		if err != nil || got != want {
			t.Errorf("G7 %s: %+v %v, want %+v", id, got, err, want)
		}
	}
}
