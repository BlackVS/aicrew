package agent

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/store"
)

func TestHubKeyState(t *testing.T) {
	head := "hub:a.crew\n  owner:   u1\n  client:  claude-code\n  role:    r\n  state:   active\n"
	tail := "  claim:   none\n  origin:  team\nhistory:\n  2026-12-21T10:00:00Z  registered  peer\n"
	for line, want := range map[string]string{
		"  key:     gen 1":                   keyStateKeyed,
		"  key:     gen 12":                  keyStateKeyed,
		"  key:     none":                    keyStateNotKeyed,
		"  key:     revoked":                 keyStateNotKeyed,
		"  key:     gen 0":                   keyStateUnknown,
		"  key:     gen 01":                  keyStateUnknown,
		"  key:     gen -1":                  keyStateUnknown,
		"  key:     gen +1":                  keyStateUnknown,
		"  key:     gen":                     keyStateUnknown,
		"  key:     none ":                   keyStateUnknown,
		"  key:     none\r":                  keyStateUnknown,
		"  key:    none":                     keyStateUnknown,
		"   key:     none":                   keyStateUnknown,
		"\tkey:     none":                    keyStateUnknown,
		"  key:     None":                    keyStateUnknown,
		"  key:     disabled":                keyStateUnknown,
		"  key:     none (x)":                keyStateUnknown,
		"  keys:    none":                    keyStateUnknown,
		"":                                   keyStateUnknown,
		"  key:     gen 1\n  key:     gen 1": keyStateUnknown,
		"  key:     none\n  key:     gen 2":  keyStateUnknown,
	} {
		out := head + line + "\n" + tail
		if line == "" {
			out = head + tail
		}
		if got := hubKeyState(out); got != want {
			t.Errorf("%q: %s, want %s", line, got, want)
		}
	}
	if got := hubKeyState(""); got != keyStateUnknown {
		t.Errorf("empty output: %s", got)
	}
}

