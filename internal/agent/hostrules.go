package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
)

// The rules of a member's host (docs/DEVELOPMENT.md, "The member's host"):
// where a turn's temporary files go, how much room the home's disk has, and
// how many threads the member's runs may use. The launcher sets variables
// and reports. It enforces nothing on a member's processes.

// TurnTempDir takes the temporary files of the home's clients and of the
// commands they run, relative to the home.
const TurnTempDir = "work/tmp"

// turnTempVars are the variables that name a process's temporary folder.
// Each has a reader that knows none of the others: TMPDIR on Linux and macOS
// and in Git Bash's mktemp, TMP and TEMP on Windows, and
// CLAUDE_CODE_TMPDIR for Claude Code's own files, which it keeps in /tmp on
// macOS whatever TMPDIR says.
var turnTempVars = []string{"TMPDIR", "TMP", "TEMP", clientTempVar}

const clientTempVar = "CLAUDE_CODE_TMPDIR"

// turnTemp is TurnTempDir as it was found just now. Dir is "" when it takes
// no files, and Note then says why; for a folder outside the home Note says
// where it is.
type turnTemp struct{ Dir, Note string }

// readyTurnTemp makes the home's TurnTempDir when it is missing and writes
// one small file to it. It makes nothing outside the home: a link there is
// used only when the folder it leads to exists.
func readyTurnTemp(home string) turnTemp {
	home = absHome(home)
	outside, err := findTurnTemp(home)
	dir := filepath.Join(home, filepath.FromSlash(TurnTempDir))
	if err == nil {
		err = tryWrite(dir)
	}
	switch {
	case err != nil:
		return turnTemp{Note: TurnTempDir + " in the home takes no temporary files (" + err.Error() +
			"): turns use the launcher's own temporary folder until it does"}
	case outside != "":
		return turnTemp{Dir: dir, Note: TurnTempDir + " in the home leads to " + outside +
			", outside the home: turns keep their temporary files there"}
	}
	return turnTemp{Dir: dir}
}

// findTurnTemp finds or makes TurnTempDir, and returns the folder it leads to
// when that is outside the home. Its errors name no random path, so that the
// same trouble gives the same words.
func findTurnTemp(home string) (outside string, err error) {
	root, err := realDir(home)
	if err != nil {
		return "", plainErr(err)
	}
	at := home
	for _, part := range []struct {
		name string
		mode os.FileMode
	}{{"work", 0o755}, {"tmp", 0o700}} {
		at = filepath.Join(at, part.name)
		fi, err := os.Stat(at)
		if errors.Is(err, fs.ErrNotExist) {
			if _, lerr := os.Lstat(at); lerr == nil {
				return "", fmt.Errorf("%s is a link to a folder that does not exist", part.name)
			}
			if outside != "" {
				return "", fmt.Errorf("work leads to %s, outside the home, and has no tmp there: the launcher makes none", outside)
			}
			// Another turn command may have made it since.
			if err = os.Mkdir(at, part.mode); err == nil || errors.Is(err, fs.ErrExist) {
				fi, err = os.Stat(at)
			}
		}
		if err != nil {
			return "", plainErr(err)
		}
		if !fi.IsDir() {
			return "", fmt.Errorf("%s is not a folder", part.name)
		}
		real, err := realDir(at)
		if err != nil {
			return "", plainErr(err)
		}
		outside = ""
		if rel, err := filepath.Rel(root, real); err != nil || !filepath.IsLocal(rel) {
			outside = real
		}
	}
	return outside, nil
}

// createTry is os.CreateTemp; tests replace it.
var createTry = os.CreateTemp

// tryWrite writes one small file to dir and removes it.
func tryWrite(dir string) error {
	f, err := createTry(dir, ".aicrew-try-*")
	if err != nil {
		return plainErr(err)
	}
	_, err = f.WriteString("aicrew-agent tries whether this folder takes files\n")
	err = errors.Join(err, f.Close())
	_ = os.Remove(f.Name())
	if err != nil {
		return plainErr(err)
	}
	return nil
}

// plainErr is err's cause without the path, which can hold a random name.
func plainErr(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// environ is env with the temporary-file variables naming the folder. When it
// takes no files, env keeps the system's variables as they are and loses the
// client's own: a launcher or a check started inside a session of the client
// would pass that session's folder on.
func (t turnTemp) environ(env []string) []string {
	if t.Dir == "" {
		return withoutEnv(env, clientTempVar)
	}
	for _, name := range turnTempVars {
		env = withEnv(env, name, t.Dir)
	}
	return env
}

// turnTemps readies TurnTempDir for each client and command a launcher
// starts, and logs what is to be said of it once until that changes. A
// launcher has one, whatever starts the processes (Engine.turnTemps).
type turnTemps struct {
	home string
	log  *slog.Logger
	mu   sync.Mutex
	said string
}

// environ is env for a process that starts now: the folder is looked at
// again for each.
func (t *turnTemps) environ(env []string) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	temp := readyTurnTemp(t.home)
	if temp.Note != t.said {
		if temp.Note != "" {
			t.log.Warn(temp.Note)
		} else {
			t.log.Info("the turns' temporary files go to " + TurnTempDir + " in the home again")
		}
		t.said = temp.Note
	}
	return temp.environ(env)
}

