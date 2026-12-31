package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/automation"
)

// fakeTurnTempEnv makes a fake turn run one command, which makes a temporary
// file and appends what it saw to the file the variable names.
const fakeTurnTempEnv = "AICREW_FAKE_TURN_TEMP"

// wantTempVars are written out here, so that the launcher cannot lose one.
var wantTempVars = []string{"TMPDIR", "TMP", "TEMP", "CLAUDE_CODE_TMPDIR"}

// tempSeen is what a command of a turn saw: the temporary file it made, and
// the variables that name its folder.
type tempSeen struct {
	Made string            `json:"made"`
	Vars map[string]string `json:"vars"`
}

func tempHelperMain(log string) int {
	f, err := os.CreateTemp("", "made-by-a-command-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	f.Close()
	seen := tempSeen{Made: f.Name(), Vars: map[string]string{}}
	for _, name := range wantTempVars {
		seen.Vars[name] = os.Getenv(name)
	}
	raw, _ := json.Marshal(seen)
	if os.WriteFile(log, raw, 0o600) != nil {
		return 1
	}
	return 0
}

// tempVarsOf are env's temporary-file variables, each once.
func tempVarsOf(t *testing.T, env []string) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, kv := range env {
		name, v, _ := strings.Cut(kv, "=")
		if runtime.GOOS == "windows" {
			name = strings.ToUpper(name)
		}
		if slices.Contains(wantTempVars, name) {
			if _, twice := got[name]; twice {
				t.Errorf("%s is twice in the environment", name)
			}
			got[name] = v
		}
	}
	return got
}

func allNaming(got map[string]string, dir string) bool {
	for _, name := range wantTempVars {
		if got[name] != dir {
			return false
		}
	}
	return true
}

