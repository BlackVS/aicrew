package service

import (
	"context"
	"errors"
	"testing"
	"time"
)

// The rows the first external review added (task 01a21287-1023, pull
// request 314, comment 7474091044): a start after the upgrade interrupted
// before its start, the installer's rerun on a service whose person's stop
// was interrupted before its hold, and a person's stop that overlaps an
// automatic start of the same home.

// pause makes a hook that stops its command the first time it runs, until
// the test resumes it.
func pause() (hook func(), reached, resume chan struct{}) {
	reached, resume = make(chan struct{}), make(chan struct{})
	first := true
	return func() {
		if first {
			first = false
			close(reached)
			<-resume
		}
	}, reached, resume
}

// A start after the upgrade that fails (an interruption before the
// backend's start) keeps the flag: the next run starts the service.
func TestAnUpgradeStartInterruptedKeepsItsFlag(t *testing.T) {
	ctx := context.Background()
	home := newHome(t)
	m, f := newManager(t, home)
	spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
	if _, err := m.Install(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if _, stopped, err := m.StopForUpgrade(ctx, home, "sol"); err != nil || !stopped {
		t.Fatal(stopped, err)
	}
	f.startErr = errors.New("interrupted")
	if _, started, err := m.StartAfterUpgrade(ctx, spec); err == nil || started {
		t.Fatalf("the failed start: %v %v", started, err)
	}
	if e, _, _ := m.Registry.Lookup(home); !e.StoppedForUpgrade || e.StoppedByPerson {
		t.Fatalf("the flag after a failed start: %+v", e)
	}
	if _, started, err := m.StartAfterUpgrade(ctx, spec); err != nil || !started || !running(t, m, home) {
		t.Fatalf("the next run's start: %v %v", started, err)
	}
	if e, _, _ := m.Registry.Lookup(home); e.StoppedForUpgrade {
		t.Fatal("the flag outlived the start")
	}
	// The other writers through install still clear it: join on a stopped,
	// unmarked service, and a person's start.
	for _, rerun := range []func() error{
		func() error { _, err := m.Ensure(ctx, spec); return err },
		func() error { _, err := m.Start(ctx, spec); return err },
	} {
		if _, err := m.Registry.Update(home, func(e *Entry) { e.StoppedForUpgrade = true }); err != nil {
			t.Fatal(err)
		}
		_ = f.Stop(ctx, spec.Name)
		if err := rerun(); err != nil {
			t.Fatal(err)
		}
		if e, _, _ := m.Registry.Lookup(home); e.StoppedForUpgrade || !running(t, m, home) {
			t.Fatalf("after join or a start: %+v", e)
		}
	}
}

// A person's stop interrupted before its hold leaves the service marked,
// stopped and enabled. The installer's next run holds it, and starts
// nothing; the next boot does not start it.
func TestTheInstallerHoldsAStopInterruptedBeforeItsHold(t *testing.T) {
	ctx := context.Background()
	home := newHome(t)
	m, f := newManager(t, home)
	spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
	if _, err := m.Install(ctx, spec); err != nil {
		t.Fatal(err)
	}
	f.holdErr = errors.New("interrupted")
	if _, err := m.Stop(ctx, home, "sol"); err == nil {
		t.Fatal("the failed hold was not reported")
	}
	f.holdErr = nil
	if f.held[spec.Name] {
		t.Fatal("held before the installer ran")
	}
	if _, stopped, err := m.StopForUpgrade(ctx, home, "sol"); err != nil || stopped {
		t.Fatalf("the installer's stop: %v %v", stopped, err)
	}
	if !f.held[spec.Name] {
		t.Fatal("the installer's stop did not hold a service a person stopped")
	}
	if _, started, err := m.StartAfterUpgrade(ctx, spec); err != nil || started {
		t.Fatalf("the installer's start: %v %v", started, err)
	}
	f.boot(ctx)
	if running(t, m, home) {
		t.Fatal("the boot after the installer started it")
	}
	// Marked and running (that interrupted stop, then a boot): the
	// installer stops it, holds it and does not start it again.
	f.held[spec.Name] = false
	f.boot(ctx)
	if _, stopped, err := m.StopForUpgrade(ctx, home, "sol"); err != nil || !stopped || !f.held[spec.Name] {
		t.Fatalf("the installer's stop of a marked, running service: %v %v held %v", stopped, err, f.held[spec.Name])
	}
	if _, started, _ := m.StartAfterUpgrade(ctx, spec); started || running(t, m, home) {
		t.Fatal("the installer started a service a person stopped")
	}
}

// An automatic start stopped between its reading of the entry and its
// start, while a person's stop of the same home is run: the stop waits for
// the home's lock, then marks, stops and holds the service. Without the
// lock the automatic start would overwrite the mark and start it after the
// stop had answered.
func TestAPersonsStopDuringJoinsStart(t *testing.T) {
	ctx := context.Background()
	home := newHome(t)
	m, f := newManager(t, home)
	spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
	if _, err := m.Install(ctx, spec); err != nil {
		t.Fatal(err)
	}
	_ = f.Stop(ctx, spec.Name) // stopped, not by a person: join starts it
	hook, reached, resume := pause()
	f.onInstall = hook
	joined := make(chan error, 1)
	go func() { _, err := m.Ensure(ctx, spec); joined <- err }()
	<-reached
	stopped := make(chan error, 1)
	go func() { _, err := m.Stop(ctx, home, "sol"); stopped <- err }()
	select {
	case err := <-stopped:
		t.Fatalf("the person's stop ran inside join's start: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if e, _, _ := m.Registry.Lookup(home); e.StoppedByPerson {
		t.Fatal("the mark was written inside join's start")
	}
	close(resume)
	if err := <-joined; err != nil {
		t.Fatal(err)
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	st, _ := m.Status(ctx, home, "sol")
	if st.Active || !st.StoppedByPerson || !f.held[spec.Name] {
		t.Fatalf("after both: %+v held %v", st, f.held[spec.Name])
	}
}

// The review's order: a person's stop runs to its end while an automatic
// start (join's, the installer's) waits; the automatic start then reads the
// mark and starts nothing. The stop is paused at its hold, its last backend
// call.
func TestAnAutomaticStartAfterAPersonsStop(t *testing.T) {
	for _, auto := range []string{"join", "installer"} {
		t.Run(auto, func(t *testing.T) {
			ctx := context.Background()
			home := newHome(t)
			m, f := newManager(t, home)
			spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
			if _, err := m.Install(ctx, spec); err != nil {
				t.Fatal(err)
			}
			if auto == "installer" {
				if _, stopped, err := m.StopForUpgrade(ctx, home, "sol"); err != nil || !stopped {
					t.Fatal(stopped, err)
				}
			}
			hook, reached, resume := pause()
			f.onHold = hook
			stopped := make(chan error, 1)
			go func() { _, err := m.Stop(ctx, home, "sol"); stopped <- err }()
			<-reached
			started := make(chan bool, 1)
			go func() {
				if auto == "join" {
					st, _ := m.Ensure(ctx, spec)
					started <- st.Active
				} else {
					_, ok, _ := m.StartAfterUpgrade(ctx, spec)
					started <- ok
				}
			}()
			select {
			case <-started:
				t.Fatal("the automatic start ran inside the person's stop")
			case <-time.After(300 * time.Millisecond):
			}
			close(resume)
			if err := <-stopped; err != nil {
				t.Fatal(err)
			}
			if <-started || running(t, m, home) {
				t.Fatal("the automatic start started a service a person stopped")
			}
			if e, _, _ := m.Registry.Lookup(home); !e.StoppedByPerson || e.StoppedForUpgrade || !f.held[spec.Name] {
				t.Fatalf("after both: %+v held %v", e, f.held[spec.Name])
			}
		})
	}
}

// A command that waits longer than LockWait for the home's lock changes
// nothing and says why.
func TestABusyHomeChangesNothing(t *testing.T) {
	ctx := context.Background()
	home := newHome(t)
	m, f := newManager(t, home)
	spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
	if _, err := m.Install(ctx, spec); err != nil {
		t.Fatal(err)
	}
	unlock, err := m.lockHome(home)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	m.LockWait = 100 * time.Millisecond
	calls := len(f.calls)
	if _, err := m.Stop(ctx, home, "sol"); !errors.Is(err, ErrHomeBusy) {
		t.Fatalf("a busy home's stop: %v", err)
	}
	if e, _, _ := m.Registry.Lookup(home); e.StoppedByPerson || len(f.calls) != calls || !running(t, m, home) {
		t.Fatalf("a busy home's stop changed it: %+v %v", e, f.calls[calls:])
	}
	if _, err := m.Ensure(ctx, spec); !errors.Is(err, ErrHomeBusy) {
		t.Fatalf("a busy home's join: %v", err)
	}
}
