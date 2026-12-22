package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// The home's local aimem service (docs/CREW-CONTRACT.md, "The home's local
// aimem service"; task R5b). A turn's delivery entries, send and find reach
// the hub only through `aimem serve` on the home's own socket, so
// `aicrew-agent serve` runs that service as its child for as long as it
// runs. Nothing here stops the member: without the service a turn has no
// messages and works as before.

const (
	// serviceProbeTimeout bounds one check of the service, connect included.
	serviceProbeTimeout = 2 * time.Second
	// serviceProbeBody is the most of the service's answer that is read.
	serviceProbeBody = 64 << 10
	// serviceCheckEvery is the time between checks of a running service.
	serviceCheckEvery = 10 * time.Second
	// serviceStartPoll is the time between checks while one starts, and
	// serviceStartGrace how long it may take to answer first: a new aimem
	// may migrate the home's stores before it listens.
	serviceStartPoll  = 100 * time.Millisecond
	serviceStartGrace = time.Minute
	// serviceFailures is how many checks in a row a running child may fail
	// before it is replaced.
	serviceFailures = 3
	// The wait before a start after a failed one doubles from the first to
	// the last, without an end; serviceSteady of answers brings it back.
	serviceBackoffFirst = time.Second
	serviceBackoffLast  = 5 * time.Minute
	// serviceEndHold is how long the warning of a child's end waits for a
	// stop of the launcher that explains it. No start is due before it.
	serviceEndHold = serviceBackoffFirst
	serviceSteady  = time.Minute
	// A stopped child has serviceTermWait to end after SIGTERM, and
	// serviceKillWait after the kill that follows.
	serviceTermWait = 10 * time.Second
	serviceKillWait = 5 * time.Second
	// serviceFirstWait is the most the first turn waits for the service.
	serviceFirstWait = 3 * time.Second
	// serviceVersionTimeout bounds `aimem version`.
	serviceVersionTimeout = 10 * time.Second
)

// teamPathMin is the first aimem release whose service delivers a team
// conversation's messages. It is not aicrew's own minimum (supported.json):
// an older aimem runs the member, without messages.
var teamPathMin = semver{0, 28, 0}

// serviceState is what a check of the home's socket found.
type serviceState int

const (
	serviceAbsent    serviceState = iota // nothing listens
	serviceUnusable                      // something listens that this home cannot use
	serviceAnswering                     // the home's service, with the team path
)

// serviceView is one check's result: the version of an answering service,
// or why there is none and what a person does. Every text in it is aicrew's
// own, but for a version, which passed serviceVersion.
type serviceView struct {
	state   serviceState
	version string
	reason  string
	step    string
}

const stopListenerStep = "stop the process that listens on the home's aimem socket; the member's launcher then starts the home's own"

func unusable(reason string) serviceView {
	return serviceView{state: serviceUnusable, reason: reason, step: stopListenerStep}
}

