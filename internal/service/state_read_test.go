package service

import (
	"context"
	"errors"
	"strings"
	"testing"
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
