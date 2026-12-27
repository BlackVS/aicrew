package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/BlackVS/aicrew/internal/filelock"
)

// Manager keeps the homes' services: the backend's registrations, the
// registry, and the serve lock that tells whose serve runs.
type Manager struct {
	Backend  Backend
	Registry Registry
	// Kill stops a serve's process by its PID, where stopping the service
	// leaves it running (Backend.OrphansServe). Default: os.Process.Kill.
	Kill func(pid int) error
	// StopWait bounds the wait for a stopped service's serve to end.
	StopWait time.Duration
	// LockWait bounds the wait for a home's service lock (lockHome).
	LockWait time.Duration
	poll     time.Duration
}

// Status is a home's service as it stands.
type Status struct {
	Name      string `json:"name"`
	Home      string `json:"home"`
	Kind      string `json:"manager"`
	Installed bool   `json:"installed"`
	Active    bool   `json:"running"`
	ServePID  int    `json:"serve_pid,omitempty"`  // the service's serve
	HandPID   int    `json:"hand_pid,omitempty"`   // a serve started by hand
	HandServe bool   `json:"hand_serve,omitempty"` // a serve started by hand runs (its PID may be unknown)
	// StoppedByPerson: a person stopped it, and it stays stopped until a
	// person starts it (Entry.StoppedByPerson).
	StoppedByPerson bool `json:"stopped_by_person,omitempty"`
	// AtLogin: the start found no login session (launchd): the service is
	// enabled and loads at the next login, and does not run now.
	AtLogin bool     `json:"starts_at_login,omitempty"`
	Notes   []string `json:"notes,omitempty"`
}

// State is the status in one word or phrase, as check and status print it.
func (s Status) State() string {
	switch {
	case s.HandServe && s.HandPID != 0:
		return fmt.Sprintf("started by hand, pid %d", s.HandPID)
	case s.HandServe:
		return "started by hand"
	case !s.Installed:
		return "not installed"
	case !s.Active && s.StoppedByPerson:
		return "stopped by a person"
	case s.Active && s.ServePID != 0:
		return fmt.Sprintf("running, pid %d", s.ServePID)
	case s.Active:
		return "running"
	}
	return "stopped"
}

// HandStartedError refuses to start a service beside a serve started by
// hand: two would fence each other's session.
type HandStartedError struct {
	Home string
	PID  int
}

func (e *HandStartedError) Error() string {
	return e.Fact() + "; stop it (Ctrl-C in its terminal), then run " +
		"`aicrew-agent service start` for the home " + e.Home + ": from then on the service runs it"
}

// Fact is the error without the step that ends in a start.
func (e *HandStartedError) Fact() string {
	who := "an aicrew-agent serve started by hand"
	if e.PID != 0 {
		who += fmt.Sprintf(" (pid %d)", e.PID)
	}
	return who + " is running for " + e.Home
}

// ErrNotInstalled is the answer for a home without a service.
var ErrNotInstalled = errors.New("this home has no service")

func (m *Manager) stopWait() time.Duration {
	if m.StopWait > 0 {
		return m.StopWait
	}
	return 75 * time.Second // beyond the unit's TimeoutStopSec
}

func (m *Manager) pollEvery() time.Duration {
	if m.poll > 0 {
		return m.poll
	}
	return 200 * time.Millisecond
}

// name is the home's registered service name, or the one its label gives.
func (m *Manager) name(home, label string) (string, error) {
	e, ok, err := m.Registry.Lookup(home)
	if err != nil {
		return "", err
	}
	if ok {
		return e.Name, nil
	}
	return Name(home, label), nil
}

// Status reports the home's service.
func (m *Manager) Status(ctx context.Context, home, label string) (Status, error) {
	name, err := m.name(home, label)
	if err != nil {
		return Status{}, err
	}
	return m.status(ctx, home, name)
}