// linkDir makes at a link to the folder target: a junction on Windows, where
// a symbolic link takes a right the user may lack.
func linkDir(t *testing.T, target, at string) {
	t.Helper()
	if runtime.GOOS != "windows" {
		if err := os.Symlink(target, at); err != nil {
			t.Fatal(err)
		}
		return
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", at, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
}

// The two things a folder can refuse to take.
func makeFile(at string) error   { return os.WriteFile(at, nil, 0o600) }
func makeFolder(at string) error { return os.Mkdir(at, 0o700) }

// denyNew takes from everybody the right to make files and folders in dir
// until the test ends. Some users make them all the same: root, and an
// administrator of Windows with the right to restore files. So the test tries
// what it needs refused, and is skipped when it is not.
func denyNew(t *testing.T, dir string, try func(at string) error) (allow func()) {
	t.Helper()
	run := func(args ...string) {
		if out, err := exec.Command("icacls", args...).CombinedOutput(); err != nil {
			t.Errorf("icacls %q: %v: %s", args, err, out)
		}
	}
	if runtime.GOOS == "windows" {
		run(dir, "/deny", "*S-1-1-0:(WD,AD)")
		allow = func() { run(dir, "/remove:d", "*S-1-1-0") }
	} else {
		os.Chmod(dir, 0o500)
		allow = func() { os.Chmod(dir, 0o700) }
	}
	t.Cleanup(allow)
	at := filepath.Join(dir, "probe")
	if try(at) == nil {
		if err := os.Remove(at); err != nil {
			t.Error(err)
		}
		t.Skip("this user makes it in spite of the denial")
	}
	return allow
}

// noTemp puts a file in the place of the home's folder for temporary files.
func noTemp(t *testing.T, home string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(mkdir(t, filepath.Join(home, "work")), "tmp"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Criterion 1: a command of a turn makes its temporary file in the home,
// whatever the home is called and whatever the launcher's own environment
// names, and the launcher's own temporary folder stays where it was.
func TestTurnCommandKeepsTemporaryFilesInTheHome(t *testing.T) {
	for _, name := range []string{"builder", "a home with spaces", "дім-é"} {
		t.Run(name, func(t *testing.T) {
			own := t.TempDir()
			for _, v := range wantTempVars {
				t.Setenv(v, own) // as a service's unit may set it
			}
			e := newLoopEnv(t)
			e.acks = true
			home := mkdir(t, filepath.Join(t.TempDir(), name))
			writeAgentDoc(t, home, map[string]any{})
			log := filepath.Join(t.TempDir(), "seen.json")
			e.home, e.loop.Home, e.loop.Client = home, home, selfPath(t)
			e.loop.Env = append(os.Environ(), fakeTurnEnv+"="+filepath.Join(own, "turn.json"), fakeTurnTempEnv+"="+log)
			before := slices.Clone(e.loop.Env)
			e.loop.Run = RunClaudeTurn
			e.host.pending = []PendingMessage{msg("m1", "message")}
			e.tick(t)
			raw, err := os.ReadFile(log)
			var seen tempSeen
			if err != nil || json.Unmarshal(raw, &seen) != nil {
				t.Fatalf("the turn's command left %q, %v", raw, err)
			}
			dir := filepath.Join(home, "work", "tmp")
			if filepath.Dir(seen.Made) != dir || !allNaming(seen.Vars, dir) {
				t.Errorf("the command saw %+v, want everything in %s", seen, dir)
			}
			if _, err := os.Stat(seen.Made); err != nil {
				t.Errorf("the command's file: %v", err)
			}
			if left, _ := os.ReadDir(dir); len(left) != 1 {
				t.Errorf("%s holds %v, want the command's file alone", dir, left)
			}
			if os.Getenv("TMPDIR") != own || !slices.Equal(e.loop.Env, before) {
				t.Error("the launcher's own environment changed")
			}
			if fi, err := os.Stat(dir); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700) {
				t.Errorf("the folder: %v, %v", fi, err)
			}
		})
	}
}

// The states of the folder a turn can find. The turn's variables name it in
// the used ones and are the launcher's own in the others.
func TestTurnTempFolderStates(t *testing.T) {
	outsideDir := func(t *testing.T) string { return mkdir(t, filepath.Join(t.TempDir(), "elsewhere")) }
	for _, c := range []struct {
		name string
		// make puts the state in the home and returns a folder that must
		// stay empty, or "".
		make func(t *testing.T, home string) string
		used bool
		note string // a part of what is said, "" for nothing
	}{
		{"nothing there", func(*testing.T, string) string { return "" }, true, ""},
		{"work without tmp", func(t *testing.T, home string) string { mkdir(t, filepath.Join(home, "work")); return "" }, true, ""},
		{"there already", func(t *testing.T, home string) string { mkdir(t, filepath.Join(home, "work", "tmp")); return "" }, true, ""},
		{"work is a file", func(t *testing.T, home string) string {
			os.WriteFile(filepath.Join(home, "work"), nil, 0o600)
			return ""
		}, false, "work is not a folder"},
		{"tmp is a file", func(t *testing.T, home string) string {
			noTemp(t, home)
			return ""
		}, false, "tmp is not a folder"},
		{"tmp takes no files", func(t *testing.T, home string) string {
			dir := mkdir(t, filepath.Join(home, "work", "tmp"))
			denyNew(t, dir, makeFile)
			return dir
		}, false, "takes no temporary files"},
		{"tmp cannot be made", func(t *testing.T, home string) string {
			dir := mkdir(t, filepath.Join(home, "work"))
			denyNew(t, dir, makeFolder)
			return dir
		}, false, "takes no temporary files"},
		{"tmp leads outside", func(t *testing.T, home string) string {
			linkDir(t, outsideDir(t), filepath.Join(mkdir(t, filepath.Join(home, "work")), "tmp"))
			return ""
		}, true, "elsewhere, outside the home: turns keep their temporary files there"},
		{"work leads outside to one with tmp", func(t *testing.T, home string) string {
			dir := outsideDir(t)
			mkdir(t, filepath.Join(dir, "tmp"))
			linkDir(t, dir, filepath.Join(home, "work"))
			return ""
		}, true, "outside the home: turns keep their temporary files there"},
		{"work leads outside to one without tmp", func(t *testing.T, home string) string {
			dir := outsideDir(t)
			linkDir(t, dir, filepath.Join(home, "work"))
			return dir
		}, false, "outside the home, and has no tmp there: the launcher makes none"},
		{"tmp leads to nothing", func(t *testing.T, home string) string {
			dir := outsideDir(t)
			linkDir(t, dir, filepath.Join(mkdir(t, filepath.Join(home, "work")), "tmp"))
			os.Remove(dir)
			return filepath.Dir(dir)
		}, false, "tmp is a link to a folder that does not exist"},
		{"tmp leads elsewhere in the home", func(t *testing.T, home string) string {
			linkDir(t, mkdir(t, filepath.Join(home, "scratch")), filepath.Join(mkdir(t, filepath.Join(home, "work")), "tmp"))
			return ""
		}, true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			empty := c.make(t, home)
			got := readyTurnTemp(home)
			own := []string{"TMPDIR=/own", "X=1"}
			env := got.environ(append(slices.Clone(own), "CLAUDE_CODE_TMPDIR=/session"))
			if c.used != allNaming(tempVarsOf(t, env), filepath.Join(home, "work", "tmp")) || (!c.used && !slices.Equal(env, own)) {
				t.Errorf("used %v, want %v: %q", !c.used, c.used, env)
			}
			if (got.Note == "") != (c.note == "") || !strings.Contains(got.Note, c.note) {
				t.Errorf("said %q, want %q", got.Note, c.note)
			}
			if again := readyTurnTemp(home); again != got {
				t.Errorf("the second look: %+v, the first %+v", again, got)
			}
			if empty != "" {
				if left, err := os.ReadDir(empty); err != nil || len(left) != 0 {
					t.Errorf("the launcher left %v in %s, %v", left, empty, err)
				}
			}
		})
	}
}

// A folder that takes a file's name and not its content, as on a full disk.
func TestTurnTempFolderTakesNoContent(t *testing.T) {
	home := t.TempDir()
	t.Cleanup(func() { createTry = os.CreateTemp })
	createTry = func(dir, pattern string) (*os.File, error) {
		f, err := os.CreateTemp(dir, pattern)
		if err != nil {
			return nil, err
		}
		f.Close()
		return os.Open(f.Name())
	}
	got := readyTurnTemp(home)
	if got.Dir != "" || !strings.Contains(got.Note, "takes no temporary files") || got != readyTurnTemp(home) {
		t.Errorf("%+v", got)
	}
	if left, _ := os.ReadDir(filepath.Join(home, "work", "tmp")); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

// Each turn finds the folder as it is then, runs whatever it finds, and the
// log says a change once. The loop has its environment from its start.
func TestTurnTempFolderIsReadForEachTurn(t *testing.T) {
	e := newLoopEnv(t)
	e.acks = true
	e.loop.Env = []string{"TMPDIR=/own"}
	var logs bytes.Buffer
	e.loop.Log = slog.New(slog.NewTextHandler(&logs, nil))
	dir := filepath.Join(e.home, "work", "tmp")
	turn := func(step string, used bool, want string) {
		t.Helper()
		n := len(e.specs)
		e.host.pending = []PendingMessage{msg(fmt.Sprintf("m%d", n), "message")}
		e.tick(t)
		if len(e.specs) != n+1 {
			t.Fatalf("%s: %d turns, want one more than %d", step, len(e.specs), n)
		}
		if env := e.specs[n].Env; allNaming(tempVarsOf(t, env), dir) != used || (!used && !slices.Equal(env, e.loop.Env)) {
			t.Errorf("%s: %q, used should be %v", step, env, used)
		}
		var said []string
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.Contains(line, "temporary") {
				said = append(said, line)
			}
		}
		logs.Reset()
		if (want == "") != (len(said) == 0) || len(said) > 1 || (want != "" && !strings.Contains(said[0], want)) {
			t.Errorf("%s: said %q, want %q", step, said, want)
		}
	}
	turn("at first", true, "")
	os.RemoveAll(dir)
	turn("removed", true, "")
	os.RemoveAll(dir)
	os.WriteFile(dir, nil, 0o600)
	turn("a file in its place", false, "level=WARN")
	turn("the same", false, "")
	os.Remove(dir)
	turn("repaired", true, "level=INFO")
	allow := denyNew(t, dir, makeFile)
	turn("not writable", false, "level=WARN")
	turn("still not writable", false, "")
	allow()
	turn("writable again", true, "level=INFO")
}

// inheritedClientTemp gives a turn and check's probes, in a home that make
// prepares, an environment that names another session's folder, and hands
// each one's variables to want. check's stand-in client refuses that folder.
func inheritedClientTemp(t *testing.T, make func(home string), want func(t *testing.T, home string, got map[string]string)) {
	t.Helper()
	t.Run("a turn", func(t *testing.T) {
		e := newLoopEnv(t)
		make(e.home)
		e.loop.Env = []string{"TMPDIR=/own", "CLAUDE_CODE_TMPDIR=/session"}
		e.host.pending = []PendingMessage{msg("m1", "message")}
		e.tick(t)
		if len(e.specs) != 1 {
			t.Fatalf("%d turns", len(e.specs))
		}
		want(t, e.home, tempVarsOf(t, e.specs[0].Env))
	})
	t.Run("check", func(t *testing.T) {
		e := setupCheck(t, readyTools, "aimem", "claude")
		e.installSkills(t, "1.26.1", "oh-code-review")
		make(e.home)
		t.Setenv("CLAUDE_CODE_TMPDIR", mkdir(t, filepath.Join(e.user, "session")))
		if rep := e.check(t, "claude"); rep.Status == JoinBlocked {
			t.Errorf("the client was not reached: %+v", rep)
		}
		want(t, e.home, tempVarsOf(t, checkProbeEnv([]string{"TMPDIR=/own", "CLAUDE_CODE_TMPDIR=/session"}, e.home)))
	})
}

func TestInheritedClientTempFolderIsReplaced(t *testing.T) {
	inheritedClientTemp(t, func(string) {}, func(t *testing.T, home string, got map[string]string) {
		if !allNaming(got, filepath.Join(home, "work", "tmp")) {
			t.Errorf("%v, want the home's folder in each", got)
		}
	})
}

// With no folder in the home, the client's variable is left out and the
// launcher's own TMPDIR stays.
func TestInheritedClientTempFolderIsDroppedWithoutOurs(t *testing.T) {
	inheritedClientTemp(t, func(home string) { noTemp(t, home) },
		func(t *testing.T, _ string, got map[string]string) {
			if len(got) != 1 || got["TMPDIR"] != "/own" {
				t.Errorf("%v, want the launcher's own TMPDIR alone", got)
			}
		})
}

// The other processes a launcher starts for the member have the folder too:
// the client of `run`, the probe of the turn's model before the first turn,
// and the commands of the step server.
func TestRunClientHasTheTempFolder(t *testing.T) {
	c := setupCrew(t)
	probeEnv(t, "0")
	t.Setenv("TMPDIR", t.TempDir())
	dir := t.TempDir()
	if code, err := RunClient(context.Background(), c.engine(t), Client{Path: selfPath(t), Args: []string{"probe-client", dir}},
		Stdio{Out: io.Discard, Err: io.Discard}, nil); err != nil || code != 0 {
		t.Fatalf("run: code %d, %v", code, err)
	}
	if got := tempVarsOf(t, readReport(t, dir).Env); !allNaming(got, filepath.Join(absHome(c.cfg.Home), "work", "tmp")) {
		t.Errorf("the client saw %v", got)
	}
}

func TestServeModelProbeHasTheTempFolder(t *testing.T) {
	stop := errors.New("stop at the first wait")
	s, e, calls := waitingHome(t, func(context.Context, int, time.Duration) error { return stop })
	s.removeMember(t)
	log := filepath.Join(t.TempDir(), "seen.json")
	t.Setenv(fakeTurnTempEnv, log)
	if err := ServeHome(context.Background(), e, selfPath(t), nil); err == nil || calls() != 1 {
		t.Fatalf("serve: %v after %d calls of the client", err, calls())
	}
	var seen tempSeen
	raw, _ := os.ReadFile(log)
	if json.Unmarshal(raw, &seen) != nil || !allNaming(seen.Vars, filepath.Join(absHome(s.cfg.Home), "work", "tmp")) {
		t.Errorf("the model's probe saw %s", raw)
	}
}

func TestStepCommandsHaveTheTempFolder(t *testing.T) {
	own := t.TempDir() // the launcher's, which takes the files when the home's cannot
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, own)
	}
	s := setupSteps(t, "worker")
	e := s.engine(t)
	steps := serveSteps(e)
	if steps == nil {
		t.Fatal("no step channel")
	}
	defer steps.Close()
	home := absHome(e.Cfg.Home)
	dir, worktree := filepath.Join(home, "work", "tmp"), mkdir(t, filepath.Join(home, "worktrees", "att-1"))
	// Each command is a process that makes a temporary file.
	selfAsAgent(t)
	args := func(log string) []string { return []string{"temp-helper", filepath.ToSlash(log)} }
	commands := map[string]func(log string) error{
		"run()": func(log string) error {
			run := &liveRun{ctx: context.Background(), id: "run-x", attempt: "att-1", worktree: worktree,
				allow: must(TurnAllowList(home, nil))}
			out, err := steps.hostRun(context.Background(), run, "aicrew-agent", args(log))
			if err == nil && out.Exit != 0 {
				err = fmt.Errorf("exit %d: %s", out.Exit, out.Output)
			}
			return err
		},
		"a declared command": func(log string) error {
			rep := automationReport{AttemptID: "att-1", Name: "check", Point: automation.PointAfterPush}
			steps.runCommand(context.Background(), &rep, append([]string{"aicrew-agent"}, args(log)...))
			if rep.Exit == nil || *rep.Exit != 0 {
				return fmt.Errorf("%+v", rep)
			}
			return nil
		},
	}
	see := func(state, want string, named bool) {
		t.Helper()
		for name, command := range commands {
			log := filepath.Join(t.TempDir(), "seen.json")
			if err := command(log); err != nil {
				t.Errorf("%s, %s: %v", state, name, err)
				continue
			}
			var seen tempSeen
			raw, _ := os.ReadFile(log)
			if json.Unmarshal(raw, &seen) != nil || filepath.Dir(seen.Made) != filepath.Clean(want) || allNaming(seen.Vars, dir) != named {
				t.Errorf("%s, %s: it saw %s, want its file in %s", state, name, raw, want)
			}
		}
	}
	see("a usable folder", dir, true)
	os.RemoveAll(dir)
	os.WriteFile(dir, nil, 0o600)
	see("a file in its place", own, false)
}

