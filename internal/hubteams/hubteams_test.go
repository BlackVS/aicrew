package hubteams

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/privatefile"
)

const (
	service     = "aicrew-service"
	teamID      = "01a10828-0000-7000-8000-000000000001"
	registerTok = "aimem_peer_" + "1111111111111111111111111111111111111111111111111111111111111111"
	readTok     = "aimem_peer_" + "2222222222222222222222222222222222222222222222222222222222222222"
	boardTok    = "aimem_peer_" + "3333333333333333333333333333333333333333333333333333333333333333"
	reviewTok   = "aimem_peer_" + "4444444444444444444444444444444444444444444444444444444444444444"
)

func newCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "aimem-test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

type hub struct {
	srv  *httptest.Server
	cert tls.Certificate
	seen []*http.Request
}

func newHub(t *testing.T, h func(w http.ResponseWriter, r *http.Request, body []byte)) *hub {
	t.Helper()
	s := &hub{cert: newCert(t)}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.seen = append(s.seen, r)
		h(w, r, b)
	}))
	s.srv.TLS = &tls.Config{Certificates: []tls.Certificate{s.cert}}
	s.srv.StartTLS()
	t.Cleanup(s.srv.Close)
	return s
}

func (s *hub) client(t *testing.T) *Client {
	t.Helper()
	sum := sha256.Sum256(s.cert.Leaf.RawSubjectPublicKeyInfo)
	dir := t.TempDir()
	reg, read, board := filepath.Join(dir, "register.token"), filepath.Join(dir, "read.token"), filepath.Join(dir, "board.token")
	review := filepath.Join(dir, "review.token")
	for p, v := range map[string]string{reg: registerTok, read: readTok, board: boardTok, review: reviewTok} {
		f, err := privatefile.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(v + "\n")
		f.Close()
	}
	c, err := New(Config{BaseURL: s.srv.URL, ServiceID: service, TLSMode: "spki_sha256",
		TLSValue: "sha256-" + base64.StdEncoding.EncodeToString(sum[:]), RegisterTokenFile: reg, ReadTokenFile: read,
		BoardTokenFile: board, ReviewTokenFile: review})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.CheckCredentials(); err != nil {
		t.Fatal(err)
	}
	return c
}

func refuse(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"code": code, "message": "m"})
}