// probeHomeService asks the home's socket for its health. It starts and
// changes nothing. The launcher and check share it.
func probeHomeService(ctx context.Context, home string) serviceView {
	ctx, cancel := context.WithTimeout(ctx, serviceProbeTimeout)
	defer cancel()
	var connected atomic.Bool
	c := http.Client{
		// One connection for one question: an idle one would hold the
		// service's own stop for its whole bound.
		Transport: &http.Transport{DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				conn, err := d.DialContext(ctx, "unix", AimemSocket(home))
				if err == nil {
					connected.Store(true)
				}
				return conn, err
			}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	const silent = "a process holds the home's aimem socket and does not answer"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://aimem/v1/health", nil)
	if err != nil {
		return unusable(silent)
	}
	resp, err := c.Do(req)
	if err != nil {
		// A full queue of a stuck listener refuses for the moment (EAGAIN)
		// or lets the connection wait; both are a listener.
		if connected.Load() || ctx.Err() != nil || errors.Is(err, syscall.EAGAIN) {
			return unusable(silent)
		}
		return serviceView{state: serviceAbsent, reason: "nothing listens on the home's aimem socket"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return unusable(fmt.Sprintf("the listener on the home's aimem socket answers HTTP %d", resp.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, serviceProbeBody+1))
	if err != nil {
		return unusable(silent)
	}
	return readHealth(body, home)
}

// readHealth reads an answer of status 200 for the home.
func readHealth(body []byte, home string) serviceView {
	var a map[string]json.RawMessage
	if len(body) > serviceProbeBody || json.Unmarshal(body, &a) != nil || a == nil {
		return unusable("the listener on the home's aimem socket does not answer as aimem does")
	}
	var root string
	if json.Unmarshal(a["state_root"], &root) != nil || root == "" {
		return unusable("the listener on the home's aimem socket names no state root")
	}
	if !homeStateRoot(home, root) {
		return unusable("the listener on the home's aimem socket serves another state root")
	}
	var v string
	if raw, ok := a["version"]; ok && (json.Unmarshal(raw, &v) != nil || string(raw) == "null") {
		return unusable("the listener on the home's aimem socket names no version aimem writes")
	}
	switch printed, old, ok := serviceVersion(v); {
	case !ok:
		return unusable("the listener on the home's aimem socket names no version aimem writes")
	case old:
		return unusable("the listener on the home's aimem socket is aimem " + printed + ", and messages need " +
			teamPathMin.String() + " or later")
	default:
		return serviceView{state: serviceAnswering, version: printed}
	}
}

// homeStateRoot reports whether root names the home's aimem directory, as
// aicrew spells it or with that spelling's links resolved. root is the
// listener's text, so it is compared and never opened.
func homeStateRoot(home, root string) bool {
	dir := AimemDir(home)
	root = filepath.Clean(root)
	same := func(p string) bool {
		if runtime.GOOS == "windows" {
			return strings.EqualFold(p, root)
		}
		return p == root
	}
	if same(dir) {
		return true
	}
	real, err := filepath.EvalSymlinks(dir)
	return err == nil && same(real)
}

// serviceVersionText is a whole version as aimem's builds write it.
var serviceVersionText = regexp.MustCompile(`^v?[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}([-+][0-9A-Za-z.-]{1,40})?$`)

// unreleasedVersion is how a build that names no release is printed.
const unreleasedVersion = "a build without a release version"

// serviceVersion reads the version aimem names: how it is printed, whether
// it is before the team path, and whether it is a version at all.
func serviceVersion(s string) (printed string, old, ok bool) {
	if s == "" || s == "dev" {
		return unreleasedVersion, false, true
	}
	if !serviceVersionText.MatchString(s) {
		return "", false, false
	}
	v, _, ok := parseVersion(s)
	return s, v.less(teamPathMin), ok
}

// socketPathMax is the longest Unix socket path the platform binds: its
// sun_path without the closing NUL.
func socketPathMax() int {
	if runtime.GOOS == "linux" || runtime.GOOS == "windows" {
		return 107
	}
	return 103
}

// serviceBlocked is why the home's aimem cannot be started as its service,
// or a zero view. It looks at the path and asks the aimem for its version.
func serviceBlocked(ctx context.Context, home, command string) (path string, blocked serviceView) {
	if n := len(AimemSocket(home)); n > socketPathMax() {
		return "", serviceView{reason: fmt.Sprintf("the home's aimem socket path is %d bytes, and this system allows %d", n, socketPathMax()),
			step: "move the member to a home with a shorter path"}
	}
	path, err := exec.LookPath(command)
	if err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		return "", serviceView{reason: "the home's aimem is not found", step: "install aimem, or correct agent.json's aimem_command"}
	}
	ctx, cancel := context.WithTimeout(ctx, serviceVersionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version")
	cmd.Env = serviceEnviron(os.Environ(), home)
	cmd.WaitDelay = time.Second
	out := &tailWriter{max: 4 << 10}
	cmd.Stdout = out
	const step = "check the home's aimem with `aicrew-agent check`"
	if err := cmd.Run(); err != nil {
		return "", serviceView{reason: "`aimem version` failed: " + oneLine(err.Error(), maxRecordText), step: step}
	}
	text := strings.TrimSpace(out.String())
	if _, after, found := strings.Cut(text, " "); found {
		text = after
	}
	printed, old, ok := serviceVersion(text)
	switch {
	case text == "", !ok:
		return "", serviceView{reason: "`aimem version` names no version", step: step}
	case old:
		return "", serviceView{reason: "the home's aimem is " + printed + ", and messages need " + teamPathMin.String() + " or later",
			step: "upgrade aimem"}
	}
	return path, serviceView{}
}

// serviceEnviron is the environment of the home's service: env without any
// aimem variable, with the home's two, and with the home's aimem directory
// as the account's home. aimem adds the variables of the account's
// .config/aimem/env to every process that lacks them; on the account of a
// hub that file names the hub's address and token, and the member's service
// would open the hub's port with them. aimem finds the file by HOME, on
// Windows by USERPROFILE.
func serviceEnviron(env []string, home string) []string {
	out := make([]string, 0, len(env)+4)
	for _, kv := range env {
		n, _, _ := strings.Cut(kv, "=")
		if runtime.GOOS == "windows" {
			n = strings.ToUpper(n)
		}
		if !strings.HasPrefix(n, "AIMEM_") {
			out = append(out, kv)
		}
	}
	out = HomeAimemEnv(out, home)
	out = withEnv(out, "HOME", AimemDir(home))
	return withEnv(out, "USERPROFILE", AimemDir(home))
}

// serviceExpected reports whether the home has a hub name to serve: the
// last ensure bound it, or an earlier one left its key. An ensure that got
// no answer replaces the record, and the binding aimem holds stays.
func serviceExpected(home string) bool {
	if rec, ok, err := LoadHubNameRecord(home); err == nil && ok && rec.BoundAt != nil {
		return true
	}
	dir := filepath.Dir(NameKeyFile(home, "x"))
	keys, _ := os.ReadDir(dir)
	for _, k := range keys {
		if strings.HasSuffix(k.Name(), ".key") && keyFileState(filepath.Join(dir, k.Name())) == statePresent {
			return true
		}
	}
	return false
}

// serviceChild is a started service. The launcher stops no other process.
type serviceChild interface {
	// Done is closed once the process has ended and was waited for.
	Done() <-chan struct{}
	// End says how it ended, and its last line, once Done is closed.
	End() (how, last string)
	PID() int
	Terminate() error
	Kill() error
}

// childEnd is a child's end whose warning waits until due.
type childEnd struct {
	how, last string
	due       time.Time
}

// homeService runs the home's service. One goroutine, run's, owns the
// child; the fields below it are what the tests replace.
type homeService struct {
	home string
	log  *slog.Logger

	now      func() time.Time
	pause    func(ctx context.Context, d time.Duration, wake <-chan struct{})
	expected func() bool
	probe    func(ctx context.Context) serviceView
	blocked  func(ctx context.Context) (string, serviceView)
	start    func(path string) (serviceChild, error)

	child     serviceChild
	startedAt time.Time // the child's start
	answered  bool      // the child has answered
	failures  int       // checks failed in a row by a child that answered, or is past its grace
	since     time.Time // since when the service answers without a break; zero: it does not
	backoff   time.Duration
	notBefore time.Time // no start before it
	said      string    // the last state logged
	unsaid    *childEnd // the child's end not yet logged

	// settled is set once the first turn has nothing more to wait for.
	settled atomic.Bool
	// closing: the launcher ends its turns, and no service starts any more.
	closing atomic.Bool
	cancel  context.CancelFunc
	ended   chan struct{}
	once    sync.Once
}

func newHomeService(home, command string, log *slog.Logger) *homeService {
	return &homeService{home: home, log: log, now: time.Now, pause: pauseFor,
		expected: func() bool { return serviceExpected(home) },
		probe:    func(ctx context.Context) serviceView { return probeHomeService(ctx, home) },
		blocked:  func(ctx context.Context) (string, serviceView) { return serviceBlocked(ctx, home, command) },
		start:    func(path string) (serviceChild, error) { return startAimemService(path, home, log) },
		ended:    make(chan struct{}),
	}
}

// pauseFor waits for d, for ctx's end or for wake.
func pauseFor(ctx context.Context, d time.Duration, wake <-chan struct{}) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-wake:
	case <-t.C:
	}
}

// Start runs the service until Stop.
func (s *homeService) Start() {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go s.run(ctx)
}

// Close lets a service that runs go on for the turn that ends, and starts
// none in the place of one that ends: under systemd the service gets the
// launcher's own SIGTERM.
func (s *homeService) Close() { s.closing.Store(true) }

// Stop ends the service, and Wait returns once the child is gone or its
// stop's bound has passed.
func (s *homeService) Stop() { s.once.Do(s.cancel) }
func (s *homeService) Wait() { <-s.ended }

func (s *homeService) run(ctx context.Context) {
	defer close(s.ended)
	// Linux sends a child its parent-death signal when the thread that
	// started it ends, so the thread stays this goroutine's.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for ctx.Err() == nil {
		d := s.step(ctx)
		var wake <-chan struct{}
		if s.child != nil {
			wake = s.child.Done()
		}
		s.pause(ctx, d, wake)
	}
	s.settled.Store(true)
	s.stopChild("")
}

