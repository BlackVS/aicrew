package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/agent"
	"github.com/BlackVS/aicrew/internal/service"
)

// fakeServiceManager is a service manager in memory whose service holds
// the home's serve lock while it runs.
type fakeServiceManager struct {
	installed map[string]service.Spec
	running   map[string]func()
	noLogin   bool // Start answers as launchd does with no login session
}

func (f *fakeServiceManager) Kind() string { return "fake" }
func (f *fakeServiceManager) Install(_ context.Context, s service.Spec) error {
	f.installed[s.Name] = s
	return nil
}
func (f *fakeServiceManager) Hold(_ context.Context, name string) error {
	s := f.installed[name]
	s.Held = true
	f.installed[name] = s
	return nil
}
func (f *fakeServiceManager) Start(_ context.Context, name string) error {
	if f.noLogin {
		return service.ErrNoLoginSession
	}
	if _, ok := f.running[name]; ok {
		return nil
	}
	release, err := service.HoldServe(f.installed[name].Home)
	if err != nil {
		return err
	}
	f.running[name] = release
	return nil
}
func (f *fakeServiceManager) Stop(_ context.Context, name string) error {
	if r := f.running[name]; r != nil {
		r()
	}
	delete(f.running, name)
	return nil
}
func (f *fakeServiceManager) Remove(ctx context.Context, name string) error {
	delete(f.installed, name)
	return nil
}
func (f *fakeServiceManager) State(_ context.Context, name string) (bool, bool, error) {
	_, i := f.installed[name]
	_, r := f.running[name]
	return i, r, nil
}
func (f *fakeServiceManager) Notes(context.Context) []string { return nil }
func (f *fakeServiceManager) OrphansServe() bool             { return false }

// useFakeServices puts the commands on a fake manager and registry.
func useFakeServices(t *testing.T) *fakeServiceManager {
	t.Helper()
	f := &fakeServiceManager{installed: map[string]service.Spec{}, running: map[string]func(){}}
	reg := service.Registry{Path: filepath.Join(t.TempDir(), "services.json")}
	oldM, oldX := newServiceManager, serviceExecutable
	newServiceManager = func(func(string) string) (*service.Manager, error) {
		return &service.Manager{Backend: f, Registry: reg}, nil
	}
	serviceExecutable = func() (string, error) { return "/opt/bin/aicrew-agent", nil }
	t.Cleanup(func() {
		for _, r := range f.running {
			r()
		}
		newServiceManager, serviceExecutable = oldM, oldX
	})
	return f
}

