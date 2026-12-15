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

// G7's path through a real client and hubBoard (return 3 of pull request
// 348): the record comes from the answer's bytes by exact keys alone, so a
// second entry that names the project, in any spelling the struct decoder
// would take otherwise, gives no record, in both orders; the team read's
// other readers keep the struct's reading. hubteams' TestProjectGates
// holds every spelling of the path's keys.
func TestGatePathByExactKey(t *testing.T) {
	const none = `{"status":"set","external_review":"none","external_reviewer":null}`
	const required = `{"status":"set","external_review":"required","external_reviewer":"hands-bot"}`
	const repo = `{"kind":"github","url":"https://github.com/o/r","access":"write"}`
	entry := func(keys string) string { return `{` + keys + `,"repository":` + repo + `,"process":null}` }
	good := entry(`"project":"proj","review_gates":` + none)
	set := gatecheck.ReviewGates{Status: "set", ExternalReview: "none", Repository: true}
	for name, c := range map[string]struct {
		entries []string
		want    *gatecheck.ReviewGates
	}{
		"well-formed": {[]string{good}, &set},
		// hands' case: the second entry's exact key names proj, and the
		// struct decoder keeps PROJECT's other.
		"hands' case, after":          {[]string{good, entry(`"project":"proj","PROJECT":"other","review_gates":` + required)}, nil},
		"hands' case, before":         {[]string{entry(`"project":"proj","PROJECT":"other","review_gates":` + required), good}, nil},
		"PROJECT proj, after":         {[]string{good, entry(`"PROJECT":"proj","review_gates":` + required)}, nil},
		"PROJECT proj, before":        {[]string{entry(`"PROJECT":"proj","review_gates":` + required), good}, nil},
		"escaped project, after":      {[]string{good, entry(`"pr\u006fject":"proj","review_gates":` + required)}, nil},
		"escaped project, before":     {[]string{entry(`"pr\u006fject":"proj","review_gates":` + required), good}, nil},
		"project twice, after":        {[]string{good, entry(`"project":"other","project":"proj"`)}, nil},
		"project twice, before":       {[]string{entry(`"project":"other","project":"proj"`), good}, nil},
		"other, PROJECT proj, after":  {[]string{good, entry(`"project":"other","PROJECT":"proj"`)}, &set},
		"other, PROJECT proj, before": {[]string{entry(`"project":"other","PROJECT":"proj"`), good}, &set},
		"REVIEW_GATES only":           {[]string{entry(`"project":"proj","REVIEW_GATES":` + none)}, &gatecheck.ReviewGates{Repository: true}},
		"review_gates twice":          {[]string{entry(`"project":"proj","review_gates":` + required + `,"review_gates":` + none)}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte(`{"team_id":"team-1","team_name":"crew","enabled":true,"projects":[` + strings.Join(c.entries, ",") + `]}`))
			}))
			t.Cleanup(hub.Close)
			cl := gateClient(t, hub)
			got, err := hubBoard{rc: cl, g: cl}.ReviewGates(context.Background(), "team-1", "proj")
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
	if err != nil || team.TeamName != "crew" || !team.Enabled || len(team.Projects) != 1 || team.Projects[0].Project != "proj" ||
		team.Projects[0].Repository == nil || team.Projects[0].Repository.URL != "https://github.com/o/r" || len(team.Answer) == 0 {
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