// setDisk makes the home's disk have free of total bytes, or err.
func setDisk(t *testing.T, free, total uint64, err error) {
	t.Helper()
	prev := diskSpace
	diskSpace = func(string) (uint64, uint64, error) { return free, total, err }
	t.Cleanup(func() { diskSpace = prev })
}

// Criterion 2: both sides of the bound, and what is said when there is no
// answer.
func TestCheckHomeDisk(t *testing.T) {
	const gib = 1 << 30
	for _, c := range []struct {
		name        string
		free, total uint64
		err         error
		line        string
		low         bool
		notice      string
	}{
		{"half free", 50 * gib, 100 * gib, nil, "50.0 GiB free of 100.0 GiB (50%)", false, ""},
		{"at the bound", 10 * gib, 100 * gib, nil, "10.0 GiB free of 100.0 GiB (10%)", false, ""},
		{"a byte under it", 10*gib - 1, 100 * gib, nil, "10.0 GiB free of 100.0 GiB (9%)", true, ""},
		{"full", 0, 100 * gib, nil, "0.0 GiB free of 100.0 GiB (0%)", true, ""},
		{"no size", 0, 0, nil, "", false, "the system gives its size as 0"},
		{"no answer", 0, 0, errors.New("no such device"), "", false, "no such device"},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			setDisk(t, c.free, c.total, c.err)
			k := &checker{o: CheckOptions{Home: home}, doc: &agentDoc{}}
			k.checkHost()
			if (k.rep.Disk == nil) != (c.line == "") || (k.rep.Disk != nil && k.rep.Disk.Line() != c.line) {
				t.Errorf("the disk: %+v, want %q", k.rep.Disk, c.line)
			}
			if c.low != (len(k.rep.Warnings) == 1 && strings.Contains(k.rep.Warnings[0], c.line+", and less than 10% is free")) ||
				!slices.Equal(k.rep.Warnings, k.rep.facts) {
				t.Errorf("warnings %q, facts %q; want one: %v", k.rep.Warnings, k.rep.facts, c.low)
			}
			if (c.notice == "") != (len(k.rep.Notices) == 0) || (c.notice != "" && !strings.Contains(k.rep.Notices[0], c.notice)) {
				t.Errorf("notices %q, want %q", k.rep.Notices, c.notice)
			}
		})
	}
}

