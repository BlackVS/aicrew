package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/agent"
)

func noEngine(agent.Config, *slog.Logger) (*agent.Engine, error) {
	panic("no engine should be built")
}

// noEnv is an environment with no variable set.
func noEnv(string) string { return "" }

func TestUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"session"}, {"run"}, {"session", "start"}, {"session", "start", "-home"},
		{"session", "start", "-home", "x", "extra"}} {
		var out, errb bytes.Buffer
		if code := run(context.Background(), args, &out, &errb, noEngine, noEnv); code != exitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func TestBadConfigAndStatus(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"session", "start", "-home", t.TempDir()}, &out, &errb, noEngine, noEnv); code != exitFailed {
		t.Fatalf("a home without agent.json: exit %d", code)
	}
	home := t.TempDir()
	cfg := `{"aicrew": {"url": "https://aicrew.example", "tls_trust_mode": "ca_dns", "tls_trust_value": "aicrew.example",
		"agent_id": "agent-1", "team_id": "team-1", "aimem_command": "aimem-not-installed-here"}}`
	if err := os.WriteFile(filepath.Join(home, "agent.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := run(context.Background(), []string{"session", "status", "-home", home}, &out, &errb, noEngine, noEnv); code != exitOK ||
		!strings.Contains(out.String(), `"session": null`) {
		t.Fatalf("status without a session: exit %d, %s", code, out.String())
	}
	if code := run(context.Background(), []string{"session", "fly", "-home", home}, &out, &errb, noEngine, noEnv); code != exitUsage {
		t.Fatalf("an unknown verb: exit %d", code)
	}
}

// session start says, before it enters the session, that it starts no
// client, and names the command that does for this home (01a126f4-a256).
// Stdout carries only AIMEM_TEAM_SESSION, as before.
func TestSessionStartNamesTheRunCommand(t *testing.T) {
	home := t.TempDir()
	cfg := `{"clients": ["opencode"], "aicrew": {"url": "https://aicrew.example", "tls_trust_mode": "ca_dns",
		"tls_trust_value": "aicrew.example", "agent_id": "agent-1", "team_id": "team-1", "aimem_command": "aimem-not-installed-here"}}`
	if err := os.WriteFile(filepath.Join(home, "agent.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	failing := func(agent.Config, *slog.Logger) (*agent.Engine, error) { return nil, errors.New("no hub in this test") }
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"session", "start", "-home", home}, &out, &errb, failing, noEnv); code != exitFailed {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(errb.String(), "starts no client") ||
		!strings.Contains(errb.String(), "run instead: "+must(agent.StartCommand(home, []string{"opencode"}))+"\n") || out.Len() != 0 {
		t.Fatalf("stdout %q, stderr %q", out.String(), errb.String())
	}
}

func TestFinishCodes(t *testing.T) {
	log := slog.New(slog.NewTextHandler(new(bytes.Buffer), nil))
	if finish(log, nil) != exitOK || finish(log, &agent.WorkOutstanding{NextAction: "x"}) != exitWorkKept ||
		finish(log, agent.ErrSessionEnded) != exitFailed {
		t.Fatal("exit codes")
	}
}

// launcherEnv is the environment a client started by `run` sees.
func launcherEnv(home string) func(string) string {
	return func(k string) string {
		switch k {
		case agent.SessionEnv:
			return filepath.Join(home, "aimem", "aicrew-sessions", "s.json")
		case agent.HomeEnv:
			return home
		}
		return ""
	}
}

// snapshot reads every file under dir, by relative path.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		files[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// TestRefusedInsideLauncher: session start, session leave and run, invoked
// from inside a client that run started, exit 2 with the next action before
// reading the home or building an engine, so the launcher's session is
// untouched (pilot P6). Status stays allowed, and an environment with only
// one of the two variables is not a launched client.
func TestRefusedInsideLauncher(t *testing.T) {
	home := t.TempDir()
	cfg := `{"aicrew": {"url": "https://aicrew.example", "tls_trust_mode": "ca_dns", "tls_trust_value": "aicrew.example",
		"agent_id": "agent-1", "team_id": "team-1", "aimem_command": "aimem-not-installed-here"}}`
	if err := os.MkdirAll(filepath.Join(home, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"agent.json": cfg, filepath.Join("state", "marker"): "the launcher's"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before := snapshot(t, home)
	env := launcherEnv(home)
	check := func(name string, code int, stderr string) {
		t.Helper()
		if code != exitUsage || !strings.Contains(stderr, "refused inside a client started by aicrew-agent run") ||
			!strings.Contains(stderr, "next: use aicrew-agent inbox") {
			t.Errorf("%s: exit %d, %q", name, code, stderr)
		}
	}
	for _, verb := range []string{"start", "leave"} {
		var out, errb bytes.Buffer
		code := run(context.Background(), []string{"session", verb, "-home", home}, &out, &errb, noEngine, env)
		check("session "+verb, code, errb.String())
		if out.Len() != 0 {
			t.Errorf("session %s wrote %q", verb, out.String())
		}
	}
	var errb bytes.Buffer
	stdio := agent.Stdio{In: strings.NewReader(""), Out: new(bytes.Buffer), Err: &errb}
	check("run", runClient(context.Background(), []string{"-client", "claude", "-home", home}, stdio, nil, noEngine, env),
		errb.String())
	if after := snapshot(t, home); len(after) != len(before) {
		t.Fatalf("the home changed: %v", after)
	} else {
		for k, v := range before {
			if after[k] != v {
				t.Fatalf("%s changed", k)
			}
		}
	}

	var out bytes.Buffer
	errb.Reset()
	if code := run(context.Background(), []string{"session", "status", "-home", home}, &out, &errb, noEngine, env); code != exitOK {
		t.Errorf("status inside a launched client: exit %d, %s", code, errb.String())
	}
	for _, only := range []string{agent.SessionEnv, agent.HomeEnv} {
		one := func(k string) string {
			if k == only {
				return env(k)
			}
			return ""
		}
		errb.Reset()
		code := run(context.Background(), []string{"session", "start", "-home", t.TempDir()}, &out, &errb, noEngine, one)
		if code != exitFailed || strings.Contains(errb.String(), "refused inside") {
			t.Errorf("only %s set: exit %d, %s", only, code, errb.String())
		}
	}
}

// Inside a client run started, `session status` needs no --home: it prints
// the role and the team's projects the launcher recorded (3a4b).
func TestStatusInsideTheClientShowsRoleAndProjects(t *testing.T) {
	home := t.TempDir()
	cfg := `{"host": {"threads": 1}, "aicrew": {"url": "https://aicrew.example", "tls_trust_mode": "ca_dns", "tls_trust_value": "aicrew.example",
		"agent_id": "agent-1", "team_id": "team-1", "aimem_command": "aimem-not-installed-here", "aimem_hub": "main"}}`
	if err := os.WriteFile(filepath.Join(home, "agent.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	record := `{"version": 1, "agent_id": "agent-1", "team_id": "team-1", "session_id": "sess-1", "role": "coordinator"}`
	if err := errors.Join(os.MkdirAll(filepath.Join(home, "state"), 0o700),
		os.WriteFile(filepath.Join(home, "state", "aicrew-session.json"), []byte(record), 0o600)); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"session", "status"}, &out, &errb, noEngine, launcherEnv(home)); code != exitOK ||
		!strings.Contains(out.String(), `"role": "coordinator"`) || !strings.Contains(out.String(), `"team": null`) ||
		!strings.Contains(out.String(), "not recorded yet") || !strings.Contains(out.String(), `"threads": 1`) {
		t.Fatalf("status before a team record: exit %d, %s %s", code, out.String(), errb.String())
	}
	var rec agent.TeamRecord
	if err := json.Unmarshal([]byte(`{"hub_alias": "main", "projects": [
		{"hub_id": "hub-1", "project_id": "aicrew", "repository": {"kind": "github", "url": "https://github.com/example/aicrew.git", "access": "write"}},
		{"hub_id": "hub-1", "project_id": "docs", "repository": null}]}`), &rec); err != nil {
		t.Fatal(err)
	}
	if err := agent.SaveTeam(home, rec); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := run(context.Background(), []string{"session", "status"}, &out, &errb, noEngine, launcherEnv(home)); code != exitOK {
		t.Fatalf("status: exit %d, %s", code, errb.String())
	}
	var view struct {
		Role string            `json:"role"`
		Team *agent.TeamRecord `json:"team"`
	}
	if err := json.Unmarshal(out.Bytes(), &view); err != nil || view.Role != "coordinator" || view.Team == nil ||
		view.Team.HubAlias != "main" || len(view.Team.Projects) != 2 || view.Team.Projects[0].ProjectID != "aicrew" ||
		view.Team.Projects[0].Repository == nil || view.Team.Projects[0].Repository.Access != "write" ||
		view.Team.Projects[1].ProjectID != "docs" || view.Team.Projects[1].Repository != nil {
		t.Fatalf("status: %v %s", err, out.String())
	}
	// Outside a client, --home is still required.
	if code := run(context.Background(), []string{"session", "status"}, &out, &errb, noEngine, noEnv); code != exitUsage {
		t.Fatalf("status with no home: exit %d", code)
	}
}

// serve runs only a home in turns mode, and run only one that is not: an
// interactive client in a turns home would have no Stop hook to wake it.
// Each names the command that fits, and neither builds a session.
func TestServeAndRunNeedTheirMode(t *testing.T) {
	home := t.TempDir()
	write := func(mode string) {
		t.Helper()
		cfg := `{"wake": {"mode": "` + mode + `"}, "aicrew": {"url": "https://aicrew.example", "tls_trust_mode": "ca_dns",
			"tls_trust_value": "aicrew.example", "agent_id": "agent-1", "team_id": "team-1", "client_command": "/bin/true",
			"aimem_command": "aimem-not-installed-here"}}`
		if err := os.WriteFile(filepath.Join(home, "agent.json"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	built := 0
	build := func(cfg agent.Config, log *slog.Logger) (*agent.Engine, error) {
		built++
		return &agent.Engine{Cfg: cfg, Log: log}, nil
	}
	write(agent.WakeStopHook)
	var errb bytes.Buffer
	if code := serveHome(context.Background(), []string{"-home", home}, &errb, nil, build, noEnv); code != exitUsage ||
		!strings.Contains(errb.String(), "--wake turns") {
		t.Errorf("serve on a stop-hook home: exit %d, %s", code, errb.String())
	}
	write(agent.WakeTurns)
	errb.Reset()
	stdio := agent.Stdio{In: strings.NewReader(""), Out: new(bytes.Buffer), Err: &errb}
	if code := runClient(context.Background(), []string{"-client", "claude", "-home", home}, stdio, nil, build, noEnv); code != exitUsage ||
		!strings.Contains(errb.String(), "`aicrew-agent serve` for the home") || !strings.Contains(errb.String(), "`aicrew-agent join --wake stop-hook` for the home") {
		t.Errorf("run on a turns home: exit %d, %s", code, errb.String())
	}
	if built != 1 {
		t.Errorf("%d engines built, want only serve's, which refuses before its session", built)
	}
	errb.Reset()
	if code := serveHome(context.Background(), []string{"-home", home}, &errb, nil, build, launcherEnv(home)); code != exitUsage ||
		!strings.Contains(errb.String(), "refused inside") {
		t.Errorf("serve inside a client: exit %d, %s", code, errb.String())
	}
}

// #324, external review 1, B1: serve and run read the wake mode of a home
// whose configuration they loaded, so agent.json absent at that read (the
// moment of a replace) is an error at exit 1, which a service restarts:
// never stop-hook mode, which made serve run without its lock or exit 2,
// and made run start an interactive client in a turns home.
func TestStartReadsTheWakeModeOfAJoinedHome(t *testing.T) {
	home := t.TempDir()
	cfg := `{"wake": {"mode": "turns"}, "aicrew": {"url": "https://aicrew.example", "tls_trust_mode": "ca_dns",
		"tls_trust_value": "aicrew.example", "agent_id": "agent-1", "team_id": "team-1", "client_command": "/bin/true",
		"aimem_command": "aimem-not-installed-here"}}`
	doc := filepath.Join(home, "agent.json")
	old := configLoaded
	configLoaded = func(string) { os.Remove(doc) }
	t.Cleanup(func() { configLoaded = old })
	built := 0
	build := func(cfg agent.Config, log *slog.Logger) (*agent.Engine, error) {
		built++
		return &agent.Engine{Cfg: cfg, Log: log}, nil
	}

	os.WriteFile(doc, []byte(cfg), 0o600)
	var errb bytes.Buffer
	// It stops at serve's own read, before the serve lock ("configuration
	// refused"), not later in ServeHome ("stopped") after skipping the lock.
	if code := serveHome(context.Background(), []string{"-home", home}, &errb, nil, build, noEnv); code != exitFailed ||
		!strings.Contains(errb.String(), "configuration refused") || !strings.Contains(errb.String(), "agent.json is missing") ||
		strings.Contains(errb.String(), "msg=stopped") || strings.Contains(errb.String(), "--wake turns") {
		t.Errorf("serve, absent at its read: exit %d, %s", code, errb.String())
	}

	os.WriteFile(doc, []byte(cfg), 0o600)
	errb.Reset()
	built = 0
	stdio := agent.Stdio{In: strings.NewReader(""), Out: new(bytes.Buffer), Err: &errb}
	if code := runClient(context.Background(), []string{"-client", "claude", "-home", home}, stdio, nil, build, noEnv); code != exitFailed ||
		!strings.Contains(errb.String(), "agent.json is missing") || built != 0 {
		t.Errorf("run, absent at its read: exit %d, %d engines, %s", code, built, errb.String())
	}
}
