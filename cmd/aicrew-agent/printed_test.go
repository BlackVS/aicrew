package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/agent"
	"github.com/BlackVS/aicrew/internal/service"
	"github.com/BlackVS/aicrew/internal/shelltest"
)

func TestMain(m *testing.M) {
	// A printed command as a shell runs it (TestPrintedCommandsParseBack).
	shelltest.Main()
	os.Exit(m.Run())
}

// homeNamed makes a home whose directory is named as given, with one client.
func homeNamed(t *testing.T, name, mode string) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(filepath.Join(home, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"label": "sol", "clients": ["claude"], "wake": {"mode": "` + mode + `"}, "aicrew": {"url": "https://aicrew.example",
		"tls_trust_mode": "ca_dns", "tls_trust_value": "aicrew.example", "agent_id": "agent-1", "team_id": "team-1"}}`
	if err := os.WriteFile(filepath.Join(home, "agent.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

// Every message of aicrew-agent's commands that prints a command with a
// home, for a home with a space and one with a single quote: the message
// holds the line, and the line, run as printed, gives aicrew-agent the home
// as one argument (01a251f7-15f2).
func TestPrintedCommandsParseBack(t *testing.T) {
	ctx := context.Background()
	var rows []shelltest.Row
	for _, name := range []string{"member one", "o'brien"} {
		stopHook := homeNamed(t, name, agent.WakeStopHook)
		turns := homeNamed(t, name, agent.WakeTurns)
		q := agent.ShellArg(turns)
		row := func(what, msg, line string, args ...string) {
			rows = append(rows, shelltest.Row{Name: what + " (" + name + ")", Msg: msg, Line: line, Args: args})
		}

		c := checkService(ctx, stopHook)
		row("check, a stop-hook home", c.Detail, "aicrew-agent run --client claude --home "+agent.ShellArg(stopHook),
			"run", "--client", "claude", "--home", stopHook)

		old := newServiceManager
		newServiceManager = func(func(string) string) (*service.Manager, error) { return nil, errors.New("no manager") }
		c = checkService(ctx, turns)
		newServiceManager = old
		row("check, no service manager", c.ToDo, "aicrew-agent serve --home "+q, "serve", "--home", turns)

		c = serviceCheckOf(service.Status{Home: turns, HandServe: true}, nil)
		row("check, a serve started by hand", c.ToDo, "aicrew-agent service start --home "+q,
			"service", "start", "--home", turns)
		c = serviceCheckOf(service.Status{Home: turns}, nil)
		row("check, not installed", c.ToDo, "aicrew-agent service install --home "+q,
			"service", "install", "--home", turns)
		c = serviceCheckOf(service.Status{Home: turns, Installed: true}, nil)
		row("check, not running", c.ToDo, "aicrew-agent service start --home "+q,
			"service", "start", "--home", turns)

		var out bytes.Buffer
		printJoinReport(&out, joinOutput{JoinReport: agent.JoinReport{Status: agent.JoinReady, Home: turns},
			Service: &service.Status{Name: "aicrew-member-sol-1", Home: turns, Installed: true, Active: true}})
		row("join, a running service", out.String(), "aicrew-agent service status --home "+q,
			"service", "status", "--home", turns)
		out.Reset()
		printJoinReport(&out, joinOutput{JoinReport: agent.JoinReport{Status: agent.JoinReady, Home: turns},
			Service: &service.Status{Name: "aicrew-member-sol-1", Home: turns, Installed: true, StoppedByPerson: true}})
		row("join, a person's stop", out.String(), "aicrew-agent service start --home "+q,
			"service", "start", "--home", turns)

		_, err := serviceSpec(stopHook, pathEnv)
		row("service, a stop-hook home", errText(err), "aicrew-agent join --home "+agent.ShellArg(stopHook)+" --wake turns",
			"join", "--home", stopHook, "--wake", "turns")
	}
	shelltest.Check(t, rows)
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// run in a turns home names the subcommands and the home apart: its line is
// a log record, whose text handler escapes a Windows path's backslashes.
func TestRunInATurnsHomeNamesTheHomeApart(t *testing.T) {
	home := homeNamed(t, "member one", agent.WakeTurns)
	var errb bytes.Buffer
	code := runClient(context.Background(), []string{"--client", "claude", "--home", home},
		agent.Stdio{Err: &errb}, nil, nil, func(string) string { return "" })
	msg := errb.String()
	if code != exitUsage || !strings.Contains(msg, "`aicrew-agent serve` for the home") ||
		!strings.Contains(msg, "`aicrew-agent join --wake stop-hook` for the home") || strings.Contains(msg, "--home") {
		t.Fatalf("exit %d: %s", code, msg)
	}
}
