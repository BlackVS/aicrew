package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A service a person stopped stays stopped (task 01a21287-1023): each test
// is a row of the commands-by-states table in the task's comments 884 and
// 885. The fake's boot stands for a reboot of the host or the member's
// next login: the manager starts every installed service that is not held.

// installedAndStopped is a home whose service a person installed and then
// stopped.
func installedAndStopped(t *testing.T) (context.Context, *Manager, *fakeBackend, string, Spec) {
	t.Helper()
	ctx := context.Background()
	home := newHome(t)
	m, f := newManager(t, home)
	spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
	if _, err := m.Install(ctx, spec); err != nil {
		t.Fatal(err)
	}
	st, err := m.Stop(ctx, home, "sol")
	if err != nil || st.Active || !st.StoppedByPerson || st.State() != "stopped by a person" {
		t.Fatalf("stopped: %+v %v", st, err)
	}
	if !f.held[spec.Name] {
		t.Fatal("a person's stop left the service enabled at boot")
	}
	return ctx, m, f, home, spec
}

func running(t *testing.T, m *Manager, home string) bool {
	t.Helper()
	st, err := m.Status(context.Background(), home, "sol")
	if err != nil {
		t.Fatal(err)
	}
	return st.Active
}

// Reboot, join's rerun and the installer's pair leave it stopped; a
// person's start ends the stop, and the next boot starts it again.
func TestAStoppedServiceStaysStopped(t *testing.T) {
	ctx, m, f, home, spec := installedAndStopped(t)

	f.boot(ctx)
	if running(t, m, home) {
		t.Fatal("a reboot started a service a person stopped")
	}

	spec.Exe = "/new/aicrew-agent"
	st, err := m.Ensure(ctx, spec)
	if err != nil || st.Active || !st.StoppedByPerson || st.State() != "stopped by a person" {
		t.Fatalf("join's rerun: %+v %v", st, err)
	}
	if got := f.installed[spec.Name]; got.Exe != "/new/aicrew-agent" || !got.Held || !f.held[spec.Name] {
		t.Fatalf("join's rerun did not refresh the held definition: %+v held %v", got, f.held[spec.Name])
	}
	if e, _, _ := m.Registry.Lookup(home); !e.StoppedByPerson {
		t.Fatal("join's rerun dropped the mark")
	}

	if _, stopped, err := m.StopForUpgrade(ctx, home, "sol"); err != nil || stopped {
		t.Fatalf("the installer's stop acted on a stopped service: %v %v", stopped, err)
	}
	if _, started, err := m.StartAfterUpgrade(ctx, spec.Home, spec.Label, specOf(spec)); err != nil || started || running(t, m, home) {
		t.Fatalf("the installer's start started it: %v %v", started, err)
	}

	f.boot(ctx)
	if running(t, m, home) {
		t.Fatal("a reboot after the upgrade started it")
	}

	st, err = m.Start(ctx, spec)
	if err != nil || !st.Active || st.StoppedByPerson || f.held[spec.Name] {
		t.Fatalf("a person's start: %+v %v held %v", st, err, f.held[spec.Name])
	}
	if e, _, _ := m.Registry.Lookup(home); e.StoppedByPerson || e.StoppedForUpgrade {
		t.Fatalf("the marks outlived a person's start: %+v", e)
	}
	_ = f.Stop(ctx, spec.Name) // the host goes down
	f.boot(ctx)
	if !running(t, m, home) {
		t.Fatal("after a person's start, the next boot did not start it")
	}
}

// restart and install are a person's commands too: each ends the stop.
func TestAPersonsRestartOrInstallEndsTheStop(t *testing.T) {
	for _, verb := range []string{"restart", "install"} {
		t.Run(verb, func(t *testing.T) {
			ctx, m, f, home, spec := installedAndStopped(t)
			var st Status
			var err error
			if verb == "restart" {
				st, err = m.Restart(ctx, spec)
			} else {
				st, err = m.Install(ctx, spec)
			}
			if err != nil || !st.Active || st.StoppedByPerson || f.held[spec.Name] {
				t.Fatalf("%+v %v", st, err)
			}
			_ = home
		})
	}
}