// Register sends team.register's credential, the version header and the
// name, under this peer's path, and returns the hub's answer.
func TestRegister(t *testing.T) {
	h := newHub(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		var req map[string]string
		json.Unmarshal(body, &req)
		if r.Method != http.MethodPut || r.URL.Path != "/v1/identity/peers/"+service+"/team-registrations/"+teamID ||
			r.Header.Get("Authorization") != "Bearer "+registerTok || r.Header.Get(VersionHeader) != "1" {
			refuse(w, http.StatusForbidden, "peer_forbidden")
			return
		}
		switch req["team_name"] {
		case "taken":
			refuse(w, http.StatusConflict, "team_name_taken")
		case "off":
			refuse(w, http.StatusForbidden, "profile_disabled")
		default:
			json.NewEncoder(w).Encode(Registration{ProfileID: "p1", TeamID: teamID, TeamName: req["team_name"], Created: true})
		}
	})
	c := h.client(t)
	r, err := c.Register(context.Background(), teamID, "crew")
	if err != nil || !r.Created || r.TeamName != "crew" || r.ProfileID != "p1" {
		t.Fatalf("register: %+v %v", r, err)
	}
	for name, code := range map[string]string{"taken": "team_name_taken", "off": "profile_disabled"} {
		if _, err := c.Register(context.Background(), teamID, name); Code(err) != code {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := c.Register(context.Background(), "../x", "crew"); Code(err) != "invalid_request" {
		t.Errorf("a bad team ID: %v", err)
	}
}

// ReadTeam and ReadTeams send team.read's credential and accept the hub's
// shapes; a disabled profile has no projects; not_found keeps its code.
func TestRead(t *testing.T) {
	team := Team{TeamID: teamID, TeamName: "crew", Enabled: true, Projects: []Project{
		{Project: "app", Repository: &Repository{Kind: "github", URL: "https://github.com/team/app", Host: "github.com", Access: "write"},
			Process: &ProcessPin{Repo: "https://github.com/team/process", Commit: strings.Repeat("a", 40), Manifest: "m.json"}},
		{Project: "docs"},
	}}
	h := newHub(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if r.Header.Get("Authorization") != "Bearer "+readTok || r.Header.Get(VersionHeader) != "1" {
			refuse(w, http.StatusForbidden, "peer_forbidden")
			return
		}
		switch r.URL.Path {
		case "/v1/identity/peers/" + service + "/team-reads/" + teamID:
			json.NewEncoder(w).Encode(team)
		case "/v1/identity/peers/" + service + "/team-reads":
			json.NewEncoder(w).Encode(map[string]any{"teams": []any{team, Team{TeamID: "other", TeamName: "x", Projects: []Project{}}}})
		default:
			refuse(w, http.StatusNotFound, "not_found")
		}
	})
	c := h.client(t)
	got, err := c.ReadTeam(context.Background(), teamID)
	if err != nil || len(got.Projects) != 2 || got.Projects[0].Repository.Host != "github.com" || got.Projects[1].Repository != nil {
		t.Fatalf("read team: %+v %v", got, err)
	}
	all, err := c.ReadTeams(context.Background())
	if err != nil || len(all) != 2 || all[1].Enabled {
		t.Fatalf("read teams: %+v %v", all, err)
	}
	if _, err := c.ReadTeam(context.Background(), "01a10828-0000-7000-8000-00000000000f"); Code(err) != "not_found" {
		t.Fatalf("unknown team: %v", err)
	}
}

