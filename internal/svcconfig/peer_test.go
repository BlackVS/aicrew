package svcconfig

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// The one peer credential (aicrew task 01a27602-e8f8): the cells of the
// criterion 1 table (comments 988 and 990 on the task).

// secondReader is the refusal of a read file on a hub after the serving
// one, with its remedy.
const secondReader = "config: aimem_hubs[1].read_token_file: only one hub serves the reservation read scope (a does); " +
	"move hub b to one peer credential first (aicrew hub add b with its directory), and hub a then serves the scope"

// emptyKey is a per-operation key written with no file.
var emptyKey = regexp.MustCompile(`_token_file"\s*:\s*""`)

const otherHubID = "01a119aa-85ea-7000-80e5-1ee514e3db41"

// peerHub is a hub block of the one file.
func peerHub(name, id string) AimemHub {
	return AimemHub{Name: name, HubID: id, PeerTokenFile: "/etc/aicrew/" + name + "/aimem-peer.token",
		AimemConfig: AimemConfig{BaseURL: "https://" + name + ".example:8443", TLSTrustMode: "ca_dns", TLSTrustValue: name + ".example"}}
}

// sixHub is a hub block of the per-operation files, with or without the
// reservation read file.
func sixHub(name, id string, read bool) AimemHub {
	d := "/etc/aicrew/" + name + "/"
	h := AimemHub{Name: name, HubID: id, AimemConfig: AimemConfig{BaseURL: "https://" + name + ".example:8443",
		TLSTrustMode: "ca_dns", TLSTrustValue: name + ".example", RedemptionTokenFile: d + RedemptionTokenFile},
		TeamRegisterTokenFile: d + TeamRegisterTokenFile, TeamReadTokenFile: d + TeamReadTokenFile,
		BoardReadTokenFile: d + BoardReadTokenFile, ReviewReadTokenFile: d + ReviewReadTokenFile}
	if read {
		h.ReadTokenFile = d + ReadTokenFile
	}
	return h
}

func parseHubs(t *testing.T, hubs ...AimemHub) (Config, error) {
	t.Helper()
	var c map[string]any
	if err := json.Unmarshal([]byte(validConfig), &c); err != nil {
		t.Fatal(err)
	}
	c["aimem_hubs"] = hubs
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return ParseConfig(raw)
}