// The real reading, of a folder whose disk has room for the test itself.
func TestReadDiskSpace(t *testing.T) {
	free, total, err := readDiskSpace(t.TempDir())
	if err != nil || free == 0 || total < free {
		t.Errorf("%d of %d, %v", free, total, err)
	}
	if _, _, err := readDiskSpace(filepath.Join(t.TempDir(), "gone")); err == nil {
		t.Error("a folder that is not there has a disk")
	}
}

// loadOf is the load limit of agent.json's host object on a host of 16
// processors.
func loadOf(t *testing.T, host string) HostLoad {
	t.Helper()
	setProcessors(t, 16)
	top := map[string]json.RawMessage{}
	if host != "" {
		top["host"] = json.RawMessage(host)
	}
	return agentDoc{top: top}.hostLoad()
}

func setProcessors(t *testing.T, n int) {
	t.Helper()
	prev := hostProcessors
	hostProcessors = func() int { return n }
	t.Cleanup(func() { hostProcessors = prev })
}

// Criterion 3's table: the field by the kinds and spellings of its value.
func TestHostLoad(t *testing.T) {
	const unread, end = "host in agent.json could not be read: ", ". The default is used: 8"
	const field = unread + "threads is "
	for _, c := range []struct {
		host string
		want int
		note string
	}{
		{"", 8, ""}, {"null", 8, ""}, {"{}", 8, ""}, {`{"threads":null}`, 8, ""}, {`{"nosuch":1e400}`, 8, ""},
		{`{"threads":1}`, 1, ""}, {`{"threads":4}`, 4, ""}, {`{"threads":16}`, 16, ""},
		{`{"threads":17}`, 8, "host.threads in agent.json is 17, and this host has 16 processors" + end},
		{`{"threads":0}`, 8, "host.threads in agent.json is 0, and must be at least 1" + end},
		{`{"threads":-0}`, 8, "host.threads in agent.json is 0, and must be at least 1" + end},
		{`{"threads":-1}`, 8, "host.threads in agent.json is -1, and must be at least 1" + end},
		{`{"threads":4.5}`, 8, field + notWhole + end}, {`{"threads":4.0}`, 8, field + notWhole + end},
		{`{"threads":4e0}`, 8, field + notWhole + end}, {`{"threads":1e400}`, 8, field + notWhole + end},
		{`{"threads":99999999999999999999}`, 8, field + notWhole + end},
		{`{"threads":"4"}`, 8, field + "a string" + end}, {`{"threads":true}`, 8, field + "true or false" + end},
		{`{"threads":[4]}`, 8, field + "a list" + end}, {`{"threads":{}}`, 8, field + "an object" + end},
		{"4", 8, unread + "it is a number" + end}, {`"4"`, 8, unread + "it is a string" + end},
		{"[4]", 8, unread + "it is a list" + end}, {"true", 8, unread + "it is true or false" + end},
		{`{"Threads":4}`, 4, ""}, {`{"THREADS":"4"}`, 8, field + "a string" + end}, {`{"thre\u0061ds":4}`, 4, ""},
		{`{"threads":4,"threads":5}`, 5, ""}, {`{"threads":4,"THREADS":5}`, 5, ""}, {`{"threads":4,"threads":null}`, 8, ""},
		{`{"threads":"4","threads":5}`, 8, field + "a string" + end}, {`{"threads":5,"threads":"4"}`, 8, field + "a string" + end},
	} {
		if l := loadOf(t, c.host); l.Threads != c.want || l.Note != c.note {
			t.Errorf("%s: %d and %q, want %d and %q", c.host, l.Threads, l.Note, c.want, c.note)
		}
	}
	// The object's own name is read as it is written, like every other one of
	// agent.json's.
	if l := (agentDoc{top: map[string]json.RawMessage{"Host": json.RawMessage(`{"threads":4}`)}}).hostLoad(); l.Threads != 8 || l.Note != "" {
		t.Errorf("Host: %+v", l)
	}
	for n, want := range map[int]int{1: 1, 2: 1, 3: 1, 4: 2, 15: 7} {
		setProcessors(t, n)
		if l := (agentDoc{}).hostLoad(); l.Threads != want || l.Note != "" {
			t.Errorf("%d processors: %+v, want %d", n, l, want)
		}
	}
	setProcessors(t, 2)
	if got := (agentDoc{}).hostLoad().line(); got != "- This host: your builds and tests together use at most 1 thread.\n" {
		t.Errorf("%q", got)
	}
	if n := runtime.GOMAXPROCS(0); n < 1 {
		t.Errorf("this host has %d processors", n)
	}
}