// turnsHome is a linked agent home in the given wake mode.
func turnsHome(t *testing.T, label, mode string) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), label)
	if err := os.MkdirAll(filepath.Join(home, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"label": "` + label + `", "wake": {"mode": "` + mode + `"}, "aicrew": {"url": "https://aicrew.example",
		"tls_trust_mode": "ca_dns", "tls_trust_value": "aicrew.example", "agent_id": "agent-1", "team_id": "team-1"}}`
	if err := os.WriteFile(filepath.Join(home, "agent.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func pathEnv(k string) string {
	if k == "PATH" {
		return "/usr/bin:/opt/bin"
	}
	return ""
}

// The service command installs, reports, stops and starts a turns home's
// service, refuses a stop-hook home, and acts on every registered home with
// --all.
func TestServiceCommand(t *testing.T) {
	ctx := context.Background()
	f := useFakeServices(t)
	home := turnsHome(t, "sol", agent.WakeTurns)
	name := service.Name(home, "sol")
	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := serviceCmd(ctx, args, &out, &errb, pathEnv)
		return code, out.String(), errb.String()
	}
	for _, args := range [][]string{{}, {"bogus", "--home", home}, {"status"}, {"status", "--home", home, "--all"},
		{"install", "--all"}, {"status", "--home", home, "extra"}} {
		if code, _, errb := run(args...); code != exitUsage || !strings.Contains(errb, "usage: aicrew-agent service") {
			t.Errorf("%q: exit %d %s", args, code, errb)
		}
	}
	if code, out, _ := run("status", "--home", home); code != exitOK || out != name+": not installed (fake, "+home+")\n" {
		t.Fatalf("status before install: %d %q", code, out)
	}
	code, out, errb := run("install", "--home", home)
	if code != exitOK || !strings.HasPrefix(out, name+": running, pid ") {
		t.Fatalf("install: %d %q %s", code, out, errb)
	}
	s := f.installed[name]
	if s.Exe != "/opt/bin/aicrew-agent" || s.Path != "/usr/bin:/opt/bin" || s.Label != "sol" ||
		strings.Join(s.Args, " ") != "serve --home "+home+" --log "+service.LogPath(home) {
		t.Fatalf("spec %+v", s)
	}
	if code, out, _ := run("stop", "--home", home); code != exitOK || out != name+": stopped by a person (fake, "+home+")\n" {
		t.Fatalf("stop: %d %q", code, out)
	}
	other := turnsHome(t, "opus", agent.WakeTurns)
	if code, _, errb := run("install", "--home", other); code != exitOK {
		t.Fatal(errb)
	}
	code, out, _ = run("restart", "--all", "--json")
	var sts []service.Status
	if code != exitOK || json.Unmarshal([]byte(out), &sts) != nil || len(sts) != 2 || !sts[0].Active || !sts[1].Active {
		t.Fatalf("restart --all: %d %s", code, out)
	}
	if code, out, _ := run("stop", "--all"); code != exitOK || strings.Count(out, ": stopped by a person (") != 2 {
		t.Fatalf("stop --all: %d %q", code, out)
	}
	if code, out, _ := run("uninstall", "--home", other); code != exitOK || !strings.Contains(out, ": not installed (") {
		t.Fatalf("uninstall: %d %q", code, out)
	}
	if code, out, _ := run("status", "--all"); code != exitOK || strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, name) {
		t.Fatalf("status --all after an uninstall: %d %q", code, out)
	}

	hook := turnsHome(t, "hook", agent.WakeStopHook)
	if code, _, errb := run("install", "--home", hook); code != exitFailed || !strings.Contains(errb, "stop-hook mode") ||
		!strings.Contains(errb, "--wake turns") {
		t.Fatalf("a stop-hook home: %d %s", code, errb)
	}
	if code, _, errb := run("install", "--home", filepath.Join(t.TempDir(), "none")); code != exitFailed ||
		!strings.Contains(errb, "not a usable agent home") {
		t.Fatalf("not a home: %d %s", code, errb)
	}
}

// A serve started by hand is reported by install, which leaves it alone.
func TestServiceCommandReportsAServeStartedByHand(t *testing.T) {
	f := useFakeServices(t)
	home := turnsHome(t, "sol", agent.WakeTurns)
	release, err := service.HoldServe(home)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var out, errb bytes.Buffer
	code := serviceCmd(context.Background(), []string{"install", "--home", home}, &out, &errb, pathEnv)
	if code != exitFailed || !strings.Contains(out.String(), ": started by hand, pid ") ||
		!strings.Contains(errb.String(), "`aicrew-agent service start` for the home "+home+": ") || len(f.installed) != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out.String(), errb.String())
	}
}

// serve holds the home's serve lock: a second serve of a turns home is
// refused with exit 2, which a service does not restart into, and --log
// writes the log to the file as well.
func TestServeRefusesASecondServe(t *testing.T) {
	home := turnsHome(t, "sol", agent.WakeTurns)
	release, err := service.HoldServe(home)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	build := func(cfg agent.Config, log *slog.Logger) (*agent.Engine, error) {
		return &agent.Engine{Cfg: cfg, Log: log}, nil
	}
	logFile := filepath.Join(home, "logs", "serve.log")
	var errb bytes.Buffer
	cfg, _ := os.ReadFile(filepath.Join(home, "agent.json"))
	os.WriteFile(filepath.Join(home, "agent.json"), bytes.Replace(cfg, []byte(`"team_id": "team-1"`),
		[]byte(`"team_id": "team-1", "client_command": "/bin/true"`), 1), 0o600)
	code := serveHome(context.Background(), []string{"-home", home, "-log", logFile}, &errb, nil, build, noEnv)
	if code != exitUsage || !strings.Contains(errb.String(), "another aicrew-agent serve is running for ") ||
		!strings.Contains(errb.String(), "(pid "+strconv.Itoa(os.Getpid())+")") {
		t.Fatalf("exit %d, %s", code, errb.String())
	}
	b, err := os.ReadFile(logFile)
	if err != nil || !strings.Contains(string(b), "another aicrew-agent serve is running") {
		t.Fatalf("the log file: %v %q", err, b)
	}
}

// removedCrew answers a removed member, and counts what it was asked.
type removedCrew struct {
	agent.CrewAPI
	asked int
}

func (c *removedCrew) Challenge(context.Context, string, string) (agent.Challenge, error) {
	c.asked++
	return agent.Challenge{}, &agent.Refusal{Status: 403, Code: "role_forbidden"}
}

// A serve whose member is refused stays and holds the home. A second serve
// beside it ends with exit 2 and asks aicrewd nothing. A stop ends the first
// one with exit 0, which no service manager starts again.
func TestServeOfARefusedMember(t *testing.T) {
	home := turnsHome(t, "sol", agent.WakeTurns)
	doc := filepath.Join(home, "agent.json")
	cfg, _ := os.ReadFile(doc)
	os.WriteFile(doc, bytes.Replace(cfg, []byte(`"team_id": "team-1"`),
		[]byte(`"team_id": "team-1", "client_command": "/bin/true"`), 1), 0o600)
	crew := &removedCrew{}
	sigs := make(chan os.Signal, 1)
	waits := 0
	build := func(cfg agent.Config, log *slog.Logger) (*agent.Engine, error) {
		e := agent.NewEngine(cfg, crew, nil, log)
		e.Sleep = func(ctx context.Context, _ time.Duration) error {
			if waits++; waits < 3 {
				return nil
			}
			var errb bytes.Buffer
			second := func(cfg agent.Config, log *slog.Logger) (*agent.Engine, error) {
				return &agent.Engine{Cfg: cfg, Log: log}, nil
			}
			if code := serveHome(ctx, []string{"-home", home}, &errb, nil, second, noEnv); code != exitUsage ||
				!strings.Contains(errb.String(), "another aicrew-agent serve is running for ") {
				t.Errorf("the second serve: exit %d, %s", code, errb.String())
			}
			sigs <- os.Interrupt
			<-ctx.Done()
			return ctx.Err()
		}
		return e, nil
	}
	var errb bytes.Buffer
	if code := serveHome(context.Background(), []string{"-home", home}, &errb, sigs, build, noEnv); code != exitOK {
		t.Fatalf("exit %d, %s", code, errb.String())
	}
	if crew.asked != 3 || waits != 3 || strings.Contains(errb.String(), "level=ERROR") {
		t.Fatalf("%d asks, %d waits, %s", crew.asked, waits, errb.String())
	}
	// The home is free again.
	release, err := service.HoldServe(home)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

const noModelEnv = "AICREW_TEST_NO_MODEL"

// A stop during a probe that finds the model not served: the home's
// configuration is what a person has to change, so serve says so and ends
// with exit 2, as without the stop.
func TestServeStoppedDuringTheProbe(t *testing.T) {
	home := turnsHome(t, "sol", agent.WakeTurns)
	doc := filepath.Join(home, "agent.json")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client, _ := json.Marshal(self)
	cfg, _ := os.ReadFile(doc)
	os.WriteFile(doc, bytes.Replace(cfg, []byte(`"team_id": "team-1"`),
		[]byte(`"team_id": "team-1", "client_command": `+string(client)), 1), 0o600)
	t.Setenv(noModelEnv, "1")
	crew := &removedCrew{}
	sigs := make(chan os.Signal, 1)
	sigs <- os.Interrupt
	build := func(cfg agent.Config, log *slog.Logger) (*agent.Engine, error) {
		return agent.NewEngine(cfg, crew, nil, log), nil
	}
	var errb bytes.Buffer
	if code := serveHome(context.Background(), []string{"-home", home}, &errb, sigs, build, noEnv); code != exitUsage ||
		crew.asked != 0 || !strings.Contains(errb.String(), "the turn model is not available") {
		t.Fatalf("exit %d, %d asks, %s", code, crew.asked, errb.String())
	}
}

// join's report names the service it installed, or the command that would.
func TestJoinReportNamesTheService(t *testing.T) {
	rep := agent.JoinReport{Status: agent.JoinReady, Home: "/h/sol", Next: agent.ServiceCommand("/h/sol")}
	var b bytes.Buffer
	printJoinReport(&b, joinOutput{JoinReport: rep, Service: &service.Status{Name: "aicrew-member-sol-1", Home: "/h/sol",
		Kind: "systemd", Installed: true, Active: true, ServePID: 42, Notes: []string{"lingering is off"}}})
	for _, w := range []string{"service aicrew-member-sol-1: running, pid 42 (systemd)\n", "  note: lingering is off\n",
		"the member runs as the service aicrew-member-sol-1; see it with: aicrew-agent service status --home /h/sol\n"} {
		if !strings.Contains(b.String(), w) {
			t.Errorf("lacks %q:\n%s", w, b.String())
		}
	}
	if strings.Contains(b.String(), "start the member with") {
		t.Errorf("a running service still asks to start the member:\n%s", b.String())
	}
	b.Reset()
	printJoinReport(&b, joinOutput{JoinReport: rep, ServiceError: "no supported service manager"})
	if !strings.Contains(b.String(), "service not started: no supported service manager\n") ||
		!strings.Contains(b.String(), "start the member with: aicrew-agent service install --home /h/sol\n") {
		t.Errorf("a failed install:\n%s", b.String())
	}
}

// startCommand is any command that starts a member, in a report's text or
// JSON.
var startCommand = regexp.MustCompile(`aicrew-agent (service (install|start|restart)|serve|run) --`)

// join's last line, by the report's status and the home's service: after a
// refused entry no line and no field names a command that starts the member,
// and what is said of the service stays.
func TestJoinsLastLine(t *testing.T) {
	const (
		start = "start the member with: aicrew-agent service install --home /h/sol\n"
		runs  = "the member runs as the service sol-1; see it with: aicrew-agent service status --home /h/sol\n"
		stays = "the service sol-1 stays stopped, as a person stopped it"
		hand  = "an aicrew-agent serve started by hand (pid 7) is running for /h/sol"
	)
	st := func(f func(*service.Status)) service.Status {
		s := service.Status{Name: "sol-1", Home: "/h/sol", Kind: "systemd", Installed: true}
		f(&s)
		return s
	}
	for _, tc := range []struct {
		name string
		step bool // join took the service step
		st   service.Status
		err  error
		// The end of the report: where a start is advised, and after a
		// refused entry.
		advised, refused string
	}{
		{name: "none", advised: "status: STATUS\n" + start, refused: "status: STATUS\n"},
		{name: "running", step: true, st: st(func(s *service.Status) { s.Active, s.ServePID = true, 42 }),
			advised: "service sol-1: running, pid 42 (systemd)\n" + runs, refused: "service sol-1: running, pid 42 (systemd)\n" + runs},
		{name: "stopped by a person", step: true, st: st(func(s *service.Status) { s.StoppedByPerson = true }),
			advised: "service sol-1: stopped by a person (systemd)\n" + stays + "; start it with: aicrew-agent service start --home /h/sol\n",
			refused: "service sol-1: stopped by a person (systemd)\n" + stays + "\n"},
		{name: "stopped", step: true, st: st(func(*service.Status) {}),
			advised: "service sol-1: stopped (systemd)\n" + start, refused: "service sol-1: stopped (systemd)\n"},
		{name: "loads at the next login", step: true, st: st(func(s *service.Status) { s.AtLogin, s.Notes = true, []string{"at your next login"} }),
			advised: "service sol-1: stopped (systemd)\n  note: at your next login\n" + start,
			refused: "service sol-1: stopped (systemd)\n  note: at your next login\n"},
		{name: "not started, with an error", step: true, err: errors.New("no supported service manager"),
			advised: "status: STATUS\nservice not started: no supported service manager\n" + start,
			refused: "status: STATUS\nservice not started: no supported service manager\n"},
		{name: "not started, a serve runs by hand", step: true, st: st(func(s *service.Status) { s.HandServe, s.HandPID = true, 7 }),
			err: &service.HandStartedError{Home: "/h/sol", PID: 7},
			advised: "service sol-1: started by hand, pid 7 (systemd)\nservice not started: " + hand + "; stop it (Ctrl-C in its terminal), then run " +
				"`aicrew-agent service start` for the home /h/sol: from then on the service runs it\n" + start,
			refused: "service sol-1: started by hand, pid 7 (systemd)\nservice not started: " + hand + "\n"},
	} {
		for _, status := range []string{agent.JoinReady, agent.JoinRestartRequired, agent.JoinNotInSession, agent.JoinEntryUnknown,
			agent.JoinEntryRefused, agent.JoinBlocked} {
			if status == agent.JoinBlocked && tc.step {
				continue // join takes no service step (TestStatusExit)
			}
			t.Run(tc.name+"/"+status, func(t *testing.T) {
				rep := agent.JoinReport{Status: status, Home: "/h/sol", Next: agent.ServiceCommand("/h/sol")}
				want := tc.advised
				switch status {
				case agent.JoinEntryRefused:
					rep.Next, want = "", tc.refused // agent.Join leaves it out
				case agent.JoinBlocked:
					want = "status: STATUS\n"
				}
				out := joinOutput{JoinReport: rep}
				if tc.step {
					out.serviceStep(tc.st, tc.err)
				}
				var b bytes.Buffer
				printJoinReport(&b, out)
				want = strings.ReplaceAll(want, "STATUS", status)
				if !strings.HasSuffix(b.String(), want) || strings.Count(b.String(), "\n") > strings.Count(want, "\n")+1 {
					t.Fatalf("printed\n%swant at its end\n%s", b.String(), want)
				}
				raw, err := json.Marshal(out)
				if err != nil {
					t.Fatal(err)
				}
				if status == agent.JoinEntryRefused && startCommand.MatchString(b.String()+string(raw)) {
					t.Fatalf("a refused member is told to start:\n%s%s", b.String(), raw)
				}
				// The text does not rest on the field being empty.
				out.Next = agent.ServiceCommand("/h/sol")
				b.Reset()
				printJoinReport(&b, out)
				if status == agent.JoinEntryRefused && startCommand.MatchString(b.String()) {
					t.Fatalf("a refused member is told to start:\n%s", b.String())
				}
			})
		}
	}
}

// check's to-do for the home's service, by the service's state and the
// report's status: none after a refused entry, and the state stays.
func TestChecksServiceToDo(t *testing.T) {
	const start = "aicrew-agent service start --home /h/sol"
	of := func(f func(*service.Status)) serviceCheck {
		s := service.Status{Name: "sol-1", Home: "/h/sol", Kind: "systemd", Installed: true}
		f(&s)
		return serviceCheckOf(s, nil)
	}
	for _, tc := range []struct {
		name        string
		svc         serviceCheck
		state, todo string
	}{
		{"running", of(func(s *service.Status) { s.Active, s.ServePID = true, 42 }), "service: sol-1: running, pid 42 (systemd)\n", ""},
		{"stopped by a person", of(func(s *service.Status) { s.StoppedByPerson = true }), "service: sol-1: stopped by a person (systemd)\n", start},
		{"stopped", of(func(*service.Status) {}), "service: sol-1: stopped (systemd)\n", start},
		{"started by hand", of(func(s *service.Status) { s.HandServe, s.HandPID = true, 7 }), "service: sol-1: started by hand, pid 7 (systemd)\n",
			"stop the serve started by hand, then: " + start},
		{"not installed", of(func(s *service.Status) { s.Installed = false }), "service: sol-1: not installed (systemd)\n", agent.ServiceCommand("/h/sol")},
		{"no service manager", serviceCheck{State: "unavailable", Detail: "no supported service manager",
			ToDo: "start the member in a terminal with: aicrew-agent serve --home /h/sol"}, "service: unavailable (no supported service manager)\n",
			"start the member in a terminal with: aicrew-agent serve --home /h/sol"},
		{"unreadable", serviceCheckOf(service.Status{}, errors.New("no answer")), "service: unavailable (no answer)\n", ""},
	} {
		for _, status := range []string{agent.JoinReady, agent.JoinRestartRequired, agent.JoinNotInSession, agent.JoinEntryUnknown,
			agent.JoinEntryRefused, agent.JoinBlocked} {
			out := checkOutputOf(agent.CheckReport{Status: status}, tc.svc)
			want := tc.state
			if tc.todo != "" && status != agent.JoinEntryRefused {
				want += "to do: " + tc.todo + "\n"
			}
			var b bytes.Buffer
			printServiceCheck(&b, out.Service)
			if b.String() != want {
				t.Errorf("%s, %s:\n%swant\n%s", tc.name, status, b.String(), want)
			}
			if raw, err := json.Marshal(out); err != nil || strings.Contains(string(raw), `"to_do"`) != strings.Contains(want, "to do: ") {
				t.Errorf("%s, %s, as JSON: %v %s", tc.name, status, err, raw)
			}
		}
	}
}

// check reports the service of a turns home, with what to do about it, and
// says a stop-hook home uses none.
func TestCheckReportsTheService(t *testing.T) {
	ctx := context.Background()
	useFakeServices(t)
	home := turnsHome(t, "sol", agent.WakeTurns)
	name := service.Name(home, "sol")
	line := func() string {
		var b bytes.Buffer
		printServiceCheck(&b, checkService(ctx, home))
		return b.String()
	}
	if got, want := line(), "service: "+name+": not installed (fake)\nto do: "+agent.ServiceCommand(home)+"\n"; got != want {
		t.Fatalf("not installed:\n%q\nwant\n%q", got, want)
	}
	var out, errb bytes.Buffer
	if code := serviceCmd(ctx, []string{"install", "--home", home}, &out, &errb, pathEnv); code != exitOK {
		t.Fatal(errb.String())
	}
	if got := line(); !strings.HasPrefix(got, "service: "+name+": running, pid ") || strings.Contains(got, "to do") {
		t.Fatalf("running: %q", got)
	}
	serviceCmd(ctx, []string{"stop", "--home", home}, &out, &errb, pathEnv)
	if got := line(); got != "service: "+name+": stopped by a person (fake)\nto do: aicrew-agent service start --home "+agent.ShellArg(home)+"\n" {
		t.Fatalf("stopped: %q", got)
	}
	release, err := service.HoldServe(home)
	if err != nil {
		t.Fatal(err)
	}
	got := line()
	release()
	if !strings.Contains(got, ": started by hand, pid ") || !strings.Contains(got, "to do: stop the serve started by hand") {
		t.Fatalf("started by hand: %q", got)
	}
	hook := turnsHome(t, "hook", agent.WakeStopHook)
	c := checkService(ctx, hook)
	var b bytes.Buffer
	printServiceCheck(&b, c)
	if c.State != "not_used" || !strings.HasPrefix(b.String(), "service: not used (a stop-hook home: the member runs aicrew-agent run") {
		t.Fatalf("a stop-hook home: %q", b.String())
	}
}

// AICREW_NO_SERVICE=1 gives join no service to install.
func TestNoServiceEnv(t *testing.T) {
	if realInstallService(func(k string) string {
		if k == service.NoServiceEnv {
			return "1"
		}
		return ""
	}) != nil {
		t.Fatal("AICREW_NO_SERVICE=1 still installs a service")
	}
	if realInstallService(noEnv) == nil {
		t.Fatal("no service without AICREW_NO_SERVICE")
	}
}

// join prints the check's warnings right under its status line, where a
// ready status would hide them (task 01a1f86e-70b9).
func TestJoinReportPrintsWarningsUnderTheStatus(t *testing.T) {
	rep := agent.JoinReport{Status: agent.JoinReady, Home: "/h/w",
		Check: &agent.CheckReport{Status: agent.JoinReady, Warnings: []string{"project p has no toolchain selected"}}}
	var b bytes.Buffer
	printJoinReport(&b, joinOutput{JoinReport: rep})
	if !strings.HasPrefix(b.String(), "status: ready\nwarning: project p has no toolchain selected\n") {
		t.Errorf("join's report:\n%s", b.String())
	}
}

// The member installer's pair (service stop and start --all --upgrade)
// stops the services that run and starts again only those, printing only
// what it did; a person's stop keeps a home out of both, and join's
// service step leaves that home stopped (task 01a21287-1023).
func TestServiceUpgradePairAndAPersonsStop(t *testing.T) {
	ctx := context.Background()
	f := useFakeServices(t)
	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := serviceCmd(ctx, args, &out, &errb, pathEnv)
		return code, out.String(), errb.String()
	}
	for _, args := range [][]string{{"stop", "--upgrade", "--home", "x"}, {"restart", "--all", "--upgrade"},
		{"status", "--all", "--upgrade"}, {"uninstall", "--all", "--upgrade"}} {
		if code, _, errb := run(args...); code != exitUsage || !strings.Contains(errb, "usage: aicrew-agent service") {
			t.Errorf("%q: exit %d %s", args, code, errb)
		}
	}
	runs := turnsHome(t, "sol", agent.WakeTurns)
	stopped := turnsHome(t, "opus", agent.WakeTurns)
	for _, h := range []string{runs, stopped} {
		if code, _, errb := run("install", "--home", h); code != exitOK {
			t.Fatal(errb)
		}
	}
	if code, out, _ := run("stop", "--home", stopped); code != exitOK || !strings.Contains(out, ": stopped by a person (") {
		t.Fatalf("a person's stop: %d %q", code, out)
	}
	code, out, _ := run("stop", "--all", "--upgrade")
	if code != exitOK || strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, service.Name(runs, "sol")+": stopped (") {
		t.Fatalf("the installer's stop: %d %q", code, out)
	}
	code, out, _ = run("start", "--all", "--upgrade")
	if code != exitOK || strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, service.Name(runs, "sol")+": running, pid ") {
		t.Fatalf("the installer's start: %d %q", code, out)
	}
	if code, out, _ := run("start", "--all", "--upgrade"); code != exitOK || out != "" {
		t.Fatalf("a second start acted: %d %q", code, out)
	}
	if _, ok := f.running[service.Name(stopped, "opus")]; ok {
		t.Fatal("the installer's pair started a service a person stopped")
	}

	st, err := realInstallService(noEnv)(ctx, stopped)
	if err != nil || st.Active || !st.StoppedByPerson {
		t.Fatalf("join's service step: %+v %v", st, err)
	}
	var b bytes.Buffer
	printJoinReport(&b, joinOutput{JoinReport: agent.JoinReport{Status: agent.JoinReady, Home: stopped,
		Next: agent.ServiceCommand(stopped)}, Service: &st})
	want := "the service " + st.Name + " stays stopped, as a person stopped it; start it with: aicrew-agent service start --home " + agent.ShellArg(stopped) + "\n"
	if !strings.Contains(b.String(), ": stopped by a person (fake)\n") || !strings.Contains(b.String(), want) ||
		strings.Contains(b.String(), "start the member with") {
		t.Fatalf("join's report:\n%s", b.String())
	}

	code, out, _ = run("start", "--all", "--json")
	var sts []service.Status
	if code != exitOK || json.Unmarshal([]byte(out), &sts) != nil || len(sts) != 2 || !sts[0].Active || !sts[1].Active ||
		sts[0].StoppedByPerson || sts[1].StoppedByPerson {
		t.Fatalf("a person's start --all: %d %s", code, out)
	}
}

// The installer's start lists only the services it started: a flagged home
// whose configuration cannot be read is not listed, keeps its flag, and
// its error is reported with exit 1 (task 01a21287-1023, review 1's X5).
func TestServiceUpgradeStartListsOnlyWhatItStarted(t *testing.T) {
	ctx := context.Background()
	useFakeServices(t)
	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := serviceCmd(ctx, args, &out, &errb, pathEnv)
		return code, out.String(), errb.String()
	}
	home := turnsHome(t, "sol", agent.WakeTurns)
	if code, _, errb := run("install", "--home", home); code != exitOK {
		t.Fatal(errb)
	}
	if code, out, _ := run("stop", "--all", "--upgrade"); code != exitOK || out == "" {
		t.Fatalf("the installer's stop: %d %q", code, out)
	}
	if err := os.Remove(filepath.Join(home, "agent.json")); err != nil {
		t.Fatal(err)
	}
	code, out, errb := run("start", "--all", "--upgrade")
	if code != exitFailed || out != "" || !strings.Contains(errb, "not a usable agent home") {
		t.Fatalf("a home that cannot start: %d %q %q", code, out, errb)
	}
	code, out, _ = run("start", "--all", "--upgrade", "--json")
	if code != exitFailed || strings.TrimSpace(out) != "[]" {
		t.Fatalf("its JSON: %d %q", code, out)
	}
}

// The installer's start with no login session (launchd): the service is
// enabled for the next login, not listed as started, in text or JSON, and
// named on standard error; the exit is 0 (review 2's Y2).
func TestServiceUpgradeStartWithNoLoginSession(t *testing.T) {
	ctx := context.Background()
	f := useFakeServices(t)
	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := serviceCmd(ctx, args, &out, &errb, pathEnv)
		return code, out.String(), errb.String()
	}
	home := turnsHome(t, "sol", agent.WakeTurns)
	if code, _, errb := run("install", "--home", home); code != exitOK {
		t.Fatal(errb)
	}
	if code, out, _ := run("stop", "--all", "--upgrade"); code != exitOK || out == "" {
		t.Fatalf("the installer's stop: %d %q", code, out)
	}
	f.noLogin = true
	code, out, errb := run("start", "--all", "--upgrade", "--json")
	name := service.Name(home, "sol")
	if code != exitOK || strings.TrimSpace(out) != "[]" ||
		errb != name+": not started now: "+service.ErrNoLoginSession.Error()+" ("+home+")\n" {
		t.Fatalf("no login session: %d %q %q", code, out, errb)
	}
	if code, out, errb := run("start", "--all", "--upgrade"); code != exitOK || out != "" || errb != "" {
		t.Fatalf("the flag outlived the deferred start: %d %q %q", code, out, errb)
	}
}

// Row 14 of 01a2574d-4a39: with the home's agent.json unreadable, the
// service command fails with the read's error instead of naming the unit
// by the directory's name or calling the home a stop-hook home.
func TestServiceCommandWithUnreadableDocument(t *testing.T) {
	ctx := context.Background()
	useFakeServices(t)
	home := turnsHome(t, "sol", agent.WakeTurns)
	if err := os.WriteFile(filepath.Join(home, "agent.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"status", "install", "stop"} {
		var out, errb bytes.Buffer
		if code := serviceCmd(ctx, []string{verb, "--home", home}, &out, &errb, pathEnv); code != exitFailed ||
			!strings.Contains(errb.String(), "agent.json") || strings.Contains(errb.String(), "stop-hook mode") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", verb, code, out.String(), errb.String())
		}
	}
}