// A restart of a running service sets no mark, even when it fails after
// its stop: the service is then stopped and unmarked, so the next start by
// any command starts it.
func TestARestartSetsNoMark(t *testing.T) {
	ctx := context.Background()
	home := newHome(t)
	m, f := newManager(t, home)
	spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
	if _, err := m.Install(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Restart(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if e, _, _ := m.Registry.Lookup(home); e.StoppedByPerson || f.held[spec.Name] {
		t.Fatalf("a restart marked or held it: %+v", e)
	}
}

// The installer stops only the services that run and starts again exactly
// those; one that was stopped and unmarked (it failed, or never started)
// stays as it was.
func TestTheInstallersPair(t *testing.T) {
	ctx := context.Background()
	home := newHome(t)
	m, f := newManager(t, home)
	spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
	if _, err := m.Install(ctx, spec); err != nil {
		t.Fatal(err)
	}
	st, stopped, err := m.StopForUpgrade(ctx, home, "sol")
	if err != nil || !stopped || st.Active || st.StoppedByPerson {
		t.Fatalf("the installer's stop of a running service: %+v %v %v", st, stopped, err)
	}
	if e, _, _ := m.Registry.Lookup(home); !e.StoppedForUpgrade || e.StoppedByPerson {
		t.Fatalf("the installer's mark: %+v", e)
	}
	if f.held[spec.Name] {
		t.Fatal("the installer's stop held the service")
	}
	spec.Exe = "/new/aicrew-agent"
	st, started, err := m.StartAfterUpgrade(ctx, spec.Home, spec.Label, specOf(spec))
	if err != nil || !started || !st.Active || f.installed[spec.Name].Exe != "/new/aicrew-agent" {
		t.Fatalf("the installer's start: %+v %v %v", st, started, err)
	}
	if e, _, _ := m.Registry.Lookup(home); e.StoppedForUpgrade || e.StoppedByPerson {
		t.Fatalf("the marks after the upgrade: %+v", e)
	}

	// Stopped, not by a person (failed): the pair leaves it stopped.
	_ = f.Stop(ctx, spec.Name)
	if _, stopped, _ := m.StopForUpgrade(ctx, home, "sol"); stopped {
		t.Fatal("the installer's stop listed a stopped service")
	}
	if _, started, _ := m.StartAfterUpgrade(ctx, spec.Home, spec.Label, specOf(spec)); started || running(t, m, home) {
		t.Fatal("the installer's start started a service it did not stop")
	}
}

// The installer interrupted between its stop and its start: the service
// is stopped, unmarked by a person and enabled. The installer's rerun
// stops nothing and starts it; join's rerun starts it as well. Neither
// marks it as stopped by a person.
func TestAnInstallerInterruptedBetweenItsStopAndItsStart(t *testing.T) {
	for _, rerun := range []string{"installer", "join"} {
		t.Run(rerun, func(t *testing.T) {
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
			// interrupted here
			st, _ := m.Status(ctx, home, "sol")
			if st.Active || st.StoppedByPerson || f.held[spec.Name] || st.State() != "stopped" {
				t.Fatalf("after the interruption: %+v held %v", st, f.held[spec.Name])
			}
			if rerun == "installer" {
				if _, stopped, _ := m.StopForUpgrade(ctx, home, "sol"); stopped {
					t.Fatal("the rerun's stop listed a stopped service")
				}
				if e, _, _ := m.Registry.Lookup(home); !e.StoppedForUpgrade {
					t.Fatal("the rerun's stop dropped the interrupted run's mark")
				}
				if _, started, err := m.StartAfterUpgrade(ctx, spec.Home, spec.Label, specOf(spec)); err != nil || !started {
					t.Fatalf("the rerun's start: %v %v", started, err)
				}
			} else if _, err := m.Ensure(ctx, spec); err != nil {
				t.Fatal(err)
			}
			if e, _, _ := m.Registry.Lookup(home); !running(t, m, home) || e.StoppedByPerson || e.StoppedForUpgrade {
				t.Fatalf("after the rerun: %+v", e)
			}
		})
	}
}

// A person who stops a service between the installer's stop and its start
// keeps it stopped: the start skips it.
func TestAPersonsStopDuringTheUpgrade(t *testing.T) {
	ctx := context.Background()
	home := newHome(t)
	m, f := newManager(t, home)
	spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
	if _, err := m.Install(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if _, stopped, _ := m.StopForUpgrade(ctx, home, "sol"); !stopped {
		t.Fatal("not stopped for the upgrade")
	}
	if _, err := m.Stop(ctx, home, "sol"); err != nil {
		t.Fatal(err)
	}
	if _, started, err := m.StartAfterUpgrade(ctx, spec.Home, spec.Label, specOf(spec)); err != nil || started || running(t, m, home) {
		t.Fatalf("the installer's start: %v %v", started, err)
	}
	if e, _, _ := m.Registry.Lookup(home); !e.StoppedByPerson || e.StoppedForUpgrade || !f.held[spec.Name] {
		t.Fatalf("after the upgrade: %+v held %v", e, f.held[spec.Name])
	}
}

// A person's stop interrupted after its mark (here: the hold fails) keeps
// the mark: join's rerun does not start the service and holds it, and the
// next boot does not start it.
func TestAStopInterruptedAfterTheMark(t *testing.T) {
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
	if e, _, _ := m.Registry.Lookup(home); !e.StoppedByPerson || f.held[spec.Name] {
		t.Fatalf("after the interrupted stop: %+v held %v", e, f.held[spec.Name])
	}
	st, err := m.Ensure(ctx, spec)
	if err != nil || st.Active || !f.held[spec.Name] {
		t.Fatalf("join's rerun: %+v %v held %v", st, err, f.held[spec.Name])
	}
	f.boot(ctx)
	if running(t, m, home) {
		t.Fatal("the boot after join's rerun started it")
	}
}

// A service stopped under a release before the mark has an entry without
// it: join's rerun starts it (state S), which the upgrade's sentence
// answers with one `service stop` under the new release before the rerun.
func TestAStopUnderAnOlderRelease(t *testing.T) {
	ctx := context.Background()
	home := newHome(t)
	m, f := newManager(t, home)
	spec := NewSpec(home, "sol", "/bin/aicrew-agent", "")
	old := `{"services": [{"home": ` + quoteJSON(home) + `, "label": "sol", "name": "` + spec.Name + `"}]}` + "\n"
	if err := os.WriteFile(m.Registry.Path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	f.installed[spec.Name] = spec // installed, stopped by the older release's stop
	if st, _ := m.Status(ctx, home, "sol"); st.StoppedByPerson || st.State() != "stopped" {
		t.Fatalf("an older entry: %+v", st)
	}
	if _, err := m.Stop(ctx, home, "sol"); err != nil {
		t.Fatal(err)
	}
	if st, err := m.Ensure(ctx, spec); err != nil || st.Active {
		t.Fatalf("join after the new release's stop: %+v %v", st, err)
	}
	f.held[spec.Name] = false
	_ = f.Remove(ctx, spec.Name)
	if err := os.WriteFile(m.Registry.Path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	f.installed[spec.Name] = spec
	if st, err := m.Ensure(ctx, spec); err != nil || !st.Active {
		t.Fatalf("join without that stop starts it, as the document says: %+v %v", st, err)
	}
}

// Uninstall removes the entry and its marks, and the backend's hold with
// it: a later install of the same home starts and is not held.
func TestUninstallClearsTheStop(t *testing.T) {
	ctx, m, f, home, spec := installedAndStopped(t)
	if _, err := m.Uninstall(ctx, home, "sol"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := m.Registry.Lookup(home); ok {
		t.Fatal("the entry outlived the uninstall")
	}
	if _, ok := f.held[spec.Name]; ok {
		t.Fatal("the hold outlived the uninstall")
	}
	if st, err := m.Ensure(ctx, spec); err != nil || !st.Active || st.StoppedByPerson {
		t.Fatalf("a later join: %+v %v", st, err)
	}
}

// A stop of a home with no service registers nothing.
func TestStoppingAHomeWithoutAServiceMarksNothing(t *testing.T) {
	ctx := context.Background()
	home := newHome(t)
	m, f := newManager(t, home)
	if _, err := m.Stop(ctx, home, "sol"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := m.Registry.Lookup(home); ok || len(f.calls) != 0 {
		t.Fatalf("registered %v, calls %v", ok, f.calls)
	}
}

func quoteJSON(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}

// Each backend: a held install does not register the service to start at
// login, Hold disables an installed one, and a later install enables it.
func TestBackendsHold(t *testing.T) {
	ctx := context.Background()
	held := spec
	held.Held = true
	u := spec.Name + ".service"

	s := &script{}
	sd := &Systemd{Run: s.run, Dir: t.TempDir()}
	_ = sd.Install(ctx, held)
	_ = sd.Hold(ctx, spec.Name)
	_ = sd.Install(ctx, spec)
	if want := "systemctl --user daemon-reload\nsystemctl --user disable " + u + "\nsystemctl --user disable " + u +
		"\nsystemctl --user daemon-reload\nsystemctl --user enable " + u; s.joined() != want {
		t.Errorf("systemd:\n%s\nwant:\n%s", s.joined(), want)
	}

	label := "gui/501/io.github.blackvs.aicrew." + spec.Name
	s = &script{}
	ld := &Launchd{Run: s.run, Dir: t.TempDir(), UID: 501}
	_ = ld.Install(ctx, held)
	_ = ld.Hold(ctx, spec.Name)
	_ = ld.Install(ctx, spec)
	_ = ld.Remove(ctx, spec.Name)
	if want := "launchctl disable " + label + "\nlaunchctl disable " + label + "\nlaunchctl enable " + label +
		"\nlaunchctl print " + label + "\nlaunchctl bootout " + label + "\nlaunchctl enable " + label; s.joined() != want {
		t.Errorf("launchd:\n%s\nwant:\n%s", s.joined(), want)
	}
	s = &script{rules: []rule{{prefix: "launchctl disable", fail: true, out: "no domain"}}}
	ld.Run = s.run
	if err := ld.Hold(ctx, spec.Name); err == nil || !strings.Contains(err.Error(), "launchctl disable") {
		t.Errorf("a failed launchctl disable: %v", err)
	}

	s = &script{}
	tk := &Task{Run: s.run, Dir: t.TempDir(), User: `HOST\sol`}
	_ = tk.Hold(ctx, spec.Name)
	if want := `schtasks /Change /TN \aicrew\` + spec.Name + ` /DISABLE`; s.joined() != want {
		t.Errorf("task:\n%s\nwant:\n%s", s.joined(), want)
	}
	if err := tk.Install(ctx, held); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(tk.Dir, spec.Name+".xml"))
	if string(b) != string(utf16File(TaskXML(held, `HOST\sol`))) {
		t.Error("the held task's definition differs")
	}
}

// The task definition is disabled for a held service, in its settings; its
// logon trigger is unchanged.
func TestTaskXMLHeld(t *testing.T) {
	held := spec
	held.Held = true
	x := TaskXML(held, `HOST\sol`)
	if !strings.Contains(x, "    <Enabled>false</Enabled>\n  </Settings>") || !strings.Contains(x, "<LogonTrigger>\n      <Enabled>true</Enabled>") {
		t.Fatalf("a held task:\n%s", x)
	}
	if y := TaskXML(spec, `HOST\sol`); !strings.Contains(y, "    <Enabled>true</Enabled>\n  </Settings>") {
		t.Fatalf("an enabled task:\n%s", y)
	}
}

// specOf is StartAfterUpgrade's spec reader for a spec the test already has.
func specOf(s Spec) func() (Spec, error) { return func() (Spec, error) { return s, nil } }