// ReadBoard sends board.read's credential, the cursor and the limit under
// this peer's path, and returns the page; the cursor refusals keep their
// codes and are not retryable; a page that breaks the contract is
// hub_unavailable.
func TestReadBoard(t *testing.T) {
	at := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	page := BoardPage{Cursor: "c2", More: true, Changes: []BoardChange{
		{Project: "app", TaskID: "01a1-t1", Revision: 3, From: "BACKLOG", To: "READY", At: at},
		{Project: "app", TaskID: "01a1-t2", Revision: 1, From: "", To: "READY", At: at, RequiredCapability: "ops: network-x"},
	}}
	var bad string
	h := newHub(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/identity/peers/"+service+"/board-changes" ||
			r.Header.Get("Authorization") != "Bearer "+boardTok || r.Header.Get(VersionHeader) != "1" {
			refuse(w, http.StatusForbidden, "peer_forbidden")
			return
		}
		switch r.URL.Query().Get("cursor") {
		case "":
			if r.URL.Query().Get("limit") != "500" {
				refuse(w, http.StatusBadRequest, "invalid_request")
				return
			}
			json.NewEncoder(w).Encode(page)
		case "broken":
			refuse(w, http.StatusBadRequest, "invalid_cursor")
		case "ahead":
			refuse(w, http.StatusConflict, "cursor_ahead")
		case "bad":
			w.Write([]byte(bad))
		default:
			json.NewEncoder(w).Encode(BoardPage{Cursor: r.URL.Query().Get("cursor"), Changes: []BoardChange{}})
		}
	})
	c := h.client(t)
	got, err := c.ReadBoard(context.Background(), "", MaxBoardPage)
	if err != nil || got.Cursor != "c2" || !got.More || len(got.Changes) != 2 || got.Changes[1].RequiredCapability != "ops: network-x" ||
		got.Changes[0].From != "BACKLOG" || !got.Changes[0].At.Equal(at) {
		t.Fatalf("read board: %+v %v", got, err)
	}
	if got, err := c.ReadBoard(context.Background(), "c2", 10); err != nil || got.Cursor != "c2" || len(got.Changes) != 0 || got.More {
		t.Fatalf("read on: %+v %v", got, err)
	}
	for cur, code := range map[string]string{"broken": "invalid_cursor", "ahead": "cursor_ahead"} {
		_, err := c.ReadBoard(context.Background(), cur, 10)
		var e *Error
		if Code(err) != code || !errorAs(err, &e) || e.Retryable {
			t.Errorf("%s: %v", cur, err)
		}
	}
	for name, body := range map[string]string{
		"no cursor":     `{"changes":[],"more":false}`,
		"no changes":    `{"cursor":"x","more":false}`,
		"no revision":   `{"cursor":"x","changes":[{"project":"app","task_id":"t","to":"READY","at":"2026-10-09T12:00:00Z"}]}`,
		"bad state":     `{"cursor":"x","changes":[{"project":"app","task_id":"t","revision":1,"to":"ready","at":"2026-10-09T12:00:00Z"}]}`,
		"no time":       `{"cursor":"x","changes":[{"project":"app","task_id":"t","revision":1,"to":"READY"}]}`,
		"bad project":   `{"cursor":"x","changes":[{"project":"../x","task_id":"t","revision":1,"to":"READY","at":"2026-10-09T12:00:00Z"}]}`,
		"over the page": `{"cursor":"x","changes":[{"project":"app","task_id":"t","revision":1,"to":"READY","at":"2026-10-09T12:00:00Z"},{"project":"app","task_id":"u","revision":1,"to":"READY","at":"2026-10-09T12:00:00Z"}]}`,
	} {
		bad = body
		if _, err := c.ReadBoard(context.Background(), "bad", 1); Code(err) != CodeUnavailable || strings.Contains(err.Error(), boardTok) {
			t.Errorf("%s: %v", name, err)
		}
	}
	bad = `{"cursor":"x","changes":[{"project":"app","task_id":"t","revision":1,"from":"READY","to":"ON_HOLD","at":"2026-10-09T12:00:00Z"}]}`
	if got, err := c.ReadBoard(context.Background(), "bad", 1); err != nil || got.Changes[0].To != "ON_HOLD" {
		t.Errorf("a state aimem adds later: %+v %v", got, err)
	}
	for _, limit := range []int{0, MaxBoardPage + 1} {
		if _, err := c.ReadBoard(context.Background(), "", limit); Code(err) != "invalid_request" {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
}

// Answers that break the contract, transport failures, redirects and
// unknown codes are hub_unavailable; no error carries a bearer.
func TestUnavailable(t *testing.T) {
	cases := map[string]func(w http.ResponseWriter, r *http.Request){
		"another team": func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(Team{TeamID: "someone-else", TeamName: "x", Enabled: true, Projects: []Project{}})
		},
		"disabled with projects": func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(Team{TeamID: teamID, TeamName: "x", Projects: []Project{{Project: "app"}}})
		},
		"no projects field": func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"team_id":"` + teamID + `","team_name":"x","enabled":true}`))
		},
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
		},
		"unknown code": func(w http.ResponseWriter, r *http.Request) { refuse(w, http.StatusBadRequest, "something_new") },
		"not json":     func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>")) },
		"trailing": func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"team_id":"` + teamID + `","team_name":"x","enabled":true,"projects":[]} {}`))
		},
	}
	for name, h := range cases {
		hb := newHub(t, func(w http.ResponseWriter, r *http.Request, _ []byte) { h(w, r) })
		_, err := hb.client(t).ReadTeam(context.Background(), teamID)
		if Code(err) != CodeUnavailable || strings.Contains(err.Error(), readTok) {
			t.Errorf("%s: %v", name, err)
		}
	}
	hb := newHub(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {})
	c := hb.client(t)
	hb.srv.Close()
	if _, err := c.ReadTeam(context.Background(), teamID); Code(err) != CodeUnavailable {
		t.Fatalf("a closed hub: %v", err)
	}
	// A rate limit is retryable and keeps its code.
	rl := newHub(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		w.Header().Set("Retry-After", "7")
		refuse(w, http.StatusTooManyRequests, "rate_limited")
	})
	_, err := rl.client(t).ReadTeam(context.Background(), teamID)
	var e *Error
	if Code(err) != "rate_limited" || !errorAs(err, &e) || !e.Retryable || e.RetryAfter != 7*time.Second {
		t.Fatalf("rate limited: %v", err)
	}
}

