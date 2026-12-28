package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/agent"
	"github.com/BlackVS/aicrew/internal/service"
	"github.com/BlackVS/aicrew/internal/shelltest"
)

func TestMain(m *testing.M) {
	// A printed command as a shell runs it (TestPrintedCommandsParseBack).
	shelltest.Main()
	// A Claude Code whose provider does not serve the turn model
	// (TestServeStoppedDuringTheProbe).
	if os.Getenv(noModelEnv) != "" && slices.Contains(os.Args, "-p") {
		fmt.Println(`{"type":"assistant","message":{"model":"<synthetic>","usage":{"input_tokens":0}},"error":"model_not_found"}`)
		fmt.Println(`{"type":"result","subtype":"success","is_error":true,"api_error_status":404,"terminal_reason":"api_error","result":"m"}`)
		os.Exit(1)
	}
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
// home, for a home with a space and one with a single quote: the message,
// as the command writes it to the terminal, holds the line, and the line,
// run as printed, gives aicrew-agent the home as one argument
// (01a251f7-15f2).
func TestPrintedCommandsParseBack(t *testing.T) {
	ctx := context.Background()
	useFakeServices(t)
	printed := func(c serviceCheck) string {
		var b bytes.Buffer
		printServiceCheck(&b, c)
		return b.String()
	}
	var rows []shelltest.Row
	for _, name := range []string{"member one", "o'brien"} {
		stopHook := homeNamed(t, name, agent.WakeStopHook)
		turns := homeNamed(t, name, agent.WakeTurns)
		q := agent.ShellArg(turns)
		row := func(what, msg, line string, args ...string) {
			rows = append(rows, shelltest.Row{Name: what + " (" + name + ")", Msg: msg, Line: line, Args: args})
		}

		c := checkService(ctx, stopHook)
		row("check, a stop-hook home", printed(c), "aicrew-agent run --client claude --home "+agent.ShellArg(stopHook),
			"run", "--client", "claude", "--home", stopHook)

		old := newServiceManager
		newServiceManager = func(func(string) string) (*service.Manager, error) { return nil, errors.New("no manager") }
		c = checkService(ctx, turns)
		newServiceManager = old
		row("check, no service manager", printed(c), "aicrew-agent serve --home "+q, "serve", "--home", turns)

		c = serviceCheckOf(service.Status{Home: turns, HandServe: true}, nil)
		row("check, a serve started by hand", printed(c), "aicrew-agent service start --home "+q,
			"service", "start", "--home", turns)
		c = serviceCheckOf(service.Status{Home: turns}, nil)
		row("check, not installed", printed(c), "aicrew-agent service install --home "+q,
			"service", "install", "--home", turns)
		c = serviceCheckOf(service.Status{Home: turns, Installed: true}, nil)
		row("check, not running", printed(c), "aicrew-agent service start --home "+q,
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

		var errb bytes.Buffer
		if code := serviceCmd(ctx, []string{"install", "--home", stopHook}, new(bytes.Buffer), &errb, pathEnv); code != exitFailed {
			t.Fatalf("service install in a stop-hook home: exit %d", code)
		}
		row("service, a stop-hook home", errb.String(), "aicrew-agent join --home "+agent.ShellArg(stopHook)+" --wake turns",
			"join", "--home", stopHook, "--wake", "turns")
	}
	shelltest.Check(t, rows)
}

// run in a turns home names the subcommands and the home apart: its line is
// a log record, whose text handler escapes a Windows path's backslashes.
func TestRunInATurnsHomeNamesTheHomeApart(t *testing.T) {
	for _, name := range refusalHomes {
		home := homeNamed(t, name, agent.WakeTurns)
		var errb bytes.Buffer
		code := runClient(context.Background(), []string{"--client", "claude", "--home", home},
			agent.Stdio{Err: &errb}, nil, nil, func(string) string { return "" })
		msg := errb.String()
		if code != exitUsage || !strings.Contains(msg, "`aicrew-agent serve` for the home") ||
			!strings.Contains(msg, "`aicrew-agent join --wake stop-hook` for the home") || commandHolds(msg, "--home") {
			t.Fatalf("exit %d: %s", code, msg)
		}
	}
}

// refusalHomes are the homes the refusal tests run in. The last one's name
// holds a backtick directly before --home, as a temporary root may.
var refusalHomes = []string{"member one", "o'brien", "root`--home x"}

// serve outside turns mode names the subcommand and the home apart: its
// refusal reaches the terminal through the logger's text handler, which
// escapes a quoted home's backslashes. The test reads what serve writes.
func TestServeOutsideTurnsModeNamesTheHomeApart(t *testing.T) {
	for _, name := range refusalHomes {
		home := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(home, 0o700); err != nil {
			t.Fatal(err)
		}
		cfg := `{"wake": {"mode": "stop-hook"}, "aicrew": {"url": "https://aicrew.example", "tls_trust_mode": "ca_dns",
			"tls_trust_value": "aicrew.example", "agent_id": "agent-1", "team_id": "team-1", "client_command": "/bin/true"}}`
		if err := os.WriteFile(filepath.Join(home, "agent.json"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		build := func(cfg agent.Config, log *slog.Logger) (*agent.Engine, error) {
			return &agent.Engine{Cfg: cfg, Log: log}, nil
		}
		var errb bytes.Buffer
		code := serveHome(context.Background(), []string{"--home", home}, &errb, nil, build, func(string) string { return "" })
		msg := errb.String()
		if code != exitUsage || !strings.Contains(msg, "`aicrew-agent join --wake turns` for the home first") ||
			!strings.Contains(msg, " home=") || commandHolds(msg, "--home") {
			t.Fatalf("exit %d: %s", code, msg)
		}
	}
}

// commandHolds says whether a command the message quotes in backticks holds
// s. It reads the record only up to its home attribute: the home, named
// apart, may hold anything, a backtick included.
func commandHolds(msg, s string) bool {
	msg, _, _ = strings.Cut(msg, " home=")
	parts := strings.Split(msg, "`")
	for i := 1; i < len(parts); i += 2 {
		if strings.Contains(parts[i], s) {
			return true
		}
	}
	return false
}
