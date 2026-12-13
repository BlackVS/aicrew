package service

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// RealServiceEnv, set to 1, lets TestRealService register a service of this
// account with the real service manager: CI does, on the runners that
// allow it.
const RealServiceEnv = "AICREW_REAL_SERVICE"

// TestMain lets the test binary stand in for aicrew-agent serve, as the
// real service runs it: it holds the home's serve lock and writes its log
// until it is stopped.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "serve" {
		os.Exit(fakeServe(os.Args[2:]))
	}
	os.Exit(m.Run())
}

func fakeServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	home := fs.String("home", "", "")
	logFile := fs.String("log", "", "")
	if fs.Parse(args) != nil || *home == "" {
		return 2
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	release, err := HoldServe(*home)
	if err != nil {
		return 2
	}
	defer release()
	if *logFile != "" {
		_ = os.MkdirAll(filepath.Dir(*logFile), 0o700)
		_ = os.WriteFile(*logFile, []byte(fmt.Sprintf("serving %d\n", os.Getpid())), 0o600)
	}
	<-sigs
	return 0
}

// The real service manager runs the home's service: install starts it,
// and its serve holds the lock; a second serve is refused; stop ends it;
// start runs it again; uninstall removes it and its definition.
func TestRealService(t *testing.T) {
	if os.Getenv(RealServiceEnv) != "1" {
		t.Skip("set " + RealServiceEnv + "=1 to register a real service of this account")
	}
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	reg := Registry{Path: filepath.Join(t.TempDir(), "services.json")}
	b, err := NewBackend(runtime.GOOS, ExecRunner, reg.Dir())
	if errors.Is(err, ErrUnsupported) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" {
		if out, err := exec.Command("systemctl", "--user", "show-environment").CombinedOutput(); err != nil {
			t.Skipf("no systemd user manager on this runner: %v %s", err, strings.TrimSpace(string(out)))
		}
	}
	home := newHome(t)
	m := &Manager{Backend: b, Registry: reg}
	spec := NewSpec(home, "realtest", exe, os.Getenv("PATH"))
	t.Cleanup(func() {
		if _, err := m.Uninstall(context.Background(), home, "realtest"); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	t.Logf("service %s (%s)", spec.Name, b.Kind())

	running := func(want bool) Status {
		t.Helper()
		deadline := time.Now().Add(hangGuard)
		for {
			st, err := m.Status(ctx, home, "realtest")
			if err != nil {
				t.Fatal(err)
			}
			// The fake serve writes its log just after it takes the lock.
			logged, _ := os.ReadFile(LogPath(home))
			if st.Active == want && (st.ServePID != 0) == want && !st.HandServe &&
				(!want || strings.HasPrefix(string(logged), fmt.Sprintf("serving %d\n", st.ServePID))) {
				return st
			}
			if time.Now().After(deadline) {
				log, _ := os.ReadFile(LogPath(home))
				t.Fatalf("waiting for running=%v: %+v; log %q", want, st, log)
			}
			time.Sleep(250 * time.Millisecond)
		}
	}

	st, err := m.Install(ctx, spec)
	if errors.Is(err, ErrNoLoginSession) || (err == nil && len(st.Notes) > 0 && strings.Contains(st.Notes[0], "no login session")) {
		t.Skip("no login session for launchd on this runner")
	}
	if err != nil {
		t.Fatal(err)
	}
	st = running(true)
	var se *ServingError
	if _, err := HoldServe(home); !errors.As(err, &se) || se.PID != st.ServePID {
		t.Fatalf("a second serve beside the service's (pid %d): %v", st.ServePID, err)
	}
	if !startsAtLogin(t, b, spec.Name) {
		t.Fatal("an installed service does not start at boot or login")
	}
	if _, err := m.Stop(ctx, home, "realtest"); err != nil {
		t.Fatal(err)
	}
	running(false)
	// A person's stop holds it at boot and login, and join's own service
	// step (Ensure) refreshes it and leaves it stopped (task 01a21287-1023).
	// A real reboot is not run: the manager's own enablement stands for it.
	if startsAtLogin(t, b, spec.Name) {
		t.Fatal("a service a person stopped still starts at boot or login")
	}
	st, err = m.Ensure(ctx, spec)
	if err != nil || st.Active || !st.StoppedByPerson || st.State() != "stopped by a person" {
		t.Fatalf("join's service step on a stopped service: %+v %v", st, err)
	}
	time.Sleep(2 * time.Second)
	running(false)
	if startsAtLogin(t, b, spec.Name) {
		t.Fatal("join's service step enabled a service a person stopped")
	}
	if _, err := m.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	running(true)
	if !startsAtLogin(t, b, spec.Name) {
		t.Fatal("a person's start left the service held")
	}
	st, err = m.Uninstall(ctx, home, "realtest")
	if err != nil || st.Installed || st.Active || st.ServePID != 0 {
		t.Fatalf("uninstalled: %+v %v", st, err)
	}
}

// startsAtLogin asks the real manager whether it starts the service at
// boot or login: systemd's enablement, launchd's disable override, the
// task's Enabled setting.
func startsAtLogin(t *testing.T, b Backend, name string) bool {
	t.Helper()
	ctx := context.Background()
	switch b := b.(type) {
	case *Systemd:
		out, _ := b.Run(ctx, "systemctl", "--user", "is-enabled", b.unit(name))
		switch strings.TrimSpace(out) {
		case "enabled":
			return true
		case "disabled":
			return false
		}
		t.Fatalf("systemctl --user is-enabled %s: %q", name, out)
	case *Launchd:
		out, err := b.Run(ctx, "launchctl", "print-disabled", b.domain())
		if err != nil {
			t.Fatalf("launchctl print-disabled: %v %s", err, out)
		}
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, `"`+launchdLabel(name)+`"`) {
				return !strings.Contains(l, "disabled") && !strings.Contains(l, "true")
			}
		}
		return true
	case *Task:
		script := `(Get-ScheduledTask -TaskPath '\aicrew\' -TaskName '` + name + `').Settings.Enabled`
		out, err := b.Run(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
		if err != nil {
			t.Fatalf("the task's Enabled setting: %v %s", err, out)
		}
		return strings.EqualFold(strings.TrimSpace(out), "True")
	}
	t.Fatalf("no enablement probe for %s", b.Kind())
	return false
}

// hangGuard is the one time limit of this package's tests: only a hang
// reaches it.
const hangGuard = 300 * time.Second
