package service

import (
	"context"
	"errors"
	"strings"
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
	if _, started, err := m.StartAfterUpgrade(ctx, spec.Home, spec.Label, specOf(spec)); err == nil || started {
		t.Fatalf("the failed start: %v %v", started, err)
	}
	if e, _, _ := m.Registry.Lookup(home); !e.StoppedForUpgrade || e.StoppedByPerson {
		t.Fatalf("the flag after a failed start: %+v", e)
	}
	if _, started, err := m.StartAfterUpgrade(ctx, spec.Home, spec.Label, specOf(spec)); err != nil || !started || !running(t, m, home) {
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
// stopped and enabled. The installer's start, which every run of the
// installer passes (also one that finds both binaries current and stops
// nothing), holds it and starts nothing; the next boot does not start it.
// Marked and running (that interrupted stop, then a boot): the installer's
// stop stops it and flags it, and its start clears the flag, holds it and
// does not start it.
func TestTheInstallerHoldsAStopInterruptedBeforeItsHold(t *testing.T) {
	for _, path := range []string{"current pair", "agent swapped"} {
		t.Run(path, func(t *testing.T) {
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
			if path == "agent swapped" {
				if _, stopped, err := m.StopForUpgrade(ctx, home, "sol"); err != nil || stopped {
					t.Fatalf("the installer's stop: %v %v", stopped, err)
				}
			}
			st, started, err := m.StartAfterUpgrade(ctx, spec.Home, spec.Label, specOf(spec))
			if err != nil || started || st.Name != "" {
				t.Fatalf("the installer's start: %+v %v %v", st, started, err)
			}
			if !f.held[spec.Name] {
				t.Fatal("the installer's start did not hold a service a person stopped")
			}
			f.boot(ctx)
			if running(t, m, home) {
				t.Fatal("the boot after the installer started it")
			}
		})
	}
	t.Run("marked and running", func(t *testing.T) {
		ctx := context.Background()
		home := newHome(t)
		m, f := newManager(t, home)
		spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
		if _, err := m.Install(ctx, spec); err != nil {
			t.Fatal(err)
		}
		f.holdErr = errors.New("interrupted")
		_, _ = m.Stop(ctx, home, "sol")
		f.holdErr = nil
		f.boot(ctx)
		if _, stopped, err := m.StopForUpgrade(ctx, home, "sol"); err != nil || !stopped {
			t.Fatalf("the installer's stop of a marked, running service: %v %v", stopped, err)
		}
		if _, started, err := m.StartAfterUpgrade(ctx, spec.Home, spec.Label, specOf(spec)); err != nil || started || running(t, m, home) {
			t.Fatalf("the installer started a service a person stopped: %v %v", started, err)
		}
		if e, _, _ := m.Registry.Lookup(home); !e.StoppedByPerson || e.StoppedForUpgrade || !f.held[spec.Name] {
			t.Fatalf("after the installer: %+v held %v", e, f.held[spec.Name])
		}
	})
}

// A launchd start with no login session (Y2): the service is enabled and
// loads at the next login. The installer's start does not count it as
// started, clears its flag, and says so; the command does not list it.
func TestAnUpgradeStartWithNoLoginSession(t *testing.T) {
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
	f.startErr = ErrNoLoginSession
	st, started, err := m.StartAfterUpgrade(ctx, spec.Home, spec.Label, specOf(spec))
	if err != nil || started || !st.AtLogin || st.Active || f.held[spec.Name] {
		t.Fatalf("no login session: %+v %v %v held %v", st, started, err, f.held[spec.Name])
	}
	if e, _, _ := m.Registry.Lookup(home); e.StoppedForUpgrade {
		t.Fatal("the flag outlived a start deferred to the login")
	}
}

// The spec is read only for a home the start starts: a marked home, and an
// unflagged one, are handled without it.
func TestTheUpgradeStartReadsTheSpecOnlyToStart(t *testing.T) {
	ctx := context.Background()
	home := newHome(t)
	m, _ := newManager(t, home)
	spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
	if _, err := m.Install(ctx, spec); err != nil {
		t.Fatal(err)
	}
	broken := func() (Spec, error) { return Spec{}, errors.New("not a usable agent home") }
	if _, started, err := m.StartAfterUpgrade(ctx, home, "sol", broken); err != nil || started {
		t.Fatalf("an unflagged home: %v %v", started, err)
	}
	if _, err := m.Stop(ctx, home, "sol"); err != nil {
		t.Fatal(err)
	}
	if _, started, err := m.StartAfterUpgrade(ctx, home, "sol", broken); err != nil || started {
		t.Fatalf("a marked home: %v %v", started, err)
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
					_, ok, _ := m.StartAfterUpgrade(ctx, spec.Home, spec.Label, specOf(spec))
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

// A flagged home whose service already runs (review 3's Z1): a run
// interrupted after its start and before it cleared the flag, or a stop of
// StopForUpgrade that failed. The next start leaves it as it is, starts
// nothing, lists nothing and clears the flag.
func TestAnUpgradeStartOfARunningFlaggedService(t *testing.T) {
	for _, how := range []string{"interrupted after the start", "the upgrade stop failed"} {
		t.Run(how, func(t *testing.T) {
			ctx := context.Background()
			home := newHome(t)
			m, f := newManager(t, home)
			spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
			if _, err := m.Install(ctx, spec); err != nil {
				t.Fatal(err)
			}
			if how == "interrupted after the start" {
				// The start succeeded; the run ended before the flag went.
				if _, err := m.Registry.Update(home, func(e *Entry) { e.StoppedForUpgrade = true }); err != nil {
					t.Fatal(err)
				}
			} else {
				f.stopErr = errors.New("stop failed")
				if _, stopped, err := m.StopForUpgrade(ctx, home, "sol"); err == nil || stopped {
					t.Fatalf("the failed stop: %v %v", stopped, err)
				}
			}
			if !running(t, m, home) {
				t.Fatal("the service does not run before the start")
			}
			if e, ok, err := m.Registry.Lookup(home); err != nil || !ok || !e.StoppedForUpgrade {
				t.Fatalf("before the start: entry %v, %+v, %v", ok, e, err)
			}
			f.calls = nil
			st, started, err := m.StartAfterUpgrade(ctx, home, "sol", specOf(spec))
			if err != nil || started || st.Name != "" {
				t.Fatalf("the start of a running service: %+v %v %v", st, started, err)
			}
			for _, c := range f.calls {
				if strings.HasPrefix(c, "install ") || strings.HasPrefix(c, "start ") {
					t.Fatalf("the start acted on a running service: %v", f.calls)
				}
			}
			if e, ok, err := m.Registry.Lookup(home); err != nil || !ok || e.StoppedForUpgrade {
				t.Fatalf("after the start: entry %v, %+v, %v", ok, e, err)
			}
			if !running(t, m, home) {
				t.Fatal("the service stopped")
			}
		})
	}
}

// A flagged service on its way down (systemd's deactivating: the
// installer's stop was ended before its unit had stopped), met by the
// installer's start at once: the start waits for the stop and starts it,
// lists it, and clears the flag after the start. A failed start keeps the
// flag for the next run, and nothing is listed.
func TestAnUpgradeStartOfAServiceOnItsWayDown(t *testing.T) {
	for _, startFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "started", true: "the start fails"}[startFails], func(t *testing.T) {
			ctx := context.Background()
			home := newHome(t)
			m, f := newManager(t, home)
			spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
			if _, err := m.Install(ctx, spec); err != nil {
				t.Fatal(err)
			}
			// The installer's stop wrote the flag; its unit was still going
			// down when the stopping command was ended.
			if _, err := m.Registry.Update(home, func(e *Entry) { e.StoppedForUpgrade = true }); err != nil {
				t.Fatal(err)
			}
			f.down[spec.Name] = true
			if startFails {
				f.startErr = errors.New("start failed")
			}
			f.calls = nil
			st, started, err := m.StartAfterUpgrade(ctx, home, "sol", specOf(spec))
			e, ok, lerr := m.Registry.Lookup(home)
			if lerr != nil || !ok {
				t.Fatalf("the entry: %v %v", ok, lerr)
			}
			if startFails {
				if err == nil || started || !e.StoppedForUpgrade {
					t.Fatalf("a failed start: %+v %v %v flag %v", st, started, err, e.StoppedForUpgrade)
				}
				return
			}
			if err != nil || !started || st.Name == "" || !st.Active || e.StoppedForUpgrade {
				t.Fatalf("the start of a service on its way down: %+v %v %v flag %v", st, started, err, e.StoppedForUpgrade)
			}
			if got := strings.Join(f.calls, ","); !strings.Contains(got, "install "+spec.Name) || !strings.Contains(got, "start "+spec.Name) {
				t.Fatalf("calls: %v", f.calls)
			}
			if !running(t, m, home) {
				t.Fatal("not running after the start")
			}
		})
	}
	// The first read fails (review 1's W1), while the unit is on its way
	// down: the error is reported, nothing is started or listed, and the
	// flag stays for the next run.
	t.Run("the first read fails", func(t *testing.T) {
		ctx := context.Background()
		home := newHome(t)
		m, f := newManager(t, home)
		spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
		if _, err := m.Install(ctx, spec); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Registry.Update(home, func(e *Entry) { e.StoppedForUpgrade = true }); err != nil {
			t.Fatal(err)
		}
		f.down[spec.Name] = true
		f.stoppingErr = errors.New("Failed to connect to user scope bus")
		f.calls = nil
		st, started, err := m.StartAfterUpgrade(ctx, home, "sol", specOf(spec))
		e, ok, _ := m.Registry.Lookup(home)
		if err == nil || started || st.Name != "" || !ok || !e.StoppedForUpgrade {
			t.Fatalf("a failed read: %+v %v %v entry %v flag %v", st, started, err, ok, e.StoppedForUpgrade)
		}
		for _, c := range f.calls {
			if strings.HasPrefix(c, "install ") || strings.HasPrefix(c, "start ") {
				t.Fatalf("acted after a failed read: %v", f.calls)
			}
		}
	})
	// The unit goes down between the start's two reads of its state: on its
	// way down at the first, down at the second. It is started.
	t.Run("down between the reads", func(t *testing.T) {
		ctx := context.Background()
		home := newHome(t)
		m, f := newManager(t, home)
		spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
		if _, err := m.Install(ctx, spec); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Registry.Update(home, func(e *Entry) { e.StoppedForUpgrade = true }); err != nil {
			t.Fatal(err)
		}
		f.down[spec.Name], f.downAfter = true, 1
		st, started, err := m.StartAfterUpgrade(ctx, home, "sol", specOf(spec))
		e, ok, _ := m.Registry.Lookup(home)
		if err != nil || !started || st.Name == "" || !ok || e.StoppedForUpgrade || !running(t, m, home) {
			t.Fatalf("down between the reads: %+v %v %v entry %v flag %v", st, started, err, ok, e.StoppedForUpgrade)
		}
	})
}