func (m *Manager) status(ctx context.Context, home, name string) (Status, error) {
	st := Status{Name: name, Home: home, Kind: m.Backend.Kind()}
	installed, active, err := m.Backend.State(ctx, name)
	if err != nil {
		// No state line: a state that could not be read is not "not
		// installed" or "stopped".
		return Status{}, err
	}
	st.Installed, st.Active = installed, active
	e, ok, err := m.Registry.Lookup(home)
	if err != nil {
		return st, err
	}
	st.StoppedByPerson = ok && e.StoppedByPerson
	pid, serving, err := Serving(home)
	if err != nil {
		return st, err
	}
	switch {
	case serving && active:
		st.ServePID = pid
	case serving:
		st.HandServe, st.HandPID = true, pid
	}
	return st, nil
}

// lockHome takes the home's service lock: one command at a time changes a
// home's service, from its reading of the registry entry to the end of its
// backend action, so an automatic start never acts on an entry a person's
// stop changed after it was read. It is an operating-system lock
// (filelock), released however the command ends. The registry's own lock is
// always taken inside it, never around it, and a command holds one home's
// lock at a time (--all goes home by home). Every method that changes a
// home's service takes it once, at its entry; the lower-case methods run
// under it.
func (m *Manager) lockHome(home string) (func(), error) {
	dir := filepath.Join(m.Registry.Dir(), "locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	wait := m.LockWait
	if wait <= 0 {
		wait = 3 * time.Minute // beyond a stop's own wait, twice
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	unlock, err := filelock.Lock(ctx, filepath.Join(dir, Name(home, "")+".lock"))
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("%w: another aicrew-agent service command is still working on %s after %s; nothing was changed, "+
			"run the command again when it has finished", ErrHomeBusy, home, wait)
	}
	return unlock, err
}

// ErrHomeBusy: the wait for a home's service lock ran out.
var ErrHomeBusy = errors.New("the home's service is busy")

// Install writes and registers the home's service and starts it, or
// refreshes and starts an installed one: the definition is rendered again
// from spec, so a moved binary or a new PATH takes effect. It is a person's
// command (service install, start, restart): it ends a stop by a person.
// A serve started by hand is reported, and nothing is changed.
func (m *Manager) Install(ctx context.Context, spec Spec) (Status, error) {
	unlock, err := m.lockHome(spec.Home)
	if err != nil {
		return Status{}, err
	}
	defer unlock()
	return m.install(ctx, spec, Entry{})
}

// install registers the home's service enabled, with marks' flags, and
// starts it.
func (m *Manager) install(ctx context.Context, spec Spec, marks Entry) (Status, error) {
	st, _, err := m.installStarted(ctx, spec, marks)
	return st, err
}

// installStarted is install; started says whether the backend's start was
// done (or left to the next login), so an error after it is not an error
// of the start.
func (m *Manager) installStarted(ctx context.Context, spec Spec, marks Entry) (st Status, started bool, err error) {
	spec.Held = false
	st, err = m.register(ctx, spec, marks)
	if err != nil {
		return st, false, err
	}
	var notes []string
	atLogin := false
	if err := m.Backend.Start(ctx, spec.Name); errors.Is(err, ErrNoLoginSession) {
		notes, atLogin = append(notes, err.Error()), true
	} else if err != nil {
		return st, false, err
	}
	st, err = m.status(ctx, spec.Home, spec.Name)
	st.AtLogin = atLogin
	st.Notes = append(notes, m.Backend.Notes(ctx)...)
	return st, true, err
}

// Ensure is join's service step: Install, except for a home whose service
// a person stopped. That one's definition is refreshed and stays held, and
// it is not started: the person starts it.
func (m *Manager) Ensure(ctx context.Context, spec Spec) (Status, error) {
	unlock, err := m.lockHome(spec.Home)
	if err != nil {
		return Status{}, err
	}
	defer unlock()
	e, ok, err := m.Registry.Lookup(spec.Home)
	if err != nil {
		return Status{}, err
	}
	if !ok || !e.StoppedByPerson {
		return m.install(ctx, spec, Entry{})
	}
	spec.Held = true
	st, err := m.register(ctx, spec, Entry{StoppedByPerson: true})
	if err != nil {
		return st, err
	}
	return m.status(ctx, spec.Home, spec.Name)
}

// register writes the home's definition, renaming its service after a
// label change, and records the entry with marks' flags.
func (m *Manager) register(ctx context.Context, spec Spec, marks Entry) (Status, error) {
	old, had, err := m.Registry.Lookup(spec.Home)
	if err != nil {
		return Status{}, err
	}
	// Whose serve runs is judged by the service as registered: a changed
	// label renames it below.
	current := spec.Name
	if had {
		current = old.Name
	}
	st, err := m.status(ctx, spec.Home, current)
	if err != nil {
		return st, err
	}
	if st.HandServe {
		return st, &HandStartedError{Home: spec.Home, PID: st.HandPID}
	}
	if had && old.Name != spec.Name {
		// The label changed: the old name's service goes first.
		if err := m.stop(ctx, spec.Home, old.Name); err != nil {
			return st, err
		}
		if err := m.Backend.Remove(ctx, old.Name); err != nil {
			return st, err
		}
	}
	if err := m.Backend.Install(ctx, spec); err != nil {
		return st, err
	}
	marks.Home, marks.Label, marks.Name = spec.Home, spec.Label, spec.Name
	return st, m.Registry.Put(marks)
}

// Start starts an installed service, refreshing its definition from spec
// first, as Install does, and ends a stop by a person.
func (m *Manager) Start(ctx context.Context, spec Spec) (Status, error) {
	unlock, err := m.lockHome(spec.Home)
	if err != nil {
		return Status{}, err
	}
	defer unlock()
	if _, ok, err := m.Registry.Lookup(spec.Home); err != nil {
		return Status{}, err
	} else if !ok {
		st, _ := m.status(ctx, spec.Home, spec.Name)
		return st, ErrNotInstalled
	}
	return m.install(ctx, spec, Entry{})
}

// Restart stops the service without marking it, then starts it as Start
// does: a person's restart ends a stop by a person, too.
func (m *Manager) Restart(ctx context.Context, spec Spec) (Status, error) {
	unlock, err := m.lockHome(spec.Home)
	if err != nil {
		return Status{}, err
	}
	defer unlock()
	if _, ok, err := m.Registry.Lookup(spec.Home); err != nil {
		return Status{}, err
	} else if !ok {
		st, _ := m.status(ctx, spec.Home, spec.Name)
		return st, ErrNotInstalled
	}
	name, err := m.name(spec.Home, spec.Label)
	if err != nil {
		return Status{}, err
	}
	stopped, err := m.stopRunning(ctx, spec.Home, name)
	if err != nil {
		st, _ := m.status(ctx, spec.Home, name)
		return st, err
	}
	st, started, err := m.installStarted(ctx, spec, Entry{})
	if err != nil && stopped && !started {
		// Its own stop took it down; nothing started it again.
		err = fmt.Errorf("%w; the service was stopped for the restart and not started again: `aicrew-agent service start` for the home %s", err, spec.Home)
	}
	return st, err
}

// stopper is a backend that can tell a service on its way down from one
// that runs; only systemd has that state.
type stopper interface {
	Stopping(ctx context.Context, name string) (bool, error)
}

// stopping says whether the backend reports the service as on its way down.
func (m *Manager) stopping(ctx context.Context, name string) (bool, error) {
	s, ok := m.Backend.(stopper)
	if !ok {
		return false, nil
	}
	return s.Stopping(ctx, name)
}

// StopForUpgrade is the installer's stop before its swap: a running
// service is flagged as stopped for the upgrade, then stopped; any other is
// left as it is. stopped says whether this call stopped it. A service a
// person stopped is held again by StartAfterUpgrade, the one step every
// run of the installer passes.
func (m *Manager) StopForUpgrade(ctx context.Context, home, label string) (st Status, stopped bool, err error) {
	unlock, err := m.lockHome(home)
	if err != nil {
		return Status{}, false, err
	}
	defer unlock()
	name, err := m.name(home, label)
	if err != nil {
		return Status{}, false, err
	}
	// A stop that did not happen: the swap goes on under the service, and a
	// flag written before it is cleared by the start, which finds it running.
	notStopped := func(err error) error {
		return fmt.Errorf("%w; the service was not stopped for the upgrade: if it runs, it runs the previous binary until it is restarted: `aicrew-agent service restart` for the home %s", err, home)
	}
	if _, active, err := m.Backend.State(ctx, name); err != nil {
		return Status{}, false, notStopped(err)
	} else if !active {
		// Nothing to stop or start again. A status that could not be read
		// only leaves the home without a line (decided on #317).
		st, _ := m.status(ctx, home, name)
		return st, false, nil
	}
	// The flag first: an installer interrupted after it still starts the
	// service again on its next run.
	if _, err := m.Registry.Update(home, func(e *Entry) { e.StoppedForUpgrade = true }); err != nil {
		return Status{}, false, err
	}
	if stopped, err := m.stopRunning(ctx, home, name); err != nil {
		st, _ := m.status(ctx, home, name)
		if !stopped {
			err = notStopped(err)
		}
		// After a done stop the unit is down and flagged: the start
		// starts it again, and the error says what still runs.
		return st, false, err
	}
	st, err = m.status(ctx, home, name)
	return st, true, err
}

// StartAfterUpgrade is the installer's start, at the end of every run of
// the installer. A home a person stopped is held again (a person's stop
// interrupted before its hold leaves it enabled), its flag is cleared, and
// it is not started. A home flagged by StopForUpgrade is started as Install
// does, with spec read only then; the flag goes once the start succeeded.
// A flagged home whose service already runs is left as it is, and its
// flag goes; one on its way down (systemd's deactivating) is started as a
// stopped one is. started says whether this call started the service: a
// launchd agent with no login session is enabled and loads at the next
// login, so it is not started here (its status says AtLogin) and its flag
// goes. Any other home is left as it is.
func (m *Manager) StartAfterUpgrade(ctx context.Context, home, label string, spec func() (Spec, error)) (st Status, started bool, err error) {
	unlock, err := m.lockHome(home)
	if err != nil {
		return Status{}, false, err
	}
	defer unlock()
	e, ok, err := m.Registry.Lookup(home)
	if err != nil || !ok || (!e.StoppedForUpgrade && !e.StoppedByPerson) {
		return Status{}, false, err
	}
	clear := func() error {
		_, err := m.Registry.Update(home, func(e *Entry) { e.StoppedForUpgrade = false })
		return err
	}
	if e.StoppedByPerson {
		if installed, _, err := m.Backend.State(ctx, e.Name); err != nil {
			return Status{}, false, err
		} else if installed {
			if err := m.Backend.Hold(ctx, e.Name); err != nil {
				return Status{}, false, err
			}
		}
		if e.StoppedForUpgrade {
			if err := clear(); err != nil {
				return Status{}, false, err
			}
		}
		return Status{}, false, nil
	}
	// Already running: a run interrupted after its start, or a stop of
	// StopForUpgrade that failed. It is left as it is and not listed. A
	// unit on its way down (a stop ended early) is started as a stopped
	// one is: the backend's start waits for the stop, then starts it. That
	// is read first: a unit down by the second read is then started too.
	// A failed read is reported before anything is cleared: the flag stays.
	if down, err := m.stopping(ctx, e.Name); err != nil {
		return Status{}, false, err
	} else if !down {
		if _, active, err := m.Backend.State(ctx, e.Name); err != nil {
			return Status{}, false, err
		} else if active {
			return Status{}, false, clear()
		}
	}
	s, err := spec()
	if err != nil {
		// Not started: the flag stays, and the error is reported.
		return Status{}, false, err
	}
	// The flag stays through the start: an interrupted start is started
	// again by the next run.
	st, err = m.install(ctx, s, Entry{StoppedForUpgrade: true})
	if err != nil {
		return st, false, err
	}
	if err := clear(); err != nil {
		return st, !st.AtLogin, err
	}
	return st, !st.AtLogin, nil
}

// Stop is a person's stop: it marks the home's service as stopped by a
// person, stops it, waits for its serve to end, and holds it from starting
// at boot or login. The mark comes first, so a stop interrupted after it
// still keeps the service from being started by join or the installer, and
// join's and the installer's next runs hold it again. A serve started by hand is left
// running and reported in the status.
func (m *Manager) Stop(ctx context.Context, home, label string) (Status, error) {
	unlock, err := m.lockHome(home)
	if err != nil {
		return Status{}, err
	}
	defer unlock()
	name, err := m.name(home, label)
	if err != nil {
		return Status{}, err
	}
	registered, err := m.Registry.Update(home, func(e *Entry) { e.StoppedByPerson, e.StoppedForUpgrade = true, false })
	if err != nil {
		return Status{}, err
	}
	if err := m.stop(ctx, home, name); err != nil {
		st, _ := m.status(ctx, home, name)
		return st, err
	}
	// The hold after the stop: a held Windows task may no longer report
	// itself running, and the stop goes by that report.
	if registered {
		// Not held (or not known to be): boot or login may start the unit;
		// the mark is only the registry's.
		notHeld := func(err error) error {
			return fmt.Errorf("%w; the hold could not be confirmed: the service may start again at the next boot or login until `aicrew-agent service stop` is run again for the home %s", err, home)
		}
		if installed, _, err := m.Backend.State(ctx, name); err != nil {
			return Status{}, notHeld(err)
		} else if installed {
			if err := m.Backend.Hold(ctx, name); err != nil {
				st, _ := m.status(ctx, home, name)
				return st, notHeld(err)
			}
		}
	}
	return m.status(ctx, home, name)
}

func (m *Manager) stop(ctx context.Context, home, name string) error {
	_, err := m.stopRunning(ctx, home, name)
	return err
}

// stopRunning is stop; stopped says whether the backend's stop of a
// running service was done, whatever its wait for the serve then found.
func (m *Manager) stopRunning(ctx context.Context, home, name string) (stopped bool, err error) {
	_, active, err := m.Backend.State(ctx, name)
	if err != nil || !active {
		return false, err
	}
	if err := m.Backend.Stop(ctx, name); err != nil {
		return false, err
	}
	return true, m.waitServe(ctx, home, name)
}

// waitServe ends the stopped service's serve where the backend leaves it
// running, and waits for it to end.
func (m *Manager) waitServe(ctx context.Context, home, name string) error {
	pid, serving, err := Serving(home)
	if err != nil || !serving {
		return err
	}
	if m.Backend.OrphansServe() && pid != 0 {
		kill := m.Kill
		if kill == nil {
			kill = killPID
		}
		if err := kill(pid); err != nil {
			return fmt.Errorf("stop the service's serve (pid %d): %w", pid, err)
		}
	}
	deadline := time.Now().Add(m.stopWait())
	for {
		pid, serving, err := Serving(home)
		if err != nil || !serving {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the service %s was stopped, but its serve (pid %d) still runs", name, pid)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.pollEvery()):
		}
	}
}

// Uninstall stops the home's service and removes it.
func (m *Manager) Uninstall(ctx context.Context, home, label string) (Status, error) {
	unlock, err := m.lockHome(home)
	if err != nil {
		return Status{}, err
	}
	defer unlock()
	name, err := m.name(home, label)
	if err != nil {
		return Status{}, err
	}
	if err := m.stop(ctx, home, name); err != nil {
		return Status{}, err
	}
	if err := m.Backend.Remove(ctx, name); err != nil {
		return Status{}, err
	}
	if err := m.Registry.Remove(home); err != nil {
		return Status{}, err
	}
	return m.status(ctx, home, name)
}

func killPID(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}