func writeSettings(t *testing.T, home, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDenyRuleState(t *testing.T) {
	both := `{"permissions":{"deny":["Read(/creds/**)","Read(/aimem/names/**)","Edit(/aimem/names/**)"]}}`
	for _, tc := range []struct{ name, content, want string }{
		{"both rules", both, statePresent},
		{"both rules, other order", `{"permissions":{"deny":["Edit(/aimem/names/**)","Read(/aimem/names/**)"]}}`, statePresent},
		{"only read", `{"permissions":{"deny":["Read(/aimem/names/**)"]}}`, stateAbsent},
		{"only edit", `{"permissions":{"deny":["Edit(/aimem/names/**)"]}}`, stateAbsent},
		{"another spelling", `{"permissions":{"deny":["Read(/aimem/names/*)","Edit(/aimem/names/**)"]}}`, stateAbsent},
		{"a trailing space", `{"permissions":{"deny":["Read(/aimem/names/**) ","Edit(/aimem/names/**)"]}}`, stateAbsent},
		{"escaped, the same string", `{"permissions":{"deny":["Read(\/aimem\/names\/**)","Edit(\u002faimem/names/**)"]}}`, statePresent},
		{"in allow, not deny", `{"permissions":{"allow":["Read(/aimem/names/**)","Edit(/aimem/names/**)"]}}`, stateAbsent},
		{"empty deny", `{"permissions":{"deny":[]}}`, stateAbsent},
		{"no deny", `{"permissions":{}}`, stateAbsent},
		{"no permissions", `{"env":{}}`, stateAbsent},
		{"empty object", `{}`, stateAbsent},
		{"deny null", `{"permissions":{"deny":null}}`, stateUnreadable},
		{"deny a string", `{"permissions":{"deny":"Read(/aimem/names/**)"}}`, stateUnreadable},
		{"deny with a number", `{"permissions":{"deny":["Read(/aimem/names/**)","Edit(/aimem/names/**)",1]}}`, stateUnreadable},
		{"deny with a null", `{"permissions":{"deny":["Read(/aimem/names/**)","Edit(/aimem/names/**)",null]}}`, stateUnreadable},
		{"deny with a null, spaced", `{"permissions":{"deny":["Read(/aimem/names/**)","Edit(/aimem/names/**)", null ]}}`, stateUnreadable},
		{"deny with an empty string", `{"permissions":{"deny":["Read(/aimem/names/**)","Edit(/aimem/names/**)",""]}}`, stateUnreadable},
		{"deny with an object", `{"permissions":{"deny":["Read(/aimem/names/**)","Edit(/aimem/names/**)",{}]}}`, stateUnreadable},
		{"deny with a list", `{"permissions":{"deny":["Read(/aimem/names/**)","Edit(/aimem/names/**)",["x"]]}}`, stateUnreadable},
		{"one rule and a null", `{"permissions":{"deny":["Read(/aimem/names/**)",null]}}`, stateUnreadable},
		{"permissions a list", `{"permissions":["deny"]}`, stateUnreadable},
		{"permissions null", `{"permissions":null}`, stateUnreadable},
		{"top a list", `[]`, stateUnreadable},
		{"null", `null`, stateUnreadable},
		{"not JSON", `{"permissions":`, stateUnreadable},
		{"empty file", ``, stateUnreadable},
		{"over 64 KiB", both[:len(both)-1] + `,"pad":"` + strings.Repeat("x", maxSettings) + `"}`, stateUnreadable},
	} {
		home := t.TempDir()
		writeSettings(t, home, tc.content)
		if got, _ := denyRuleState(home); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
	home := t.TempDir()
	if got, _ := denyRuleState(home); got != stateAbsent {
		t.Errorf("no settings file: %s", got)
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude", "settings.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got, _ := denyRuleState(home); got != stateUnreadable {
		t.Errorf("settings.json a directory: %s", got)
	}
	exact := t.TempDir()
	prefix := `{"permissions":{"deny":["Read(/aimem/names/**)","Edit(/aimem/names/**)"]},"pad":"`
	writeSettings(t, exact, prefix+strings.Repeat("x", maxSettings-len(prefix)-2)+`"}`)
	if fi, _ := os.Stat(filepath.Join(exact, ".claude", "settings.json")); fi.Size() != maxSettings {
		t.Fatalf("the bound's file is %d bytes", fi.Size())
	}
	if got, _ := denyRuleState(exact); got != statePresent {
		t.Errorf("exactly 64 KiB: %s", got)
	}
}

func TestKeyFileState(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "a.key")
	if got := keyFileState(f); got != stateAbsent {
		t.Errorf("absent: %s", got)
	}
	if err := os.WriteFile(f, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := keyFileState(f); got != statePresent {
		t.Errorf("a file: %s", got)
	}
	d := filepath.Join(dir, "d.key")
	if err := os.Mkdir(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := keyFileState(d); got != stateUnreadable {
		t.Errorf("a directory: %s", got)
	}
	l := filepath.Join(dir, "l.key")
	if err := os.Symlink(f, l); err != nil {
		if runtime.GOOS == "windows" {
			t.Log("no symbolic link here:", err)
			return
		}
		t.Fatal(err)
	}
	if got := keyFileState(l); got != stateUnreadable {
		t.Errorf("a link: %s", got)
	}
}

// fakeNames records the owner commands the engine runs.
type fakeNames struct {
	show    string
	showErr error
	keyErr  error
	bindErr error
	calls   []string
}

func (f *fakeNames) HubNameShow(_ context.Context, name string) (string, error) {
	f.calls = append(f.calls, "show "+name)
	return f.show, f.showErr
}

func (f *fakeNames) HubNameKey(_ context.Context, name, keyFile string) error {
	f.calls = append(f.calls, "key "+name+" "+filepath.Base(keyFile))
	if f.keyErr == nil {
		return os.WriteFile(keyFile, []byte("aimem hub key\n"), 0o600)
	}
	return f.keyErr
}

func (f *fakeNames) HubNameBind(_ context.Context, name, keyFile, dir string) error {
	f.calls = append(f.calls, "bind "+name+" "+filepath.Base(keyFile)+" "+filepath.Base(dir))
	return f.bindErr
}

const denyBoth = `{"permissions":{"deny":["Read(/aimem/names/**)","Edit(/aimem/names/**)"]}}`

func nameEngine(t *testing.T, home, client string, names HubNames) (*Engine, *lockedBuffer) {
	t.Helper()
	logs := &lockedBuffer{}
	e := &Engine{Cfg: Config{Home: home}, NameClient: client, Names: names,
		Log: slog.New(slog.NewTextHandler(logs, nil))}
	return e, logs
}

// The guard's table (task R4's description): D, K and H, and the client.
func TestKeyAndBindGuard(t *testing.T) {
	const name = "worker.crew"
	show := func(key string) string {
		return "hub:worker.crew\n  state:   active\n  key:     " + key + "\n  claim:   none\n"
	}
	for _, tc := range []struct {
		name     string
		client   string
		settings string // "" for none
		keyFile  string // "file", "dir" or ""
		show     string
		showErr  error
		keyErr   error
		bindErr  error
		want     []string
		log      string
	}{
		{name: "D absent", client: "claude", keyFile: "file", want: nil, log: "wait for the home's deny rule"},
		{name: "D only one rule", client: "claude", settings: `{"permissions":{"deny":["Read(/aimem/names/**)"]}}`, want: nil, log: "wait for the home's deny rule"},
		{name: "D unreadable", client: "claude", settings: `{"permissions":"x"}`, want: nil, log: "cannot be read"},
		{name: "K absent", client: "claude", settings: denyBoth, want: []string{"key worker.crew worker.crew.key", "bind worker.crew worker.crew.key home"}, log: "is bound"},
		{name: "K present, keyed", client: "claude", settings: denyBoth, keyFile: "file", show: show("gen 3"),
			want: []string{"show worker.crew", "bind worker.crew worker.crew.key home"}, log: "the hub holds the hub name's key; it is kept"},
		{name: "K present, none", client: "claude", settings: denyBoth, keyFile: "file", show: show("none"),
			want: []string{"show worker.crew", "key worker.crew worker.crew.key", "bind worker.crew worker.crew.key home"}, log: "the hub holds no key for the hub name; a new key is made"},
		{name: "K present, revoked", client: "claude", settings: denyBoth, keyFile: "file", show: show("revoked"),
			want: []string{"show worker.crew", "key worker.crew worker.crew.key", "bind worker.crew worker.crew.key home"}, log: "the hub holds no key for the hub name; a new key is made"},
		{name: "K present, unknown line", client: "claude", settings: denyBoth, keyFile: "file", show: show("gen 03"),
			want: []string{"show worker.crew", "bind worker.crew worker.crew.key home"}, log: "could not be checked"},
		{name: "K present, show failed", client: "claude", settings: denyBoth, keyFile: "file", show: show("none"), showErr: errors.New("aimem names hub failed: timeout"),
			want: []string{"show worker.crew", "bind worker.crew worker.crew.key home"}, log: "could not be checked"},
		{name: "K a directory", client: "claude", settings: denyBoth, keyFile: "dir", want: nil, log: "not a regular file"},
		{name: "bind failed", client: "claude", settings: denyBoth, keyFile: "file", show: show("gen 1"), bindErr: errors.New("aimem names bind failed: refused"),
			want: []string{"show worker.crew", "bind worker.crew worker.crew.key home"}, log: "is not bound"},
		{name: "key failed", client: "claude", settings: denyBoth, keyErr: errors.New("aimem names hub failed: refused"),
			want: []string{"key worker.crew worker.crew.key"}, log: "key was not made"},
		{name: "opencode", client: "opencode", settings: denyBoth, want: nil, log: "do not bind this client's tools"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), "home")
			if err := os.MkdirAll(home, 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.settings != "" {
				writeSettings(t, home, tc.settings)
			}
			k := NameKeyFile(home, name)
			if err := os.MkdirAll(filepath.Dir(k), 0o700); err != nil {
				t.Fatal(err)
			}
			switch tc.keyFile {
			case "file":
				if err := os.WriteFile(k, []byte("old key"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "dir":
				if err := os.Mkdir(k, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			f := &fakeNames{show: tc.show, showErr: tc.showErr, keyErr: tc.keyErr, bindErr: tc.bindErr}
			e, logs := nameEngine(t, home, tc.client, f)
			e.keyAndBind(context.Background(), name, &HubNameRecord{})
			if !slices.Equal(f.calls, tc.want) {
				t.Fatalf("calls %q, want %q", f.calls, tc.want)
			}
			if !strings.Contains(logs.String(), tc.log) {
				t.Fatalf("log lacks %q:\n%s", tc.log, logs)
			}
			if tc.keyFile == "file" && !slices.Contains(tc.want, "key worker.crew worker.crew.key") {
				if raw, _ := os.ReadFile(k); string(raw) != "old key" {
					t.Fatalf("a kept key was changed: %q", raw)
				}
			}
			if strings.Contains(logs.String(), "old key") || strings.Contains(logs.String(), "aimem hub key") {
				t.Fatalf("the log carries a key:\n%s", logs)
			}
		})
	}
}

// A notice of the guard is said once per run, whatever the number of
// resumes.
func TestKeyAndBindNoticeOnce(t *testing.T) {
	home := t.TempDir()
	e, logs := nameEngine(t, home, "claude", &fakeNames{})
	for i := 0; i < 3; i++ {
		e.keyAndBind(context.Background(), "worker.crew", &HubNameRecord{})
	}
	if n := strings.Count(logs.String(), "wait for the home's deny rule"); n != 1 {
		t.Fatalf("the notice was logged %d times:\n%s", n, logs)
	}
}

// fakeNamer answers the ensure route.
type fakeNamer struct {
	CrewAPI
	answer TeamName
	err    error
	calls  []string
}

func (f *fakeNamer) TeamName(_ context.Context, token, client string) (TeamName, error) {
	f.calls = append(f.calls, client)
	return f.answer, f.err
}

func TestEnsureNameOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		client string
		answer TeamName
		err    error
		log    string
		once   bool
		keyed  bool
	}{
		{name: "unsupported", client: "claude", err: &Refusal{Status: 409, Code: "team_names_unsupported", NextAction: "upgrade the hub"},
			log: "goes on without a hub name", once: true},
		{name: "no credential", client: "claude", err: &Refusal{Status: 409, Code: "team_names_no_credential"}, log: "goes on without a hub name", once: true},
		{name: "older aicrewd", client: "claude", err: &Refusal{Status: 404, Code: "not_found"}, log: "next_action=\"The operator upgrades aicrewd", once: true},
		{name: "older aicrewd with an action", client: "claude", err: &Refusal{Status: 404, Code: "not_found", NextAction: "its own step"},
			log: "next_action=\"its own step\"", once: true},
		{name: "outcome unknown", client: "claude", err: &Refusal{Status: 503, Code: "name_outcome_unknown", Retryable: true, NextAction: "repeat"},
			log: "code=name_outcome_unknown"},
		{name: "redemption unknown", client: "claude", err: &Refusal{Status: 409, Code: "redemption_unknown"}, log: "code=redemption_unknown"},
		{name: "rate limited", client: "claude", err: &Refusal{Status: 429, Code: "rate_limited", Retryable: true}, log: "code=rate_limited"},
		{name: "no answer", client: "claude", err: &TransportError{Err: errors.New("timeout")}, log: "ensures it again"},
		{name: "not a name", client: "claude", answer: TeamName{Name: "../x", Address: "hub:../x", State: "active"}, log: "not one"},
		{name: "empty name", client: "claude", answer: TeamName{State: "active"}, log: "not one"},
		{name: "a name", client: "claude", answer: TeamName{Name: "worker.crew", Address: "hub:worker.crew", State: "active", Created: true},
			log: "the hub name is ensured", keyed: true},
		{name: "opencode", client: "opencode", answer: TeamName{Name: "worker.crew", Address: "hub:worker.crew", State: "active"},
			log: "do not bind this client's tools"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			writeSettings(t, home, denyBoth)
			names := &fakeNames{}
			e, logs := nameEngine(t, home, tc.client, names)
			crew := &fakeNamer{answer: tc.answer, err: tc.err}
			e.Crew = crew
			e.ensureName(context.Background())
			e.ensureName(context.Background())
			if !slices.Equal(crew.calls, []string{tc.client, tc.client}) {
				t.Fatalf("the route was asked %q", crew.calls)
			}
			if n := strings.Count(logs.String(), tc.log); n == 0 || (tc.once && n != 1) {
				t.Fatalf("%q logged %d times:\n%s", tc.log, n, logs)
			}
			if keyed := slices.Contains(names.calls, "key worker.crew worker.crew.key"); keyed != tc.keyed {
				t.Fatalf("aimem calls %q", names.calls)
			}
		})
	}
	e, _ := nameEngine(t, t.TempDir(), "", &fakeNames{})
	crew := &fakeNamer{}
	e.Crew = crew
	e.ensureName(context.Background())
	if len(crew.calls) != 0 {
		t.Fatal("an engine without a client asked the route")
	}
}

// countingCrew counts the ensures of a real crew client.
type countingCrew struct {
	*Crew
	ensures int
}

func (c *countingCrew) TeamName(ctx context.Context, token, client string) (TeamName, error) {
	c.ensures++
	return c.Crew.TeamName(ctx, token, client)
}

// Against aicrewd: one ensure per entry and resume, none on a refresh. A hub
// that cannot ensure names (here: no peer credential) leaves the start and
// the resumes as they were, and the notice is said once across a start and
// two resumes.
func TestStartWithoutHubNames(t *testing.T) {
	c := setupCrewWith(t, crewOptions{role: store.RoleWorker, steps: true})
	ctx := context.Background()
	e := c.engine(t)
	crew := &countingCrew{Crew: e.Crew.(*Crew)}
	e.Crew = crew
	e.NameClient = "claude"
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if crew.ensures != 1 {
		t.Fatalf("%d ensures after the entry", crew.ensures)
	}
	if err := e.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if crew.ensures != 1 {
		t.Fatalf("%d ensures after a refresh", crew.ensures)
	}
	for i := 0; i < 2; i++ {
		if err := e.resume(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if crew.ensures != 3 {
		t.Fatalf("%d ensures after two resumes", crew.ensures)
	}
	logs := c.logs.String()
	if n := strings.Count(logs, "goes on without a hub name"); n != 1 {
		t.Fatalf("the notice was logged %d times:\n%s", n, logs)
	}
	if !strings.Contains(logs, "code=team_names_no_credential") {
		t.Fatalf("log:\n%s", logs)
	}
	if strings.Index(logs, "in session") > strings.Index(logs, "goes on without a hub name") {
		t.Fatalf("the refusal is not logged after the entry:\n%s", logs)
	}
	c.noSecrets(t, e.token)
	if err := e.Leave(ctx); err != nil {
		t.Fatal(err)
	}
}
