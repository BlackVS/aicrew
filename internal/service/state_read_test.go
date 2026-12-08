package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A state read that could not be read (systemctl without the user bus) is
// an error, not "not running": a person's stop, the installer's stop and a
// person's restart report it and act on nothing, where they once exited 0
// with the service still running.
func TestAStateThatCouldNotBeRead(t *testing.T) {
	bus := errors.New("systemctl --user is-active: Failed to connect to user scope bus")
	setup := func(t *testing.T) (*Manager, *fakeBackend, string, Spec) {
		t.Helper()
		home := newHome(t)
		m, f := newManager(t, home)
		spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
		if _, err := m.Install(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
		f.calls = nil
		f.stateErr = bus
		return m, f, home, spec
	}
	acted := func(t *testing.T, f *fakeBackend) {
		t.Helper()
		for _, c := range f.calls {
			for _, verb := range []string{"stop ", "start ", "install ", "remove ", "hold "} {
				if strings.HasPrefix(c, verb) {
					t.Fatalf("acted on a state it could not read: %v", f.calls)
				}
			}
		}
	}
	ctx := context.Background()

	t.Run("status", func(t *testing.T) {
		m, f, home, _ := setup(t)
		// No state line beside the error: not "not installed" or "stopped".
		if st, err := m.Status(ctx, home, "sol"); !errors.Is(err, bus) || st.Name != "" {
			t.Fatalf("Status = %+v %v", st, err)
		}
		acted(t, f)
	})

	t.Run("a person's stop", func(t *testing.T) {
		m, f, home, _ := setup(t)
		if _, err := m.Stop(ctx, home, "sol"); !errors.Is(err, bus) {
			t.Fatalf("Stop = %v, want the read's error", err)
		}
		acted(t, f)
		// The mark written before the stop stays; the rerun stops it.
		if e, ok, err := m.Registry.Lookup(home); err != nil || !ok || !e.StoppedByPerson {
			t.Fatalf("the mark: %v %+v %v", ok, e, err)
		}
		if !running(t, m, home) {
			t.Fatal("the service stopped")
		}
		if _, err := m.Stop(ctx, home, "sol"); err != nil || running(t, m, home) {
			t.Fatalf("the rerun of the stop: %v", err)
		}
	})

	t.Run("the installer's stop", func(t *testing.T) {
		m, f, home, _ := setup(t)
		st, stopped, err := m.StopForUpgrade(ctx, home, "sol")
		if !errors.Is(err, bus) || stopped || st.Name != "" ||
			!strings.Contains(err.Error(), "runs the previous binary until it is restarted") {
			t.Fatalf("StopForUpgrade = %+v %v %v", st, stopped, err)
		}
		acted(t, f)
		if e, ok, err := m.Registry.Lookup(home); err != nil || !ok || e.StoppedForUpgrade {
			t.Fatalf("the flag: %v %+v %v", ok, e, err)
		}
		if !running(t, m, home) {
			t.Fatal("the service stopped")
		}
	})

	t.Run("a person's restart", func(t *testing.T) {
		m, f, home, spec := setup(t)
		if _, err := m.Restart(ctx, spec); !errors.Is(err, bus) {
			t.Fatalf("Restart = %v, want the read's error", err)
		}
		acted(t, f)
		if !running(t, m, home) {
			t.Fatal("the service stopped")
		}
	})
}

// A read after a command's first one that could not be read: each error
// says what it left, where the command had already acted (#317, return 1:
// B1, C1, C2).
func TestALaterStateThatCouldNotBeRead(t *testing.T) {
	bus := errors.New("systemctl --user is-active: Failed to connect to user scope bus")
	ctx := context.Background()
	// A home with a space, and with --home in its path: each message names
	// its subcommand and the home apart, never a command line composed with
	// the raw path (#317, return 2; 01a251f7-15f2).
	setup := func(t *testing.T) (*Manager, *fakeBackend, string, Spec) {
		t.Helper()
		home := filepath.Join(t.TempDir(), "member one --home x")
		if err := os.MkdirAll(filepath.Join(home, "state"), 0o700); err != nil {
			t.Fatal(err)
		}
		m, f := newManager(t, home)
		spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
		if _, err := m.Install(ctx, spec); err != nil {
			t.Fatal(err)
		}
		return m, f, home, spec
	}
	fail := func(f *fakeBackend, n int) { f.stateErr, f.stateErrAt = bus, n }
	names := func(t *testing.T, err error, sub, home string) {
		t.Helper()
		// The home is cut out before the check for --home: a path may hold
		// that text.
		msg := err.Error()
		if !strings.Contains(msg, "`aicrew-agent service "+sub+"`") || !strings.Contains(msg, "for the home "+home) ||
			strings.Contains(strings.ReplaceAll(msg, home, ""), "--home") {
			t.Fatalf("the message does not name `aicrew-agent service %s` and the home %q apart: %s", sub, home, msg)
		}
	}

	t.Run("the installer's stop, its stop's read", func(t *testing.T) {
		m, f, home, _ := setup(t)
		fail(f, 2)
		_, stopped, err := m.StopForUpgrade(ctx, home, "sol")
		if !errors.Is(err, bus) || stopped || !strings.Contains(err.Error(), "runs the previous binary until it is restarted") {
			t.Fatalf("StopForUpgrade = %v %v", stopped, err)
		}
		names(t, err, "restart", home)
		// The flag was written before the read; the start finds the
		// service running and clears it, as for any failed upgrade stop.
		if e, ok, err := m.Registry.Lookup(home); err != nil || !ok || !e.StoppedForUpgrade {
			t.Fatalf("the flag: %v %+v %v", ok, e, err)
		}
		if !running(t, m, home) {
			t.Fatal("the service stopped")
		}
	})

	t.Run("a person's stop, its hold's read", func(t *testing.T) {
		m, f, home, spec := setup(t)
		fail(f, 2)
		_, err := m.Stop(ctx, home, "sol")
		if !errors.Is(err, bus) || !strings.Contains(err.Error(), "the hold could not be confirmed: the service may start again at the next boot or login") {
			t.Fatalf("Stop = %v", err)
		}
		names(t, err, "stop", home)
		if running(t, m, home) || f.held[spec.Name] {
			t.Fatalf("stopped and not held: running %v, held %v", running(t, m, home), f.held[spec.Name])
		}
		if _, err := m.Stop(ctx, home, "sol"); err != nil || !f.held[spec.Name] {
			t.Fatalf("the rerun of the stop: %v, held %v", err, f.held[spec.Name])
		}
	})

	t.Run("the installer's stop, its serve's wait after a done stop", func(t *testing.T) {
		m, f, home, spec := setup(t)
		m.StopWait = 50 * time.Millisecond
		f.stopKeeps = true // the backend's stop is done; the serve still runs
		defer f.running[spec.Name]()
		_, stopped, err := m.StopForUpgrade(ctx, home, "sol")
		if err == nil || stopped || !strings.Contains(err.Error(), "still runs") || strings.Contains(err.Error(), "not stopped") {
			t.Fatalf("StopForUpgrade = %v %v, want the wait's error alone", stopped, err)
		}
		if e, ok, err := m.Registry.Lookup(home); err != nil || !ok || !e.StoppedForUpgrade {
			t.Fatalf("the flag: %v %+v %v", ok, e, err)
		}
	})

	t.Run("a person's stop, its hold", func(t *testing.T) {
		m, f, home, spec := setup(t)
		f.holdErr = errors.New("systemctl --user disable: failed")
		_, err := m.Stop(ctx, home, "sol")
		if err == nil || !strings.Contains(err.Error(), "the hold could not be confirmed: the service may start again at the next boot or login") {
			t.Fatalf("Stop = %v", err)
		}
		names(t, err, "stop", home)
		if running(t, m, home) || f.held[spec.Name] {
			t.Fatalf("stopped and not held: running %v, held %v", running(t, m, home), f.held[spec.Name])
		}
		f.holdErr = nil
		if _, err := m.Stop(ctx, home, "sol"); err != nil || !f.held[spec.Name] {
			t.Fatalf("the rerun of the stop: %v, held %v", err, f.held[spec.Name])
		}
	})

	t.Run("a repeated stop of a held service, its hold's read", func(t *testing.T) {
		m, f, home, spec := setup(t)
		if _, err := m.Stop(ctx, home, "sol"); err != nil || !f.held[spec.Name] {
			t.Fatalf("the first stop: %v, held %v", err, f.held[spec.Name])
		}
		fail(f, 2) // the stop's read answers inactive; the hold's read fails
		_, err := m.Stop(ctx, home, "sol")
		if !errors.Is(err, bus) || !strings.Contains(err.Error(), "may start again") || strings.Contains(err.Error(), "starts again") {
			t.Fatalf("Stop = %v", err)
		}
		names(t, err, "stop", home)
		if running(t, m, home) || !f.held[spec.Name] {
			t.Fatal("the repeated stop changed the held service")
		}
	})

	t.Run("a person's restart, its install's read", func(t *testing.T) {
		m, f, home, spec := setup(t)
		fail(f, 2)
		_, err := m.Restart(ctx, spec)
		if !errors.Is(err, bus) || !strings.Contains(err.Error(), "stopped for the restart and not started again") {
			t.Fatalf("Restart = %v", err)
		}
		names(t, err, "start", home)
		if running(t, m, home) {
			t.Fatal("the service runs")
		}
	})

	t.Run("a restart of a service that was not running", func(t *testing.T) {
		m, f, _, spec := setup(t)
		if err := f.Stop(ctx, spec.Name); err != nil {
			t.Fatal(err)
		}
		fail(f, 2)
		if _, err := m.Restart(ctx, spec); !errors.Is(err, bus) || strings.Contains(err.Error(), "stopped for the restart") {
			t.Fatalf("Restart = %v, want the read's error alone", err)
		}
	})

	t.Run("a restart whose read after its start fails", func(t *testing.T) {
		m, f, home, spec := setup(t)
		fail(f, 3)
		if _, err := m.Restart(ctx, spec); !errors.Is(err, bus) || strings.Contains(err.Error(), "not started again") {
			t.Fatalf("Restart = %v, want the read's error alone", err)
		}
		if !running(t, m, home) {
			t.Fatal("the restart did not start it")
		}
	})
}