// S1 and S2: a hub block with the one file and any per-operation key, and
// one with neither, are refused at start, naming the first old key found.
func TestPeerTokenFileStartRefusals(t *testing.T) {
	both := func(set func(*AimemHub)) AimemHub {
		h := peerHub("main", testHubID)
		set(&h)
		return h
	}
	for name, c := range map[string]struct {
		hub  AimemHub
		want string
	}{
		"with redemption_token_file": {both(func(h *AimemHub) { h.RedemptionTokenFile = "/r" }),
			"config: aimem_hubs[0]: peer_token_file and redemption_token_file are given together; name peer_token_file alone"},
		"with read_token_file": {both(func(h *AimemHub) { h.ReadTokenFile = "/r" }),
			"config: aimem_hubs[0]: peer_token_file and read_token_file are given together; name peer_token_file alone"},
		"with team_register_token_file": {both(func(h *AimemHub) { h.TeamRegisterTokenFile = "/r" }),
			"config: aimem_hubs[0]: peer_token_file and team_register_token_file are given together; name peer_token_file alone"},
		"with team_read_token_file": {both(func(h *AimemHub) { h.TeamReadTokenFile = "/r" }),
			"config: aimem_hubs[0]: peer_token_file and team_read_token_file are given together; name peer_token_file alone"},
		"with board_read_token_file": {both(func(h *AimemHub) { h.BoardReadTokenFile = "/r" }),
			"config: aimem_hubs[0]: peer_token_file and board_read_token_file are given together; name peer_token_file alone"},
		"with review_read_token_file": {both(func(h *AimemHub) { h.ReviewReadTokenFile = "/r" }),
			"config: aimem_hubs[0]: peer_token_file and review_read_token_file are given together; name peer_token_file alone"},
		"neither": {both(func(h *AimemHub) { h.PeerTokenFile = "" }),
			"config: aimem_hubs[0]: peer_token_file is required (or redemption_token_file in a binding before one peer credential)"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseHubs(t, c.hub); err == nil || err.Error() != c.want {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
	c, err := parseHubs(t, peerHub("main", testHubID))
	if err != nil {
		t.Fatal(err)
	}
	h := c.AimemHubs[0]
	tc, ok := h.TeamsConfig(c.ServiceID)
	if !ok || tc.PeerTokenFile != h.PeerTokenFile || tc.RegisterTokenFile != "" || h.RedemptionFile() != h.PeerTokenFile ||
		h.ReservationReadFile() != h.PeerTokenFile {
		t.Fatalf("one file: %+v %+v", tc, h)
	}
}

// Q1: the first hub whose binding can read serves the reservation read
// scope; a read file on a later hub is still refused.
func TestReadScopeAcrossHubs(t *testing.T) {
	for name, c := range map[string]struct {
		hubs  []AimemHub
		scope string
		want  string
	}{
		"one file, one file":         {hubs: []AimemHub{peerHub("a", testHubID), peerHub("b", otherHubID)}, scope: "a"},
		"six with read, one file":    {hubs: []AimemHub{sixHub("a", testHubID, true), peerHub("b", otherHubID)}, scope: "a"},
		"six without read, one file": {hubs: []AimemHub{sixHub("a", testHubID, false), peerHub("b", otherHubID)}, scope: "b"},
		"one file, six with read": {hubs: []AimemHub{peerHub("a", testHubID), sixHub("b", otherHubID, true)},
			want: secondReader},
		"six with read, six with read": {hubs: []AimemHub{sixHub("a", testHubID, true), sixHub("b", otherHubID, true)},
			want: secondReader},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := parseHubs(t, c.hubs...)
			if c.want != "" {
				if err == nil || err.Error() != c.want {
					t.Fatalf("got %v, want %q", err, c.want)
				}
				return
			}
			if err != nil || cfg.ReadScope() != c.scope {
				t.Fatalf("scope %q, %v; want %q", cfg.ReadScope(), err, c.scope)
			}
		})
	}
}

// peerDir is credDir with the one peer credential beside the
// per-operation files.
func peerDir(t *testing.T) string {
	t.Helper()
	dir := credDir(t)
	writePrivate(t, filepath.Join(dir, PeerTokenFile), credential(9)+"\n")
	return dir
}

// hub add reads the one file alone when the directory holds it, and says
// which per-operation files it does not use.
func TestAddHubPeerCredential(t *testing.T) {
	path := writeConfig(t, validConfig)
	dir := peerDir(t)
	p := &recordProbe{}
	r, err := AddHub(path, hubRequest("main", dir), p.probe)
	if err != nil {
		t.Fatal(err)
	}
	want := AimemHub{Name: "main", HubID: testHubID, PeerTokenFile: filepath.Join(dir, PeerTokenFile),
		AimemConfig: AimemConfig{BaseURL: "https://hub.example:8443", TLSTrustMode: "ca_dns", TLSTrustValue: "hub.example"}}
	if !reflect.DeepEqual(r.Hub, want) || r.ReadScope != "" ||
		!reflect.DeepEqual(r.Unused, []string{RedemptionTokenFile, ReadTokenFile, TeamRegisterTokenFile, TeamReadTokenFile, BoardReadTokenFile}) {
		t.Fatalf("report = %+v", r)
	}
	if len(p.hubs) != 1 || p.hubs[0].PeerTokenFile != want.PeerTokenFile {
		t.Fatalf("probed %+v", p.hubs)
	}
	c, err := LoadConfig(path)
	if err != nil || !reflect.DeepEqual(c.AimemHubs, []AimemHub{want}) {
		t.Fatalf("written %+v %v", c.AimemHubs, err)
	}
	// The entry names the one file and no empty per-operation key.
	if raw, _ := os.ReadFile(path); emptyKey.Match(raw) {
		t.Fatalf("an empty key is written:\n%s", raw)
	}

	// A malformed or shared one file is refused, naming it.
	bad := peerDir(t)
	writePrivate(t, filepath.Join(bad, PeerTokenFile), "aimem_peer_short\n")
	if _, err := AddHub(writeConfig(t, validConfig), hubRequest("main", bad), p.probe); err == nil ||
		err.Error() != filepath.Join(bad, PeerTokenFile)+" does not hold a peer credential (aimem_peer_ and 64 lowercase hex)" {
		t.Fatalf("malformed: %v", err)
	}
}

// Q1 through hub add: a later one-file hub serves nothing and is told which
// hub does; a later per-operation hub drops its read file, as today.
func TestAddHubReadScopeWithPeer(t *testing.T) {
	// rerun adds each hub again with its unchanged directory, as a refresh
	// does: the serving hub stays, and no line says it moved (return 1 of
	// pull request 348: the refresh of a six-file reader gave the scope to
	// a later one-file hub).
	rerun := func(t *testing.T, path string, dirs [][2]string) {
		t.Helper()
		before, err := LoadConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range dirs {
			r, err := AddHub(path, hubRequest(d[0], d[1]), (&recordProbe{}).probe)
			if err != nil || r.Scope != nil {
				t.Fatalf("hub add %s again: %+v %v", d[0], r.Scope, err)
			}
			c, err := LoadConfig(path)
			if err != nil || c.ReadScope() != before.ReadScope() {
				t.Fatalf("hub add %s again: serving hub %q %v, want %q", d[0], c.ReadScope(), err, before.ReadScope())
			}
		}
	}
	// second is a copy of dir provisioned by another hub.
	second := func(t *testing.T, dir string) string {
		t.Helper()
		other := t.TempDir()
		names, _ := os.ReadDir(dir)
		for _, n := range names {
			raw, err := os.ReadFile(filepath.Join(dir, n.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if n.Name() == HubIDFile {
				raw = []byte(otherHubID + "\n")
			}
			writePrivate(t, filepath.Join(other, n.Name()), string(raw))
		}
		return other
	}
	t.Run("one file after one file", func(t *testing.T) {
		path := writeConfig(t, validConfig)
		a := peerDir(t)
		if _, err := AddHub(path, hubRequest("a", a), (&recordProbe{}).probe); err != nil {
			t.Fatal(err)
		}
		b := second(t, a)
		r, err := AddHub(path, hubRequest("b", b), (&recordProbe{}).probe)
		if err != nil || r.ReadScope != "a" || r.Hub.PeerTokenFile == "" {
			t.Fatalf("%+v %v", r, err)
		}
		rerun(t, path, [][2]string{{"a", a}, {"b", b}})
	})
	t.Run("six after one file", func(t *testing.T) {
		path := writeConfig(t, validConfig)
		a := peerDir(t)
		if _, err := AddHub(path, hubRequest("a", a), (&recordProbe{}).probe); err != nil {
			t.Fatal(err)
		}
		b := second(t, credDir(t))
		r, err := AddHub(path, hubRequest("b", b), (&recordProbe{}).probe)
		if err != nil || r.ReadScope != "a" || r.Hub.ReadTokenFile != "" || r.Hub.RedemptionTokenFile == "" {
			t.Fatalf("%+v %v", r, err)
		}
		rerun(t, path, [][2]string{{"a", a}, {"b", b}})
	})
	t.Run("one file after six with read", func(t *testing.T) {
		path := writeConfig(t, validConfig)
		a := credDir(t)
		if _, err := AddHub(path, hubRequest("a", a), (&recordProbe{}).probe); err != nil {
			t.Fatal(err)
		}
		b := second(t, peerDir(t))
		r, err := AddHub(path, hubRequest("b", b), (&recordProbe{}).probe)
		if err != nil || r.ReadScope != "a" {
			t.Fatalf("%+v %v", r, err)
		}
		c, err := LoadConfig(path)
		if err != nil || c.ReadScope() != "a" {
			t.Fatalf("scope %q %v", c.ReadScope(), err)
		}
		// The refresh: a again with its unchanged six files keeps its
		// read file and the scope, beside a later one-file hub.
		rerun(t, path, [][2]string{{"a", a}, {"b", b}})
		if c, _ := LoadConfig(path); c.AimemHubs[0].ReadTokenFile == "" {
			t.Fatal("the refresh dropped a's read_token_file")
		}
	})
}

// Q2: the move of a per-operation entry to the one file, by config migrate
// with the directory alone.
func TestMovePeerCredential(t *testing.T) {
	sixConfig := func(t *testing.T, dir string) string {
		t.Helper()
		path := writeConfig(t, validConfig)
		if _, err := AddHub(path, hubRequest("main", dir), (&recordProbe{}).probe); err != nil {
			t.Fatal(err)
		}
		return path
	}
	t.Run("moved", func(t *testing.T) {
		dir := credDir(t)
		path := sixConfig(t, dir)
		before, _ := os.ReadFile(path)
		writePrivate(t, filepath.Join(dir, PeerTokenFile), credential(9)+"\n")
		r, err := MigrateConfig(path, MigrateOptions{Now: migrateNow, CredDir: dir})
		if err != nil || !r.Migrated || r.Moved != "main" || r.Backup == "" || len(r.Unused) != 5 || len(r.Missing) != 0 {
			t.Fatalf("%+v %v", r, err)
		}
		c, err := LoadConfig(path)
		want := AimemHub{Name: "main", HubID: testHubID, PeerTokenFile: filepath.Join(dir, PeerTokenFile),
			AimemConfig: AimemConfig{BaseURL: "https://hub.example:8443", TLSTrustMode: "ca_dns", TLSTrustValue: "hub.example"}}
		if err != nil || !reflect.DeepEqual(c.AimemHubs, []AimemHub{want}) {
			t.Fatalf("moved %+v %v", c.AimemHubs, err)
		}
		if raw, _ := os.ReadFile(path); emptyKey.Match(raw) {
			t.Fatalf("an empty key is written:\n%s", raw)
		}
		if kept, _ := os.ReadFile(r.Backup); string(kept) != string(before) {
			t.Fatal("the backup is not the previous file")
		}
		// A rerun changes nothing.
		r, err = MigrateConfig(path, MigrateOptions{Now: migrateNow, CredDir: dir})
		if err != nil || r.Migrated || r.Note != "aimem_hubs[0] already uses "+want.PeerTokenFile {
			t.Fatalf("rerun %+v %v", r, err)
		}
	})
	t.Run("no entry has the hub ID", func(t *testing.T) {
		dir := credDir(t)
		path := sixConfig(t, dir)
		other := peerDir(t)
		writePrivate(t, filepath.Join(other, HubIDFile), otherHubID+"\n")
		before, _ := os.ReadFile(path)
		r, err := MigrateConfig(path, MigrateOptions{Now: migrateNow, CredDir: other})
		if err != nil || r.Migrated || r.Note != "no hub in aimem_hubs has hub_id "+otherHubID+": nothing moved" {
			t.Fatalf("%+v %v", r, err)
		}
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Fatal("the file changed")
		}
	})
	t.Run("no peer file", func(t *testing.T) {
		dir := credDir(t)
		path := sixConfig(t, dir)
		before, _ := os.ReadFile(path)
		r, err := MigrateConfig(path, MigrateOptions{Now: migrateNow, CredDir: dir})
		if err != nil || r.Migrated || r.Note != dir+" holds no aimem-peer.token: no binding moved" {
			t.Fatalf("%+v %v", r, err)
		}
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Fatal("the file changed")
		}
	})
	t.Run("a malformed peer file", func(t *testing.T) {
		dir := credDir(t)
		path := sixConfig(t, dir)
		writePrivate(t, filepath.Join(dir, PeerTokenFile), "x\n")
		before, _ := os.ReadFile(path)
		if _, err := MigrateConfig(path, MigrateOptions{Now: migrateNow, CredDir: dir}); err == nil ||
			!strings.Contains(err.Error(), "does not hold a peer credential") {
			t.Fatalf("malformed: %v", err)
		}
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Fatal("the file changed")
		}
	})
	t.Run("the 0.2.0 block keeps the per-operation files", func(t *testing.T) {
		path := writeConfig(t, legacyConfig)
		dir := peerDir(t)
		r, err := MigrateConfig(path, MigrateOptions{Now: migrateNow, CredDir: dir})
		if err != nil || !r.Migrated {
			t.Fatalf("%+v %v", r, err)
		}
		c, err := LoadConfig(path)
		if err != nil || c.AimemHubs[0].PeerTokenFile != "" || c.AimemHubs[0].TeamReadTokenFile == "" {
			t.Fatalf("%+v %v", c.AimemHubs, err)
		}
	})
}

