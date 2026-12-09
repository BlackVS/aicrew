package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/BlackVS/aicrew/internal/agent"
	"github.com/BlackVS/aicrew/internal/service"
)

const serviceUsage = `usage: aicrew-agent service install|uninstall|start|stop|restart|status (--home DIR | --all) [--json]
       aicrew-agent service stop|start --all --upgrade [--json]

The member's turn loop (aicrew-agent serve) as a service of this account: a
systemd user unit, a launchd agent or a logon task, one per home in turns
mode. It starts at login and after a failure, and outlives the terminal.

  install    write and register the home's service and start it (join does
             this for a home in turns mode); rerun to refresh it
  uninstall  stop and remove it
  start      refresh and start an installed service
  stop       stop it and keep it stopped: not at boot or login, not by join
             or the member installer, until start, restart or install
  restart    stop, then start
  status     not installed, running, stopped, stopped by a person, or
             started by hand (a serve started by hand runs)

--all acts on every home with a service (not install). A serve started by
hand is reported and never duplicated: stop it, then start the service.

--upgrade is the member installer's pair around its swap: stop stops only
the services that run, and start starts again only those, unless a person
stopped one since; start also holds again every service a person stopped.
Each prints only the services it stopped or started: one the start finds
already running is left as it is and not listed (a systemd unit on its way
down is started once it is down, and listed). One that launchd can only
load at the next login (no login session) is not started, and is named on
standard error.`

// newServiceManager is this platform's service manager; tests replace it.
var newServiceManager = func(getenv func(string) string) (*service.Manager, error) {
	reg, err := service.DefaultRegistry(getenv)
	if err != nil {
		return nil, err
	}
	b, err := service.NewBackend(runtime.GOOS, service.ExecRunner, reg.Dir())
	if err != nil {
		return nil, err
	}
	return &service.Manager{Backend: b, Registry: reg}, nil
}

// serviceExecutable is the aicrew-agent a service runs: this one.
var serviceExecutable = func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return exe, nil
}

// serviceSpec is the home's service, after checking that the home can run
// one: an agent home in turns mode.
func serviceSpec(home string, getenv func(string) string) (service.Spec, error) {
	abs, err := filepath.Abs(home)
	if err != nil {
		return service.Spec{}, err
	}
	if _, err := agent.LoadConfig(abs); err != nil {
		return service.Spec{}, fmt.Errorf("not a usable agent home: %w", err)
	}
	ws, err := agent.ReadWakeSettings(abs)
	if err != nil {
		return service.Spec{}, fmt.Errorf("not a usable agent home: %w", err)
	}
	if ws.Mode != agent.WakeTurns {
		return service.Spec{}, errors.New("this home is in stop-hook mode: its member runs `aicrew-agent run` in a " +
			"terminal. For the service, put it in turns mode first: aicrew-agent join --home " + agent.ShellArg(abs) + " --wake turns")
	}
	exe, err := serviceExecutable()
	if err != nil {
		return service.Spec{}, err
	}
	label, err := agent.HomeLabel(abs)
	if err != nil {
		return service.Spec{}, fmt.Errorf("not a usable agent home: %w", err)
	}
	return service.NewSpec(abs, label, exe, getenv("PATH")), nil
}

func serviceCmd(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, serviceUsage)
		return exitUsage
	}
	verb := args[0]
	fs := flag.NewFlagSet("aicrew-agent service", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	home := fs.String("home", "", "the agent home")
	all := fs.Bool("all", false, "every home with a service")
	upgrade := fs.Bool("upgrade", false, "the member installer's stop and start around its swap")
	asJSON := fs.Bool("json", false, "print JSON")
	known := map[string]bool{"install": true, "uninstall": true, "start": true, "stop": true, "restart": true, "status": true}
	if err := fs.Parse(args[1:]); err != nil || !known[verb] || fs.NArg() != 0 || (*home == "") == !*all ||
		(*all && verb == "install") || (*upgrade && (!*all || (verb != "stop" && verb != "start"))) {
		fmt.Fprintln(stderr, serviceUsage)
		return exitUsage
	}
	m, err := newServiceManager(getenv)
	if err != nil {
		fmt.Fprintln(stderr, "aicrew-agent service:", err)
		return exitFailed
	}
	var homes []string
	if *all {
		entries, err := m.Registry.Entries()
		if err != nil {
			fmt.Fprintln(stderr, "aicrew-agent service:", err)
			return exitFailed
		}
		for _, e := range entries {
			homes = append(homes, e.Home)
		}
	} else {
		abs, err := filepath.Abs(*home)
		if err != nil {
			fmt.Fprintln(stderr, "aicrew-agent service:", err)
			return exitFailed
		}
		homes = []string{abs}
	}
	rc := exitOK
	var report []service.Status
	for _, h := range homes {
		var st service.Status
		var err error
		if *upgrade {
			var acted bool
			st, acted, err = serviceUpgradeAct(ctx, m, verb, h, getenv)
			if !acted && st.AtLogin {
				// Enabled, not running: not in the list of started services.
				fmt.Fprintf(stderr, "%s: not started now: %v (%s)\n", st.Name, service.ErrNoLoginSession, h)
			}
			if !acted {
				st.Name = ""
			}
		} else {
			st, err = serviceAct(ctx, m, verb, h, getenv)
		}
		if st.Name != "" {
			report = append(report, st)
		}
		if !*asJSON && st.Name != "" {
			fmt.Fprintf(stdout, "%s: %s (%s, %s)\n", st.Name, st.State(), st.Kind, h)
			for _, n := range st.Notes {
				fmt.Fprintln(stdout, "  note:", n)
			}
		}
		if err != nil {
			fmt.Fprintf(stderr, "aicrew-agent service %s %s: %v\n", verb, h, err)
			rc = exitFailed
		}
	}
	if *asJSON {
		if report == nil {
			report = []service.Status{}
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return exitFailed
		}
	}
	return rc
}

func serviceAct(ctx context.Context, m *service.Manager, verb, home string, getenv func(string) string) (service.Status, error) {
	label, err := agent.HomeLabel(home)
	if err != nil {
		return service.Status{}, err
	}
	switch verb {
	case "status":
		return m.Status(ctx, home, label)
	case "stop":
		return m.Stop(ctx, home, label)
	case "uninstall":
		return m.Uninstall(ctx, home, label)
	}
	spec, err := serviceSpec(home, getenv)
	if err != nil {
		st, _ := m.Status(ctx, home, label)
		return st, err
	}
	switch verb {
	case "install":
		return m.Install(ctx, spec)
	case "restart":
		return m.Restart(ctx, spec)
	}
	return m.Start(ctx, spec)
}

// serviceUpgradeAct is the member installer's stop or start around its
// swap; acted says whether the home's service was stopped or started.
func serviceUpgradeAct(ctx context.Context, m *service.Manager, verb, home string, getenv func(string) string) (service.Status, bool, error) {
	label, err := agent.HomeLabel(home)
	if err != nil {
		return service.Status{}, false, err
	}
	if verb == "stop" {
		return m.StopForUpgrade(ctx, home, label)
	}
	return m.StartAfterUpgrade(ctx, home, label, func() (service.Spec, error) { return serviceSpec(home, getenv) })
}