// step looks at the service once, does what its state asks for, and
// returns the time until the next look.
func (s *homeService) step(ctx context.Context) time.Duration {
	if s.child != nil {
		select {
		case <-s.child.Done():
			how, last := s.child.End()
			s.child, s.since = nil, time.Time{}
			if !s.over(ctx) {
				s.putOff()
				s.unsaid = &childEnd{how: how, last: last, due: s.now().Add(serviceEndHold)}
			}
		default:
		}
	}
	if e := s.unsaid; e != nil {
		// A stop sent to the launcher and its service together (systemd)
		// can end the service before the launcher has read its own signal.
		// The end is then the stop's, and its warning is dropped, as it is
		// where the launcher ends before the warning is due.
		if left := e.due.Sub(s.now()); left > 0 && !s.over(ctx) {
			return left
		}
		s.unsaid = nil
		if !s.over(ctx) {
			s.say("the home's aimem service ended: "+e.how, slog.LevelWarn, "last_line", e.last)
		}
	}
	if s.child == nil && (s.over(ctx) || !s.expected()) {
		s.settled.Store(true)
		return serviceCheckEvery
	}
	v := s.probe(ctx)
	if ctx.Err() != nil {
		return 0
	}
	if v.state == serviceAnswering {
		return s.answers(v)
	}
	s.since = time.Time{}
	if s.child != nil {
		return s.childSilent(v)
	}
	if v.state == serviceUnusable {
		s.failed(v.reason, "next_action", v.step)
		return s.untilStart()
	}
	if d := s.untilStart(); d > 0 {
		return d
	}
	path, blocked := s.blocked(ctx)
	if blocked.reason != "" {
		if ctx.Err() == nil {
			s.failed(blocked.reason, "next_action", blocked.step)
		}
		return s.untilStart()
	}
	// The stop is read right before the start.
	if s.over(ctx) {
		return serviceCheckEvery
	}
	child, err := s.start(path)
	if err != nil {
		s.failed("the home's aimem service did not start: " + oneLine(err.Error(), maxRecordText))
		return s.untilStart()
	}
	s.child, s.startedAt, s.answered, s.failures = child, s.now(), false, 0
	return serviceStartPoll
}