// The cells of the read scope crossed with the move (the architect's
// break-it on pull request 348): hub a's directory holds the one file, and
// a is moved by config migrate or by hub add. A move that changes the
// serving hub says so; one refused for a later read file names the remedy;
// one that keeps the serving hub says nothing of it.
func TestMoveChangesReadScope(t *testing.T) {
	writeHubs := func(t *testing.T, dir string, b AimemHub) string {
		t.Helper()
		a := AimemHub{Name: "a", HubID: testHubID, AimemConfig: AimemConfig{BaseURL: "https://hub.example:8443",
			TLSTrustMode: "ca_dns", TLSTrustValue: "hub.example", RedemptionTokenFile: filepath.Join(dir, RedemptionTokenFile)},
			TeamRegisterTokenFile: filepath.Join(dir, TeamRegisterTokenFile), TeamReadTokenFile: filepath.Join(dir, TeamReadTokenFile),
			BoardReadTokenFile: filepath.Join(dir, BoardReadTokenFile)}
		hubs := []AimemHub{a, b}
		if b.Name == "b-first" {
			b.Name = "b"
			hubs = []AimemHub{b, a}
		}
		var c map[string]any
		if err := json.Unmarshal([]byte(validConfig), &c); err != nil {
			t.Fatal(err)
		}
		c["aimem_hubs"] = hubs
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		return writeConfig(t, string(raw))
	}
	bPeer := peerHub("b", otherHubID)
	bRead := sixHub("b", otherHubID, true)
	bFirst := sixHub("b-first", otherHubID, true)
	moved := &ScopeMove{From: "b", To: "a"}
	for name, c := range map[string]struct {
		b     AimemHub
		scope *ScopeMove
		after string
		err   string
	}{
		"a six without read, b one file":  {b: bPeer, scope: moved, after: "a"},
		"a six without read, b read file": {b: bRead, err: secondReader},
		"b read file, a six without read": {b: bFirst, after: "b"},
	} {
		for _, how := range []string{"config migrate", "hub add"} {
			t.Run(name+", "+how, func(t *testing.T) {
				dir := peerDir(t)
				path := writeHubs(t, dir, c.b)
				before, _ := os.ReadFile(path)
				var scope *ScopeMove
				var err error
				if how == "config migrate" {
					var r MigrateReport
					r, err = MigrateConfig(path, MigrateOptions{Now: migrateNow, CredDir: dir})
					scope = r.Scope
				} else {
					var r HubReport
					r, err = AddHub(path, hubRequest("a", dir), (&recordProbe{}).probe)
					scope = r.Scope
				}
				if c.err != "" {
					if err == nil || !strings.HasSuffix(err.Error(), c.err) {
						t.Fatalf("got %v, want an error ending %q", err, c.err)
					}
					if after, _ := os.ReadFile(path); string(after) != string(before) {
						t.Fatal("the file changed")
					}
					if how == "config migrate" {
						_, err = MigrateConfig(path, MigrateOptions{Now: migrateNow, CredDir: dir})
					} else {
						_, err = AddHub(path, hubRequest("a", dir), (&recordProbe{}).probe)
					}
					if err == nil || !strings.HasSuffix(err.Error(), c.err) {
						t.Fatalf("second run: got %v, want an error ending %q", err, c.err)
					}
					return
				}
				if err != nil || !reflect.DeepEqual(scope, c.scope) {
					t.Fatalf("scope %+v, %v; want %+v", scope, err, c.scope)
				}
				cfg, err := LoadConfig(path)
				if err != nil || cfg.ReadScope() != c.after {
					t.Fatalf("serving hub %q %v, want %q", cfg.ReadScope(), err, c.after)
				}
				// The same command a second time changes nothing and says
				// nothing of the scope.
				if how == "config migrate" {
					var r MigrateReport
					r, err = MigrateConfig(path, MigrateOptions{Now: migrateNow, CredDir: dir})
					scope = r.Scope
				} else {
					var r HubReport
					r, err = AddHub(path, hubRequest("a", dir), (&recordProbe{}).probe)
					scope = r.Scope
				}
				if err != nil || scope != nil {
					t.Fatalf("second run: %+v %v", scope, err)
				}
				if cfg, err = LoadConfig(path); err != nil || cfg.ReadScope() != c.after {
					t.Fatalf("second run: serving hub %q %v, want %q", cfg.ReadScope(), err, c.after)
				}
			})
		}
	}
	if got := moved.String(); got != "hub a now serves the reservation read scope in place of hub b: the first hub in "+
		"aimem_hubs that can read serves it, and reservations on hub b are no longer read" {
		t.Fatalf("line %q", got)
	}
}