// The brief names the limit agent.json has at that turn, and the log says a
// value that is not used at the start and once when the object changes.
func TestTurnBriefSaysTheLoadLimit(t *testing.T) {
	setProcessors(t, 16)
	e := newLoopEnv(t)
	e.acks = true
	var logs bytes.Buffer
	e.loop.Log = slog.New(slog.NewTextHandler(&logs, nil))
	said := func(step string, want int) {
		t.Helper()
		if got := strings.Count(logs.String(), "level=WARN msg=\"host"); got != want {
			t.Errorf("%s: %d warnings, want %d: %s", step, got, want, logs.String())
		}
		logs.Reset()
	}
	turn := func(host string, threads int) {
		t.Helper()
		writeAgentDoc(t, e.home, map[string]any{"host": json.RawMessage(host)})
		n := len(e.specs)
		e.host.pending = []PendingMessage{msg(fmt.Sprintf("m%d", n), "message")}
		e.tick(t)
		want := fmt.Sprintf("- Home: %s.\n- This host: your builds and tests together use at most %d threads.\n", e.home, threads)
		if len(e.specs) != n+1 || !strings.Contains(e.specs[n].Prompt, want) {
			t.Fatalf("%s: %d turns, want one more than %d, with %q", host, len(e.specs), n, want)
		}
	}
	writeAgentDoc(t, e.home, map[string]any{"host": json.RawMessage(`{"threads":"6"}`)})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = e.loop.Loop(ctx)
	said("the start", 1)
	turn(`{"threads":"6"}`, 8)
	said("the same", 0)
	turn(`{"threads":6}`, 6)
	said("repaired", 0)
	turn(`{"threads":64}`, 8)
	said("too many", 1)
	turn(`{"threads":64}`, 8)
	said("the same again", 0)
}