// over reports whether the launcher stops or is about to.
func (s *homeService) over(ctx context.Context) bool { return ctx.Err() != nil || s.closing.Load() }

// answers records a check the service passed.
func (s *homeService) answers(v serviceView) time.Duration {
	now := s.now()
	if s.since.IsZero() {
		s.since = now
	}
	if now.Sub(s.since) >= serviceSteady {
		s.backoff = 0
	}
	s.failures = 0
	if s.child != nil {
		s.answered = true
		s.say("the home's aimem service answers", slog.LevelInfo, "version", v.version, "pid", s.child.PID())
	} else {
		s.say("the home's aimem socket is served by a process this launcher did not start; it is used and never stopped",
			slog.LevelInfo, "version", v.version)
	}
	s.settled.Store(true)
	return serviceCheckEvery
}

// childSilent handles a failed check of the running child: it waits for one
// that starts, and replaces one that failed serviceFailures times.
func (s *homeService) childSilent(v serviceView) time.Duration {
	if !s.answered && s.now().Sub(s.startedAt) < serviceStartGrace {
		return serviceStartPoll
	}
	if s.failures++; s.failures < serviceFailures {
		return serviceCheckEvery
	}
	// Its end is waited for before another starts: the first one's end
	// would remove the second one's socket.
	if !s.stopChild("the home's aimem service does not answer; it is stopped and started again") {
		s.failed("the home's aimem service did not end after a kill, so no other is started beside it")
		return s.untilStart()
	}
	s.failed("the home's aimem service was stopped: " + v.reason)
	return s.untilStart()
}

// failed logs a state in which no service answers, and puts the next start
// behind the back-off.
func (s *homeService) failed(state string, args ...any) {
	s.say(state, slog.LevelWarn, args...)
	s.putOff()
}