// turnTemps is the launcher's one turnTemps.
func (e *Engine) turnTemps() *turnTemps {
	e.tempsOnce.Do(func() { e.temps = &turnTemps{home: absHome(e.Cfg.Home), log: e.Log} })
	return e.temps
}

// diskWarnPercent is the share of the home's disk under which check warns.
const diskWarnPercent = 10

// DiskReport is the disk that holds the home, as the member's user may use
// it: a quota and the room kept for the system's own user count as used.
type DiskReport struct {
	FreeBytes   uint64 `json:"free_bytes"`
	TotalBytes  uint64 `json:"total_bytes"`
	FreePercent int    `json:"free_percent"`
	Low         bool   `json:"low"`
}

// diskSpace reads a folder's disk; tests replace it.
var diskSpace = readDiskSpace

// readDisk is the report of home's disk.
func readDisk(home string) (*DiskReport, error) {
	free, total, err := diskSpace(home)
	if err == nil && total == 0 {
		err = errors.New("the system gives its size as 0")
	}
	if err != nil {
		return nil, err
	}
	share := float64(free) / float64(total) * 100
	return &DiskReport{FreeBytes: free, TotalBytes: total, FreePercent: int(share), Low: share < diskWarnPercent}, nil
}

// Line is the report in words.
func (d DiskReport) Line() string {
	const gib = 1 << 30
	return fmt.Sprintf("%.1f GiB free of %.1f GiB (%d%%)", float64(d.FreeBytes)/gib, float64(d.TotalBytes)/gib, d.FreePercent)
}

// hostProcessors is how many processors the member's processes may use, as Go
// sees them: a container's processor quota counts. Tests replace it.
var hostProcessors = func() int { return runtime.GOMAXPROCS(0) }

// hostDoc is agent.json's "host" object.
type hostDoc struct {
	Threads *int `json:"threads"`
}

// HostLoad is the member's load limit: how many threads its runs may use
// together. Note says what of agent.json was not used, and noted is that
// text, so that each is said once.
type HostLoad struct {
	Threads int    `json:"threads"`
	Note    string `json:"note,omitempty"`
	noted   string
}

// hostLoad is the load limit agent.json d names, or half of the processors.
func (d agentDoc) hostLoad() HostLoad {
	n := hostProcessors()
	l := HostLoad{Threads: max(n/2, 1)}
	raw := d.top["host"]
	var h hostDoc
	switch err := json.Unmarshal(raw, &h); {
	case len(raw) == 0:
		return l
	case err != nil:
		l.Note = "host in agent.json could not be read: " + unreadFields(raw, reflect.TypeFor[hostDoc]())
	case h.Threads == nil:
		return l
	case *h.Threads < 1:
		l.Note = fmt.Sprintf("host.threads in agent.json is %d, and must be at least 1", *h.Threads)
	case *h.Threads > n:
		l.Note = fmt.Sprintf("host.threads in agent.json is %d, and this host has %d processors", *h.Threads, n)
	default:
		l.Threads = *h.Threads
		return l
	}
	l.Note += fmt.Sprintf(". The default is used: %d", l.Threads)
	l.noted = string(raw)
	return l
}

// ReadHostLoad is the home's load limit, for `session status`.
func ReadHostLoad(home string) (HostLoad, error) {
	d, _, err := readAgentDoc(home)
	if err != nil {
		return HostLoad{}, err
	}
	return d.hostLoad(), nil
}

// line is the limit as a turn's brief says it.
func (l HostLoad) line() string {
	unit := "threads"
	if l.Threads == 1 {
		unit = "thread"
	}
	return fmt.Sprintf("- This host: your builds and tests together use at most %d %s.\n", l.Threads, unit)
}

// checkHost reports the home's disk and what is to be said of the host's
// rules. It never blocks.
func (c *checker) checkHost() {
	disk, err := readDisk(c.o.Home)
	if err != nil {
		c.notice("the free space of the home's disk could not be read: " + strings.TrimSpace(err.Error()))
	} else if c.rep.Disk = disk; disk.Low {
		s := fmt.Sprintf("the disk that holds the home is nearly full: %s, and less than %d%% is free", disk.Line(), diskWarnPercent)
		c.rep.Warnings, c.rep.facts = append(c.rep.Warnings, s), append(c.rep.facts, s)
	}
	load := c.doc.hostLoad()
	c.rep.Load = &load
	for _, s := range []string{readyTurnTemp(c.o.Home).Note, load.Note} {
		if s != "" {
			c.notice(s)
		}
	}
}