func errorAs(err error, e **Error) bool {
	x, ok := err.(*Error)
	*e = x
	return ok
}

// The configuration is checked without a network call: an https origin, a
// service ID, at least one credential, and two different files.
func TestConfig(t *testing.T) {
	ok := Config{BaseURL: "https://hub.example", ServiceID: service, TLSMode: "ca_dns", TLSValue: "hub.example",
		ReadTokenFile: "read.token"}
	if _, err := New(ok); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*Config){
		"http":        func(c *Config) { c.BaseURL = "http://hub.example" },
		"path":        func(c *Config) { c.BaseURL = "https://hub.example/x" },
		"service":     func(c *Config) { c.ServiceID = "../x" },
		"no files":    func(c *Config) { c.ReadTokenFile = "" },
		"same file":   func(c *Config) { c.RegisterTokenFile = c.ReadTokenFile },
		"same board":  func(c *Config) { c.BoardTokenFile = c.ReadTokenFile },
		"wrong trust": func(c *Config) { c.TLSValue = "other.example" },
	} {
		c := ok
		mod(&c)
		if _, err := New(c); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c, _ := New(ok)
	if c.CanRegister() || !c.CanRead() || c.CanReadBoard() {
		t.Fatal("capabilities")
	}
	if _, err := c.Register(context.Background(), teamID, "x"); Code(err) != "no_credential" {
		t.Fatalf("register without a credential: %v", err)
	}
	if _, err := c.ReadBoard(context.Background(), "", 1); Code(err) != "no_credential" {
		t.Fatalf("read the board without a credential: %v", err)
	}
	board := ok
	board.ReadTokenFile, board.BoardTokenFile = "", "board.token"
	if c, err := New(board); err != nil || !c.CanReadBoard() || c.CanRead() {
		t.Fatalf("a board-only client: %v", err)
	}
	_ = os.Remove
}

// peerClient is a client of the one peer credential (aicrew task
// 01a27602-e8f8).
func (s *hub) peerClient(t *testing.T) *Client {
	t.Helper()
	sum := sha256.Sum256(s.cert.Leaf.RawSubjectPublicKeyInfo)
	p := filepath.Join(t.TempDir(), "aimem-peer.token")
	f, err := privatefile.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(peerTok + "\n")
	f.Close()
	c, err := New(Config{BaseURL: s.srv.URL, ServiceID: service, TLSMode: "spki_sha256",
		TLSValue: "sha256-" + base64.StdEncoding.EncodeToString(sum[:]), PeerTokenFile: p})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.CheckCredentials(); err != nil {
		t.Fatal(err)
	}
	return c
}

const peerTok = "aimem_peer_" + "9999999999999999999999999999999999999999999999999999999999999999"