// putOff puts the next start behind the back-off.
func (s *homeService) putOff() {
	s.settled.Store(true)
	s.backoff = min(max(2*s.backoff, serviceBackoffFirst), serviceBackoffLast)
	s.notBefore = s.now().Add(s.backoff)
}

// untilStart is the time left before a start is due, read now.
func (s *homeService) untilStart() time.Duration { return max(s.notBefore.Sub(s.now()), 0) }

// say logs a state once, until another replaces it; another reason or last
// line is another state.
func (s *homeService) say(state string, level slog.Level, args ...any) {
	said := state + fmt.Sprint(args...)
	if s.said == said {
		return
	}
	s.said = said
	s.log.Log(context.Background(), level, state, args...)
}

// stopChild stops the child and reports whether it is gone. Its whole time
// is serviceTermWait and serviceKillWait.
func (s *homeService) stopChild(why string) bool {
	if s.child == nil {
		return true
	}
	if why != "" {
		s.log.Warn(why, "pid", s.child.PID())
	}
	_ = s.child.Terminate()
	if !s.waitChild(serviceTermWait) {
		s.log.Warn("the home's aimem service did not end after its stop; killing it", "pid", s.child.PID())
		_ = s.child.Kill()
		if !s.waitChild(serviceKillWait) {
			s.log.Error("the home's aimem service did not end after a kill", "pid", s.child.PID())
			return false
		}
	}
	s.child = nil
	return true
}

// waitChild waits at most d for the child's end.
func (s *homeService) waitChild(d time.Duration) bool {
	end := s.now().Add(d)
	for {
		select {
		case <-s.child.Done():
			return true
		default:
		}
		left := end.Sub(s.now())
		if left <= 0 {
			return false
		}
		s.pause(context.Background(), left, s.child.Done())
	}
}

// waitFirst holds the first turn until the service answers or is known not
// to, for at most serviceFirstWait.
func (s *homeService) waitFirst(ctx context.Context) {
	end := s.now().Add(serviceFirstWait)
	for ctx.Err() == nil && !s.settled.Load() && s.now().Before(end) {
		s.pause(ctx, min(serviceStartPoll/2, end.Sub(s.now())), nil)
	}
}

// aimemServiceProcess is the real service's process.
type aimemServiceProcess struct {
	cmd  *exec.Cmd
	out  *tailWriter
	done chan struct{}
	err  error
}

// startAimemService starts `aimem serve` for the home, bound to this
// launcher as a turn's client is.
func startAimemService(path, home string, log *slog.Logger) (serviceChild, error) {
	p := &aimemServiceProcess{cmd: exec.Command(path, "serve"), out: &tailWriter{max: 4 << 10}, done: make(chan struct{})}
	p.cmd.Dir = home
	p.cmd.Env = serviceEnviron(os.Environ(), home)
	p.cmd.Stdout, p.cmd.Stderr = p.out, p.out
	// A process of the service's that keeps its output open does not hold
	// the wait for it.
	p.cmd.WaitDelay = time.Second
	bindToLauncher(p.cmd)
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	release, err := afterStart(p.cmd)
	if err != nil {
		log.Warn("the home's aimem service will not be stopped if the launcher is killed", "error", err.Error())
	}
	go func() {
		p.err = p.cmd.Wait()
		release()
		close(p.done)
	}()
	return p, nil
}

func (p *aimemServiceProcess) Done() <-chan struct{} { return p.done }
func (p *aimemServiceProcess) PID() int              { return p.cmd.Process.Pid }
func (p *aimemServiceProcess) Terminate() error      { return terminate(p.cmd) }
func (p *aimemServiceProcess) Kill() error           { return p.cmd.Process.Kill() }

func (p *aimemServiceProcess) End() (how, last string) {
	how = "exit status 0"
	if p.err != nil {
		how = oneLine(p.err.Error(), maxRecordText)
	}
	return how, p.out.lastLine()
}

// tailWriter keeps the last max bytes written to it.
type tailWriter struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (t *tailWriter) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if n := len(t.buf) - t.max; n > 0 {
		t.buf = append(t.buf[:0], t.buf[n:]...)
	}
	return len(p), nil
}

func (t *tailWriter) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// lastLine is the last line that is not blank, cleaned and bounded.
func (t *tailWriter) lastLine() string {
	lines := bytes.Split([]byte(t.String()), []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(oneLine(string(lines[i]), maxRecordText)); l != "" {
			return l
		}
	}
	return ""
}