// check reports all three, and blocks for none of them.
func TestCheckSaysTheHostsRules(t *testing.T) {
	setProcessors(t, 16)
	e := setupCheck(t, readyTools, "aimem", "claude")
	e.installSkills(t, "1.26.1", "oh-code-review")
	setDisk(t, 5, 100, nil)
	noTemp(t, e.home)
	doc := readJSON(t, filepath.Join(e.home, "agent.json"))
	doc["host"] = map[string]any{"threads": 0}
	raw, _ := json.Marshal(doc)
	os.WriteFile(filepath.Join(e.home, "agent.json"), raw, 0o600)
	rep := e.check(t, "claude")
	all := strings.Join(rep.Notices, "\n")
	if rep.Status == JoinBlocked || rep.Disk == nil || !rep.Disk.Low || rep.Load == nil || rep.Load.Threads != 8 ||
		!strings.Contains(strings.Join(rep.Warnings, "\n"), "nearly full") || !strings.Contains(all, "tmp is not a folder") ||
		!strings.Contains(all, "host.threads in agent.json is 0") {
		t.Errorf("%+v", rep)
	}
	if got := tempVarsOf(t, checkProbeEnv([]string{"TMPDIR=/own"}, e.home)); len(got) != 1 || got["TMPDIR"] != "/own" {
		t.Errorf("a probe beside a file in the folder's place: %v", got)
	}
	os.Remove(filepath.Join(e.home, "work", "tmp"))
	if got := tempVarsOf(t, checkProbeEnv([]string{"TMPDIR=/own"}, e.home)); !allNaming(got, filepath.Join(e.home, "work", "tmp")) {
		t.Errorf("a probe: %v", got)
	}
}
