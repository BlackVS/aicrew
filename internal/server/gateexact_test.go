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
	} {
		got, err := b.ReviewGates(ctx, "team-"+id, "proj")
		if err != nil || got != want {
			t.Errorf("G7 %s: %+v %v, want %+v", id, got, err, want)
		}
	}
	for _, id := range []string{"twice"} {
		if got, err := b.ReviewGates(ctx, "team-"+id, "proj"); err == nil {
			t.Errorf("G7 %s: %+v, want no record", id, got)
		}
	}
}

// Every key on G7's path from the top of the team read's answer to the
// record, read by its exact spelling, once (return 3 of pull request 348):
// team_id, projects, an entry's project and review_gates. Each cell is a
// spelling a reader might call the same key: another case, a Unicode fold
// encoding/json applies (a long s; none of the four keys has a k for a
// Kelvin sign), a JSON escape, and the key twice in both orders. A record
// is read only when the whole path is exact; otherwise G7 has none. The
// team read's other readers keep the struct's reading.
func TestGatePathByExactKey(t *testing.T) {
	const rec = `{"status":"set","external_review":"none","external_reviewer":null}`
	const other = `{"status":"not_set","external_review":null,"external_reviewer":null}`
	entry := func(projectKey, gatesKey, gates string) string {
		return `{"` + projectKey + `":"proj","repository":null,"process":null,"` + gatesKey + `":` + gates + `}`
	}
	good := entry("project", "review_gates", rec)
	set := gatecheck.ReviewGates{Status: "set", ExternalReview: "none"}
	for name, c := range map[string]struct {
		body string // the answer after its opening brace; ID stands for the team's ID
		want *gatecheck.ReviewGates
	}{
		"exact":                     {`"team_id":"ID","projects":[` + good + `]`, &set},
		"team_id upper":             {`"TEAM_ID":"ID","projects":[` + good + `]`, nil},
		"team_id escaped":           {`"te\u0061m_id":"ID","projects":[` + good + `]`, &set},
		"team_id twice":             {`"team_id":"ID","team_id":"ID","projects":[` + good + `]`, nil},
		"team_id, upper first":      {`"TEAM_ID":"other","team_id":"ID","projects":[` + good + `]`, &set},
		"team_id, upper last":       {`"team_id":"ID","TEAM_ID":"ID","projects":[` + good + `]`, &set},
		"team_id, upper last other": {`"team_id":"ID","TEAM_ID":"other","projects":[` + good + `]`, nil},
		"team_id other, upper last": {`"team_id":"other","TEAM_ID":"ID","projects":[` + good + `]`, nil},
		"projects upper":            {`"team_id":"ID","PROJECTS":[` + good + `]`, nil},
		"projects long s":           {`"team_id":"ID","project\u017f":[` + good + `]`, nil},
		"projects escaped":          {`"team_id":"ID","project\u0073":[` + good + `]`, &set},
		"projects twice":            {`"team_id":"ID","projects":[],"projects":[` + good + `]`, nil},
		"projects, upper first":     {`"team_id":"ID","PROJECTS":[` + entry("project", "review_gates", other) + `],"projects":[` + good + `]`, &set},
		"projects, upper last":      {`"team_id":"ID","projects":[` + entry("project", "review_gates", other) + `],"PROJECTS":[` + good + `]`, nil},
		"project upper":             {`"team_id":"ID","projects":[` + entry("PROJECT", "review_gates", rec) + `]`, nil},
		"project escaped":           {`"team_id":"ID","projects":[` + entry("pr\u006fject", "review_gates", rec) + `]`, &set},
		"project twice":             {`"team_id":"ID","projects":[{"project":"other","project":"proj","review_gates":` + rec + `}]`, nil},
		"project, upper first":      {`"team_id":"ID","projects":[{"PROJECT":"other","project":"proj","review_gates":` + rec + `}]`, &set},
		"project, upper last":       {`"team_id":"ID","projects":[{"project":"other","PROJECT":"proj","review_gates":` + rec + `}]`, nil},
		"project in two entries":    {`"team_id":"ID","projects":[` + good + `,` + entry("project", "review_gates", other) + `]`, nil},
		"review_gates upper":        {`"team_id":"ID","projects":[` + entry("project", "REVIEW_GATES", rec) + `]`, &gatecheck.ReviewGates{}},
		"review_gates long s":       {`"team_id":"ID","projects":[` + entry("project", "review_gate\u017f", rec) + `]`, &gatecheck.ReviewGates{}},
		"review_gates escaped":      {`"team_id":"ID","projects":[` + entry("project", "review\u005fgates", rec) + `]`, &set},
		"review_gates twice":        {`"team_id":"ID","projects":[{"project":"proj","review_gates":` + other + `,"review_gates":` + rec + `}]`, nil},
		"review_gates, upper first": {`"team_id":"ID","projects":[{"project":"proj","REVIEW_GATES":` + other + `,"review_gates":` + rec + `}]`, &set},
		"review_gates, upper last":  {`"team_id":"ID","projects":[{"project":"proj","review_gates":` + rec + `,"REVIEW_GATES":` + other + `}]`, &set},
	} {
		t.Run(name, func(t *testing.T) {
			hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				parts := strings.Split(r.URL.Path, "/")
				w.Write([]byte(`{` + strings.ReplaceAll(c.body, `"ID"`, `"`+parts[len(parts)-1]+`"`) + `,"team_name":"crew","enabled":true}`))
			}))
			t.Cleanup(hub.Close)
			b := hubBoard{rc: gateClient(t, hub), g: gateClient(t, hub)}
			got, err := b.ReviewGates(context.Background(), "team-1", "proj")
			if c.want == nil {
				if err == nil {
					t.Fatalf("read a record: %+v", got)
				}
				return
			}
			if err != nil || got != *c.want {
				t.Fatalf("got %+v %v, want %+v", got, err, *c.want)
			}
		})
	}
	// The team read's other readers see a well-formed answer as before.
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"team_id":"team-1","team_name":"crew","enabled":true,"projects":[` + good + `]}`))
	}))
	t.Cleanup(hub.Close)
	team, err := gateClient(t, hub).ReadTeam(context.Background(), "team-1")
	if err != nil || !team.Exact || team.TeamName != "crew" || !team.Enabled || len(team.Projects) != 1 ||
		team.Projects[0].Project != "proj" || !team.Projects[0].Exact || string(team.Projects[0].ReviewGates) != rec {
		t.Fatalf("a well-formed answer: %+v %v", team, err)
	}
}

// gateClient is a one-file hub client of hub.
func gateClient(t *testing.T, hub *httptest.Server) *hubteams.Client {
	t.Helper()
	sum := sha256.Sum256(hub.Certificate().RawSubjectPublicKeyInfo)
	tok := filepath.Join(t.TempDir(), "aimem-peer.token")
	writePrivate(t, tok, "aimem_peer_"+strings.Repeat("c", 64))
	client, err := hubteams.New(hubteams.Config{BaseURL: hub.URL, ServiceID: coordService, TLSMode: "spki_sha256",
		TLSValue: "sha256-" + base64.StdEncoding.EncodeToString(sum[:]), PeerTokenFile: tok})
	if err != nil {
		t.Fatal(err)
	}
	return client
}