// The one file is the bearer of every operation, task.read included; it is
// given alone.
func TestPeerCredential(t *testing.T) {
	ok := Config{BaseURL: "https://hub.example", ServiceID: service, TLSMode: "ca_dns", TLSValue: "hub.example",
		PeerTokenFile: "peer.token"}
	c, err := New(ok)
	if err != nil || !c.CanRegister() || !c.CanRead() || !c.CanReadBoard() || !c.CanReadReviews() || !c.CanReadTasks() {
		t.Fatalf("one file: %v", err)
	}
	for name, mod := range map[string]func(*Config){
		"beside register": func(c *Config) { c.RegisterTokenFile = "r" },
		"beside read":     func(c *Config) { c.ReadTokenFile = "r" },
		"beside board":    func(c *Config) { c.BoardTokenFile = "r" },
		"beside review":   func(c *Config) { c.ReviewTokenFile = "r" },
	} {
		cfg := ok
		mod(&cfg)
		if _, err := New(cfg); err == nil || err.Error() != "hub teams: the peer credential file is given beside per-operation files; name it alone" {
			t.Errorf("%s: %v", name, err)
		}
	}
	six := ok
	six.PeerTokenFile, six.ReadTokenFile = "", "read.token"
	if c, err := New(six); err != nil || c.CanReadTasks() {
		t.Fatalf("a per-operation client reads no task: %v", err)
	}
	sc, _ := New(six)
	if _, err := sc.ReadTaskSize(context.Background(), "p", "t"); Code(err) != "no_credential" {
		t.Fatalf("task.read without the one file: %v", err)
	}

	var bearers []string
	h := newHub(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		bearers = append(bearers, r.Header.Get("Authorization"))
		switch {
		case strings.HasSuffix(r.URL.Path, "/task-reads/proj/task-1"):
			w.Write([]byte(`{"project":"proj","task_id":"task-1","revision":3,"state":"READY","title":"t","size":"M"}`))
		case strings.HasSuffix(r.URL.Path, "/task-reads/proj/task-null"):
			w.Write([]byte(`{"project":"proj","task_id":"task-null","size":null}`))
		case strings.HasSuffix(r.URL.Path, "/task-reads/proj/task-absent"):
			w.Write([]byte(`{"project":"proj","task_id":"task-absent"}`))
		case strings.HasSuffix(r.URL.Path, "/task-reads/proj/task-other"):
			w.Write([]byte(`{"project":"proj","task_id":"task-1","size":"S"}`))
		case strings.HasSuffix(r.URL.Path, "/task-reads/proj/task-forbidden"):
			refuse(w, http.StatusForbidden, "peer_forbidden")
		case strings.HasSuffix(r.URL.Path, "/task-reads/proj/task-gone"):
			refuse(w, http.StatusNotFound, "task_not_found")
		case strings.HasSuffix(r.URL.Path, "/team-reads"):
			w.Write([]byte(`{"teams":[{"team_id":"` + teamID + `","team_name":"crew","enabled":true,"projects":[` +
				`{"project":"proj","repository":null,"process":null,"review_gates":{"status":"set","external_review":"none","external_reviewer":null}}]}]}`))
		default:
			refuse(w, http.StatusNotFound, "not_found")
		}
	})
	pc := h.peerClient(t)
	ctx := context.Background()
	for id, want := range map[string]string{"task-1": `"M"`, "task-null": "null", "task-absent": ""} {
		got, err := pc.ReadTaskSize(ctx, "proj", id)
		if err != nil || string(got.Size) != want {
			t.Errorf("%s: %q %v, want %q", id, got.Size, err, want)
		}
	}
	if _, err := pc.ReadTaskSize(ctx, "proj", "task-other"); Code(err) != CodeUnavailable {
		t.Errorf("an answer for another task: %v", err)
	}
	if _, err := pc.ReadTaskSize(ctx, "proj", "task-forbidden"); err == nil || err.Error() !=
		"hub team operation: peer_forbidden (task.read is not on the list of the credential in peer_token_file)" ||
		NotOnList(err) != "task.read is not on the list of the credential in peer_token_file" {
		t.Errorf("an operation not on the list: %v", err)
	}
	if NotOnList(&Error{Code: "peer_forbidden", Reason: "refused"}) != "" {
		t.Error("a refusal of the per-operation files read as not on the list")
	}
	if _, err := pc.ReadTaskSize(ctx, "proj", "task-gone"); err == nil {
		t.Error("a refused read answered")
	}
	teams, err := pc.ReadTeams(ctx)
	if err != nil || len(teams) != 1 || string(teams[0].Projects[0].ReviewGates) !=
		`{"status":"set","external_review":"none","external_reviewer":null}` {
		t.Fatalf("team.read: %+v %v", teams, err)
	}
	for _, b := range bearers {
		if b != "Bearer "+peerTok {
			t.Fatalf("bearer %q", b)
		}
	}
}
