package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/store"
)

// fakeServiceEnv makes the test binary the home's `aimem serve`, and names
// how it behaves; fakeServiceVersionEnv is the version it and `aimem
// version` name.
const (
	fakeServiceEnv        = "AICREW_FAKE_SERVICE"
	fakeServiceVersionEnv = "AICREW_FAKE_SERVICE_VERSION"
)

// fakeServiceMain listens on the home's socket as aimem does: it fills
// missing variables from the account's env file, removes a stale socket,
// and refuses to start beside a listener.
func fakeServiceMain(mode string) int {
	if mode == "exit" {
		fmt.Fprintln(os.Stderr, "first line\naimem: listen unix: the \x1b[31mlast\x1b[0m line")
		return 1
	}
	if h, err := os.UserHomeDir(); err == nil {
		b, _ := os.ReadFile(filepath.Join(h, ".config", "aimem", "env"))
		for _, l := range strings.Split(string(b), "\n") {
			if k, v, ok := strings.Cut(strings.TrimSpace(l), "="); ok && os.Getenv(k) == "" {
				os.Setenv(k, v)
			}
		}
	}
	if addr := os.Getenv("AIMEM_HTTP_LISTEN"); addr != "" {
		if _, err := net.Listen("tcp", addr); err != nil {
			fmt.Fprintln(os.Stderr, "tcp serve", err)
		}
	}
	sock := os.Getenv(SocketEnv)
	if c, err := net.Dial("unix", sock); err == nil {
		c.Close()
		fmt.Fprintln(os.Stderr, "aimem: another aimem is already serving on "+sock)
		return 1
	}
	os.Remove(sock)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		fmt.Fprintln(os.Stderr, "aimem:", err)
		return 1
	}
	_ = os.WriteFile(filepath.Join(os.Getenv(StateDirEnv), "service-env"), []byte(strings.Join(os.Environ(), "\n")), 0o600)
	go http.Serve(ln, healthHandler(os.Getenv(StateDirEnv), os.Getenv(fakeServiceVersionEnv)))
	<-stop
	if mode == "slow" {
		time.Sleep(500 * time.Millisecond)
	}
	ln.Close()
	return 0
}

// fakeVersionWait is an `aimem version` that answers once the test lets it.
func fakeVersionWait() {
	dir := os.Getenv(StateDirEnv)
	_ = os.WriteFile(filepath.Join(dir, "version-asked"), nil, 0o600)
	for !fileExists(filepath.Join(dir, "version-go")) {
		time.Sleep(10 * time.Millisecond)
	}
	fmt.Println("aimem v0.28.0")
	_ = os.WriteFile(filepath.Join(dir, "version-done"), nil, 0o600)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func healthHandler(root, version string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"status":"ok","state_root":%q,"version":%q}`, root, version)
	})
}

// serviceHome is a home with a short path, a bound name and an aimem
// directory; the test binary is its aimem in the mode.
func serviceHome(t *testing.T, mode string) string {
	t.Helper()
	home, err := os.MkdirTemp("", "ah")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	bindHome(t, home)
	t.Setenv(fakeServiceEnv, mode)
	t.Setenv(fakeServiceVersionEnv, "v0.28.0")
	return home
}

func bindHome(t *testing.T, home string) {
	t.Helper()
	if err := os.MkdirAll(AimemDir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := SaveHubNameRecord(home, HubNameRecord{At: now, Name: "w.crew", Address: "hub:w.crew", BoundAt: &now}); err != nil {
		t.Fatal(err)
	}
}

// serviceWorld is a homeService on a clock of its own, on which every wait
// ends late, with a scripted socket and children.
type serviceWorld struct {
	*homeService
	t       *testing.T
	clock   time.Time
	log     *lockedBuffer
	bound   bool
	view    serviceView // what a foreign listener, or nothing, answers
	block   serviceView
	make    func() *fakeChild // the next child; nil: a start fails
	kids    []*fakeChild
	starts  []time.Time
	last    string // a child's last line
	asked   int    // times the aimem was looked at before a start
	onBlock func()
}

type fakeChild struct {
	w         *serviceWorld
	done      chan struct{}
	answersAt time.Time
	silent    bool
	ignores   bool // SIGTERM
	immortal  bool
	stops     []string
	stoppedAt []time.Time
}

func (c *fakeChild) Done() <-chan struct{} { return c.done }
func (c *fakeChild) End() (string, string) {
	return "exit status 1", cmp.Or(c.w.last, "its last line")
}
func (c *fakeChild) PID() int { return 4000 + slices.Index(c.w.kids, c) }
func (c *fakeChild) alive() bool {
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}
func (c *fakeChild) end() {
	if c.alive() {
		close(c.done)
	}
}
func (c *fakeChild) stop(how string, dies bool) error {
	c.stops, c.stoppedAt = append(c.stops, how), append(c.stoppedAt, c.w.clock)
	if dies {
		c.end()
	}
	return nil
}
func (c *fakeChild) Terminate() error { return c.stop("term", !c.ignores && !c.immortal) }
func (c *fakeChild) Kill() error      { return c.stop("kill", !c.immortal) }

var answeringView = serviceView{state: serviceAnswering, version: "v0.28.0"}

func newServiceWorld(t *testing.T) *serviceWorld {
	w := &serviceWorld{t: t, clock: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC), log: &lockedBuffer{}, bound: true,
		view: serviceView{state: serviceAbsent, reason: "nothing listens"}}
	w.make = func() *fakeChild { return &fakeChild{answersAt: w.clock.Add(300 * time.Millisecond)} }
	s := newHomeService("home", "aimem", slog.New(slog.NewTextHandler(w.log, nil)))
	s.now = func() time.Time { return w.clock }
	s.pause = func(ctx context.Context, d time.Duration, wake <-chan struct{}) {
		select {
		case <-wake:
			return
		default:
		}
		if ctx.Err() == nil {
			w.clock = w.clock.Add(max(d, 0) + time.Millisecond)
		}
	}
	s.expected = func() bool { return w.bound }
	s.probe = func(context.Context) serviceView {
		for _, c := range w.kids {
			if c.alive() && !c.silent && !w.clock.Before(c.answersAt) {
				return answeringView
			}
		}
		return w.view
	}
	s.blocked = func(context.Context) (string, serviceView) {
		w.asked++
		if w.onBlock != nil {
			w.onBlock()
		}
		return "aimem", w.block
	}
	s.start = func(string) (serviceChild, error) {
		for _, c := range w.kids {
			if c.alive() {
				t.Fatal("a second service was started beside a living one")
			}
		}
		w.starts = append(w.starts, w.clock)
		c := w.make()
		if c == nil {
			return nil, errors.New("exec format error")
		}
		c.w, c.done = w, make(chan struct{})
		w.kids = append(w.kids, c)
		return c, nil
	}
	w.homeService = s
	return w
}

// during runs the service's loop for d of its clock.
func (w *serviceWorld) during(ctx context.Context, d time.Duration) {
	for end := w.clock.Add(d); w.clock.Before(end) && ctx.Err() == nil; {
		wait := w.step(ctx)
		var wake <-chan struct{}
		if w.child != nil {
			wake = w.child.Done()
		}
		w.pause(ctx, wait, wake)
	}
}

func (w *serviceWorld) logged(text string) int { return strings.Count(w.log.String(), text) }

func TestHomeServiceStartStates(t *testing.T) {
	ctx := context.Background()
	unusableView := serviceView{state: serviceUnusable, reason: "a listener that is of no use", step: "stop it"}
	for _, tc := range []struct {
		name string
		set  func(w *serviceWorld)
		// starts and asked after an hour; then the state's exit, and a
		// service that answers within the back-off's longest wait.
		starts int
		exit   func(w *serviceWorld)
		own    bool // the service after the exit is the launcher's
		log    string
	}{
		{"nothing listens", func(w *serviceWorld) {}, 1, nil, true, "service answers"},
		{"a home without a bound name", func(w *serviceWorld) { w.bound = false }, 0,
			func(w *serviceWorld) { w.bound = true }, true, ""},
		{"a listener that is not the launcher's", func(w *serviceWorld) { w.view = answeringView }, 0,
			func(w *serviceWorld) { w.view = serviceView{} }, true, "did not start; it is used and never stopped"},
		{"a listener of no use", func(w *serviceWorld) { w.view = unusableView }, 0,
			func(w *serviceWorld) { w.view = serviceView{} }, true, "a listener that is of no use"},
		{"an aimem that cannot serve", func(w *serviceWorld) { w.block = serviceView{reason: "aimem is too old", step: "upgrade"} }, 0,
			func(w *serviceWorld) { w.block = serviceView{} }, true, "aimem is too old"},
		{"a start that fails", func(w *serviceWorld) { w.make = func() *fakeChild { return nil } }, 20,
			func(w *serviceWorld) { w.make = func() *fakeChild { return &fakeChild{} } }, true, "did not start: exec format error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newServiceWorld(t)
			tc.set(w)
			w.during(ctx, time.Hour)
			if len(w.starts) != tc.starts {
				t.Fatalf("%d starts in an hour, want %d", len(w.starts), tc.starts)
			}
			if w.asked > 20 {
				t.Fatalf("the aimem was looked at %d times in an hour", w.asked)
			}
			if tc.log != "" && w.logged(tc.log) != 1 {
				t.Fatalf("the state is logged %d times, want once:\n%s", w.logged(tc.log), w.log.String())
			}
			if tc.exit == nil {
				return
			}
			tc.exit(w)
			w.during(ctx, serviceBackoffLast+time.Minute)
			if w.child == nil || !w.answered {
				t.Fatalf("no service of its own after the state ended:\n%s", w.log.String())
			}
		})
	}
}

// The wait before a start doubles to its longest, and a minute of answers
// brings it back to its first.
func TestHomeServiceBackoff(t *testing.T) {
	ctx := context.Background()
	w := newServiceWorld(t)
	w.make = func() *fakeChild { return nil }
	w.during(ctx, time.Hour)
	want := []time.Duration{1, 2, 4, 8, 16, 32, 64, 128, 256, 300, 300}
	for i, d := range want {
		got := w.starts[i+1].Sub(w.starts[i])
		if got < d*time.Second || got > d*time.Second+time.Second {
			t.Fatalf("start %d came %s after the one before, want %ds", i+1, got, d)
		}
	}
	w.make = func() *fakeChild { return &fakeChild{} }
	w.during(ctx, serviceBackoffLast+2*serviceSteady)
	n, died := len(w.starts), w.clock
	w.kids[0].end()
	w.during(ctx, 5*time.Second)
	if len(w.starts) != n+1 || w.starts[n].Sub(died) < serviceBackoffFirst || w.starts[n].Sub(died) > serviceBackoffFirst+time.Second {
		t.Fatalf("after a steady service died: starts %v, died %v", w.starts[n:], died)
	}
	if w.logged("service ended: exit status 1") != 1 || w.logged("its last line") != 1 {
		t.Fatalf("the death is not logged with its last line:\n%s", w.log.String())
	}
	// A minute with a gap in it is not steady.
	w.backoff = 8 * time.Second
	w.since = time.Time{}
	w.during(ctx, 40*time.Second)
	w.kids[len(w.kids)-1].silent = true
	w.step(ctx)
	w.kids[len(w.kids)-1].silent = false
	w.during(ctx, 40*time.Second)
	if w.backoff != 8*time.Second {
		t.Fatalf("the back-off is %s after a minute with a gap", w.backoff)
	}
	w.during(ctx, serviceSteady)
	// A service that dies each time before a minute has passed is not steady.
	w.make = func() *fakeChild { return &fakeChild{} }
	for range 6 {
		w.kids[len(w.kids)-1].end()
		n = len(w.starts)
		for len(w.starts) == n {
			w.during(ctx, time.Second)
		}
		w.during(ctx, 20*time.Second)
	}
	if w.backoff < 32*time.Second {
		t.Fatalf("a service that keeps dying is started again after %s", w.backoff)
	}
}

func TestHomeServiceSilentChild(t *testing.T) {
	ctx := context.Background()
	t.Run("slow to start", func(t *testing.T) {
		w := newServiceWorld(t)
		w.make = func() *fakeChild { return &fakeChild{answersAt: w.clock.Add(50 * time.Second)} }
		w.during(ctx, 10*time.Minute)
		if len(w.starts) != 1 || !w.answered {
			t.Fatalf("%d starts, answered %v", len(w.starts), w.answered)
		}
	})
	t.Run("two failed checks", func(t *testing.T) {
		w := newServiceWorld(t)
		w.during(ctx, time.Minute)
		w.kids[0].silent = true
		w.step(ctx)
		w.step(ctx)
		w.kids[0].silent = false
		w.during(ctx, time.Minute)
		if len(w.starts) != 1 || len(w.kids[0].stops) != 0 || w.failures != 0 {
			t.Fatalf("starts %d, stops %v, failures %d", len(w.starts), w.kids[0].stops, w.failures)
		}
	})
	for _, tc := range []struct {
		name    string
		kid     fakeChild
		stops   string
		another bool
	}{
		{"its socket is lost", fakeChild{}, "term", true},
		{"it ignores SIGTERM", fakeChild{ignores: true}, "term kill", true},
		{"it outlives a kill", fakeChild{immortal: true}, "term kill", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newServiceWorld(t)
			w.make = func() *fakeChild { k := tc.kid; return &k }
			// It has answered, so its start's minute counts no more.
			w.during(ctx, serviceCheckEvery)
			w.kids[0].silent = true
			w.make = func() *fakeChild { return &fakeChild{} }
			w.during(ctx, 50*time.Second)
			if got := strings.Join(w.kids[0].stops[:min(2, len(w.kids[0].stops))], " "); got != tc.stops {
				t.Fatalf("stops %q, want %q", got, tc.stops)
			}
			if tc.another != (len(w.starts) == 2) {
				t.Fatalf("%d starts", len(w.starts))
			}
		})
	}
}

// A stop that comes while the loop looks at the socket or at the aimem
// starts nothing, and one that comes with a death starts no other.
func TestHomeServiceStopStartsNothing(t *testing.T) {
	for _, at := range []string{"probe", "blocked", "death"} {
		t.Run(at, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			w := newServiceWorld(t)
			switch at {
			case "probe":
				// A check cut short reads as a listener that does not answer.
				w.probe = func(context.Context) serviceView { cancel(); return unusable("cut short") }
			case "blocked":
				w.onBlock = cancel
			case "death":
				w.during(ctx, time.Minute)
				w.kids[0].end()
				cancel()
			}
			n, logged := len(w.starts), w.log.String()
			w.step(ctx)
			if len(w.starts) != n || w.log.String() != logged {
				t.Fatalf("%d starts after the stop:\n%s", len(w.starts)-n, w.log.String())
			}
		})
	}
}

// While the launcher ends its turns a running service goes on, and one that
// ends, as under systemd, is not started again and is no failure.
func TestHomeServiceClosing(t *testing.T) {
	ctx := context.Background()
	w := newServiceWorld(t)
	w.during(ctx, time.Minute)
	w.Close()
	w.during(ctx, time.Minute)
	if !w.kids[0].alive() || len(w.kids[0].stops) != 0 {
		t.Fatal("the service was stopped before the turns ended")
	}
	w.kids[0].end()
	w.during(ctx, 10*time.Minute)
	if len(w.starts) != 1 || w.asked != 1 || w.logged("ended") != 0 {
		t.Fatalf("%d starts:\n%s", len(w.starts), w.log.String())
	}
	w = newServiceWorld(t)
	w.onBlock = w.Close
	w.during(ctx, time.Minute)
	if len(w.starts) != 0 {
		t.Fatal("a service was started after the stop was asked for")
	}
}

// A stop that reaches the service and the launcher together: the service's
// end is seen before the stop is marked, and is no failure. A death without
// a stop is logged once a stop had its time to come, also where the next
// start is far away.
func TestHomeServiceEndBeforeTheStop(t *testing.T) {
	for name, stop := range map[string]func(w *serviceWorld, cancel func()){
		"the stop is marked":   func(w *serviceWorld, _ func()) { w.Close() },
		"the supervisor stops": func(_ *serviceWorld, cancel func()) { cancel() },
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			w := newServiceWorld(t)
			w.during(ctx, time.Minute)
			w.kids[0].end()
			if d := w.step(ctx); w.child != nil || d <= 0 || d > serviceEndHold {
				t.Fatalf("the end was not taken in: child %v, next look in %s", w.child, d)
			}
			stop(w, cancel)
			w.during(ctx, 10*time.Minute)
			w.step(ctx)
			if len(w.starts) != 1 || w.asked != 1 || w.logged("level=WARN") != 0 {
				t.Fatalf("%d starts:\n%s", len(w.starts), w.log.String())
			}
		})
	}
	ctx := context.Background()
	w := newServiceWorld(t)
	w.during(ctx, time.Minute)
	w.backoff = serviceBackoffLast
	w.since = w.clock // a steady minute would bring the back-off to its first
	died := w.clock
	w.kids[0].end()
	for w.logged("service ended: exit status 1") == 0 {
		if w.clock.Sub(died) > serviceEndHold+time.Second {
			t.Fatalf("the death is not logged %s after it:\n%s", w.clock.Sub(died), w.log.String())
		}
		w.during(ctx, 100*time.Millisecond)
	}
	if w.clock.Sub(died) < serviceEndHold || len(w.starts) != 1 {
		t.Fatalf("logged %s after the death, %d starts", w.clock.Sub(died), len(w.starts))
	}
}

// A cause that stays is logged once, and another cause again.
func TestHomeServiceLogsEachReason(t *testing.T) {
	ctx := context.Background()
	w := newServiceWorld(t)
	w.make = func() *fakeChild { return &fakeChild{silent: true} }
	tries := func(n int) {
		for range n {
			before := len(w.starts)
			for len(w.starts) == before {
				w.during(ctx, time.Second)
			}
			w.kids[len(w.kids)-1].end()
		}
		w.step(ctx)
	}
	tries(4)
	if w.logged("service ended") != 1 {
		t.Fatalf("four like ends:\n%s", w.log.String())
	}
	w.last = "another cause"
	tries(3)
	if w.logged("service ended") != 2 || w.logged("another cause") != 1 {
		t.Fatalf("another cause:\n%s", w.log.String())
	}
}

// The stop's whole time is 15 seconds at the worst, and a process the
// launcher did not start is not stopped.
func TestHomeServiceStop(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kid   fakeChild
		most  time.Duration
		stops int
		gone  bool
	}{
		{"it ends", fakeChild{}, 0, 1, true},
		{"it ignores SIGTERM", fakeChild{ignores: true}, serviceTermWait, 2, true},
		{"it outlives a kill", fakeChild{immortal: true}, serviceTermWait + serviceKillWait, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newServiceWorld(t)
			w.make = func() *fakeChild { k := tc.kid; return &k }
			w.during(context.Background(), time.Minute)
			begun := w.clock
			if gone := w.stopChild(""); gone != tc.gone || len(w.kids[0].stops) != tc.stops {
				t.Fatalf("gone %v, stops %v", gone, w.kids[0].stops)
			}
			if took := w.clock.Sub(begun); took < tc.most || took > tc.most+10*time.Millisecond {
				t.Fatalf("the stop took %s, want %s", took, tc.most)
			}
		})
	}
	w := newServiceWorld(t)
	w.view = answeringView
	w.during(context.Background(), time.Minute)
	if !w.stopChild("") || len(w.kids) != 0 {
		t.Fatal("a listener that is not the launcher's was touched")
	}
}

// The first turn waits for a service that starts, never past its bound, and
// not at all where none comes.
func TestHomeServiceFirstTurnWaits(t *testing.T) {
	ctx := context.Background()
	w := newServiceWorld(t)
	begun := w.clock
	w.waitFirst(ctx)
	if took := w.clock.Sub(begun); took < serviceFirstWait || took > serviceFirstWait+time.Millisecond {
		t.Fatalf("waited %s for a service that never settles", took)
	}
	for name, set := range map[string]func(w *serviceWorld){
		"no bound name": func(w *serviceWorld) { w.bound = false },
		"a failure":     func(w *serviceWorld) { w.block = serviceView{reason: "no aimem"} },
		"a listener":    func(w *serviceWorld) { w.view = answeringView },
	} {
		w := newServiceWorld(t)
		set(w)
		w.step(ctx)
		begun := w.clock
		if w.waitFirst(ctx); w.clock != begun {
			t.Errorf("%s: waited %s", name, w.clock.Sub(begun))
		}
	}
	w = newServiceWorld(t)
	w.step(ctx)
	if w.settled.Load() {
		t.Error("a service that starts is not settled before it answers")
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	begun = w.clock
	if w.waitFirst(stopped); w.clock != begun {
		t.Error("a stopped launcher's first turn still waits")
	}
}

func TestReadHealth(t *testing.T) {
	home := t.TempDir()
	dir := AimemDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := func(root, version string) string { return fmt.Sprintf(`{"state_root":%q,"version":%s}`, root, version) }
	const v = `"v0.28.0"`
	const none, other, notAimem, badVersion = "names no state root", "serves another state root", "does not answer as aimem does",
		"names no version aimem writes"
	upper := other
	slashes := other
	if runtime.GOOS == "windows" {
		upper, slashes = "", ""
	}
	evil := `"v0.28.0\n\u001b[2Jforged"`
	for _, tc := range []struct{ name, body, want, version string }{
		{"the home's", body(dir, v), "", "v0.28.0"},
		{"a trailing separator", body(dir+string(filepath.Separator), v), "", "v0.28.0"},
		{"another letter case", body(strings.ToUpper(dir), v), upper, "v0.28.0"},
		{"the other separator", body(strings.ReplaceAll(dir, "/", `\`), v), slashes, "v0.28.0"},
		{"another root", body(t.TempDir(), v), other, ""},
		{"the home itself", body(home, v), other, ""},
		{"a relative root", body("aimem", v), other, ""},
		{"an empty root", body("", v), none, ""},
		{"a null root", `{"state_root":null,"version":"v0.28.0"}`, none, ""},
		{"no root", `{"version":"v0.28.0"}`, none, ""},
		{"a root of another type", `{"state_root":7}`, none, ""},
		{"not JSON", "aimem", notAimem, ""},
		{"an array", "[]", notAimem, ""},
		{"null", "null", notAimem, ""},
		{"nothing", "", notAimem, ""},
		{"at the bound", body(dir, v) + strings.Repeat(" ", 65536-len(body(dir, v))), "", "v0.28.0"},
		{"over the bound", body(dir, v) + strings.Repeat(" ", 65537-len(body(dir, v))), notAimem, ""},
		{"no v", body(dir, `"0.28.0"`), "", "0.28.0"},
		{"later", body(dir, `"v1.0.0"`), "", "v1.0.0"},
		{"a pre-release", body(dir, `"v0.28.0-rc1"`), "", "v0.28.0-rc1"},
		{"a source build", body(dir, `"v0.28.0-5-gabc123"`), "", "v0.28.0-5-gabc123"},
		{"older", body(dir, `"v0.27.9"`), "is aimem v0.27.9, and messages need 0.28.0 or later", ""},
		{"an older source build", body(dir, `"v0.27.0-9-gabc"`), "is aimem v0.27.0-9-gabc", ""},
		{"dev", body(dir, `"dev"`), "", unreleasedVersion},
		{"an empty version", body(dir, `""`), "", unreleasedVersion},
		{"no version", fmt.Sprintf(`{"state_root":%q}`, dir), "", unreleasedVersion},
		{"a null version", body(dir, "null"), badVersion, ""},
		{"a number", body(dir, "28"), badVersion, ""},
		{"text", body(dir, `"latest"`), badVersion, ""},
		{"a version inside a text", body(dir, `"aimem v0.28.0"`), badVersion, ""},
		{"a line after the version", body(dir, evil), badVersion, ""},
		{"a newline at its end", body(dir, `"v0.28.0\n"`), badVersion, ""},
		{"a number too large", body(dir, `"v99999999999999999999.0.0"`), badVersion, ""},
		{"a long suffix", body(dir, `"v0.28.0-`+strings.Repeat("a", 41)+`"`), badVersion, ""},
	} {
		got := readHealth([]byte(tc.body), home)
		if tc.want == "" {
			if got.state != serviceAnswering || got.version != tc.version {
				t.Errorf("%s: %+v, want version %q", tc.name, got, tc.version)
			}
			continue
		}
		if got.state != serviceUnusable || !strings.Contains(got.reason, tc.want) || got.step != stopListenerStep {
			t.Errorf("%s: %+v, want %q", tc.name, got, tc.want)
		}
	}
}

// The home reached through a link: its own spelling and the resolved one
// are the home's, a third one is not looked at.
func TestReadHealthThroughALink(t *testing.T) {
	base := t.TempDir()
	real, link, third := filepath.Join(base, "real"), filepath.Join(base, "link"), filepath.Join(base, "third")
	if err := os.MkdirAll(AimemDir(real), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{link, third} {
		if err := os.Symlink(real, l); err != nil {
			t.Skipf("no symbolic links here: %v", err)
		}
	}
	resolved, err := filepath.EvalSymlinks(AimemDir(real))
	if err != nil {
		t.Fatal(err)
	}
	if !homeStateRoot(link, AimemDir(link)) || !homeStateRoot(link, resolved) || homeStateRoot(link, AimemDir(third)) {
		t.Fatal("the home's two spellings, and only they, are its own")
	}
}

// The check against real listeners on the home's socket.
func TestProbeHomeService(t *testing.T) {
	ctx := context.Background()
	home := serviceHome(t, "ok")
	if v := probeHomeService(ctx, home); v.state != serviceAbsent {
		t.Fatalf("no socket: %+v", v)
	}
	listen := func(h http.Handler) func() {
		ln, err := net.Listen("unix", AimemSocket(home))
		if err != nil {
			t.Fatal(err)
		}
		if h == nil {
			return func() { ln.Close() }
		}
		srv := &http.Server{Handler: h}
		go srv.Serve(ln)
		return func() { srv.Close() }
	}
	status := func(code int) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "http://aimem/elsewhere")
			w.WriteHeader(code)
		})
	}
	for _, tc := range []struct {
		name string
		h    http.Handler
		want string
	}{
		{"the home's", healthHandler(AimemDir(home), "v0.28.0"), ""},
		{"another root", healthHandler(t.TempDir(), "v0.28.0"), "another state root"},
		{"an error", status(500), "answers HTTP 500"},
		{"a redirect is not followed", status(302), "answers HTTP 302"},
		{"cut off", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "100")
			io.WriteString(w, "{")
		}), "does not answer"},
		{"closed without an answer", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
		}), "does not answer"},
		{"silent", nil, "does not answer"},
	} {
		end := listen(tc.h)
		v := probeHomeService(ctx, home)
		end()
		if tc.want == "" && v.state != serviceAnswering || tc.want != "" && (v.state != serviceUnusable || !strings.Contains(v.reason, tc.want)) {
			t.Errorf("%s: %+v, want %q", tc.name, v, tc.want)
		}
	}
}

func TestServiceBlocked(t *testing.T) {
	ctx := context.Background()
	home := serviceHome(t, "ok")
	self := selfPath(t)
	for v, want := range map[string]string{"v0.28.0": "", "dev": "", "v0.27.0": "the home's aimem is v0.27.0, and messages need 0.28.0",
		"v0.10.0": "the home's aimem is v0.10.0", "soon": "names no version", "-": "names no version", "fail": "failed: exit status 3"} {
		t.Setenv(fakeServiceVersionEnv, v)
		path, b := serviceBlocked(ctx, home, self)
		if (want == "") != (b.reason == "") || !strings.Contains(b.reason, want) || (path == "") != (want != "") || (want != "" && b.step == "") {
			t.Errorf("version %q: path %q, %+v, want %q", v, path, b, want)
		}
	}
	if _, b := serviceBlocked(ctx, home, filepath.Join(home, "no-aimem")); !strings.Contains(b.reason, "not found") {
		t.Errorf("no aimem: %+v", b)
	}
	pad := socketPathMax() - len(AimemSocket(home)) - 1
	for extra, blocked := range map[int]bool{0: false, 1: true} {
		h := filepath.Join(home, strings.Repeat("x", pad+extra))
		if _, b := serviceBlocked(ctx, h, self); blocked != strings.Contains(b.reason, "socket path is") {
			t.Errorf("a path %d over the limit: %+v", extra, b)
		}
	}
}

func TestServiceExpected(t *testing.T) {
	home := t.TempDir()
	if serviceExpected(home) {
		t.Error("a home without a record")
	}
	// The ensure of a later start got no answer: the binding aimem holds is
	// still there, and so is the key.
	if err := SaveHubNameRecord(home, HubNameRecord{At: time.Now(), Code: codeNoAnswer}); err != nil {
		t.Fatal(err)
	}
	if serviceExpected(home) {
		t.Error("a home that never had a name")
	}
	k := NameKeyFile(home, "w.crew")
	if err := os.MkdirAll(k, 0o700); err != nil {
		t.Fatal(err)
	}
	if serviceExpected(home) {
		t.Error("a directory is no key")
	}
	os.Remove(k)
	if err := os.WriteFile(k, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !serviceExpected(home) {
		t.Error("a home with a key from an earlier ensure")
	}
	bound := t.TempDir()
	bindHome(t, bound)
	if !serviceExpected(bound) {
		t.Error("a bound home")
	}
}

// The real process: it starts over a stale socket with the home's
// environment only, is started again when it dies, and is gone after Stop.
func TestHomeServiceProcess(t *testing.T) {
	home := serviceHome(t, "ok")
	// The account of a hub: the env file at the account's own home, and an
	// inherited variable.
	account := t.TempDir()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	free.Close()
	if err := os.MkdirAll(filepath.Join(account, ".config", "aimem"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(account, ".config", "aimem", "env"),
		[]byte("AIMEM_HTTP_LISTEN="+addr+"\nAIMEM_HTTP_TOKEN=file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", account)
	t.Setenv("USERPROFILE", account)
	t.Setenv("AIMEM_HTTP_TOKEN", "inherited-token")
	t.Setenv(SessionEnv, "inherited-session")
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: AimemSocket(home), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	stale.Close()

	log := &lockedBuffer{}
	s := newHomeService(home, selfPath(t), slog.New(slog.NewTextHandler(log, nil)))
	s.Start()
	answers := func() bool { return probeHomeService(context.Background(), home).state == serviceAnswering }
	waitFor(t, "the service's answer", answers)
	if c, err := net.Dial("tcp", addr); err == nil {
		c.Close()
		t.Error("the member's service opened the hub's address")
	}
	env, err := os.ReadFile(filepath.Join(AimemDir(home), "service-env"))
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range strings.Split(string(env), "\n") {
		if n, _, _ := strings.Cut(kv, "="); strings.HasPrefix(n, "AIMEM_") && n != StateDirEnv && n != SocketEnv {
			t.Errorf("the service got %s", n)
		}
	}
	waitFor(t, "the log of the answer", func() bool { return strings.Contains(log.String(), "service answers") })
	pid := servicePID(t, log.String())
	p, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Kill()
	waitFor(t, "the log of the death", func() bool { return strings.Contains(log.String(), "service ended: ") })
	waitFor(t, "the second service's answer", func() bool { return answers() && strings.Count(log.String(), "service answers") == 2 })
	s.Stop()
	s.Stop()
	s.Wait()
	if v := probeHomeService(context.Background(), home); v.state != serviceAbsent {
		t.Fatalf("after the stop: %+v", v)
	}
	for _, secret := range []string{"token", "inherited", addr} {
		if strings.Contains(log.String(), secret) {
			t.Errorf("the log holds %q:\n%s", secret, log.String())
		}
	}
}

func servicePID(t *testing.T, log string) int {
	t.Helper()
	pid, err := lastPID(log)
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// lastPID is the last pid that log names.
func lastPID(log string) (pid int, err error) {
	i := max(strings.LastIndex(log, " pid="), 0)
	if _, err := fmt.Sscanf(log[i:], " pid=%d", &pid); err != nil {
		return 0, fmt.Errorf("no pid in the log: %w\n%s", err, log)
	}
	return pid, nil
}

// A service that refuses to start: its last line is logged, cleaned.
func TestHomeServiceProcessRefuses(t *testing.T) {
	home := serviceHome(t, "exit")
	log := &lockedBuffer{}
	s := newHomeService(home, selfPath(t), slog.New(slog.NewTextHandler(log, nil)))
	s.Start()
	waitFor(t, "the log of the refusal", func() bool { return strings.Contains(log.String(), "service ended: exit status 1") })
	s.Stop()
	s.Wait()
	if l := log.String(); !strings.Contains(l, "last[0m line") || strings.Contains(l, `\x1b`) || strings.Contains(l, "first line") {
		t.Fatalf("the last line, cleaned:\n%s", l)
	}
}

// ServeHome runs the service while it serves, and leaves no process of it.
func TestServeHomeRunsTheService(t *testing.T) {
	s := setupStepsWith(t, crewOptions{role: "worker", steps: true, shortHome: true})
	home := s.cfg.Home
	writeAgentDoc(t, home, map[string]any{"wake": map[string]any{"mode": WakeTurns}})
	bindHome(t, home)
	t.Setenv(fakeServiceEnv, "slow") // to end: the launcher waits for it
	t.Setenv(fakeServiceVersionEnv, "v0.28.0")
	if r := homeServiceReport(context.Background(), home, s.cfg.AimemCommand); r.State != HomeServiceNotRunning {
		t.Errorf("before the start: %+v", r)
	}
	if err := s.e.Leave(context.Background()); err != nil {
		t.Fatal(err)
	}
	e := s.engine(t)
	sigs := make(chan os.Signal, 1)
	done := make(chan error, 1)
	go func() { done <- ServeHome(context.Background(), e, selfPath(t), sigs) }()
	report := func() HomeServiceReport { return homeServiceReport(context.Background(), home, s.cfg.AimemCommand) }
	waitFor(t, "the home's service", func() bool { return report().State == HomeServiceAnswering })
	sigs <- syscall.SIGTERM
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if r := report(); r.State != HomeServiceNotRunning {
		t.Errorf("after the stop: %+v", r)
	}
}

// logHook runs its function before a record is logged, in the goroutine
// that logs it.
type logHook struct {
	slog.Handler
	before func(msg string)
}

func (h logHook) Handle(ctx context.Context, r slog.Record) error {
	h.before(r.Message)
	return h.Handler.Handle(ctx, r)
}

// servingHome is an engine whose ServeHome runs the stand-in service.
func servingHome(t *testing.T, before func(s *stepEnv, msg string)) (*stepEnv, *Engine) {
	s := setupStepsWith(t, crewOptions{role: "worker", steps: true, shortHome: true})
	writeAgentDoc(t, s.cfg.Home, map[string]any{"wake": map[string]any{"mode": WakeTurns}})
	bindHome(t, s.cfg.Home)
	t.Setenv(fakeServiceEnv, "ok")
	t.Setenv(fakeServiceVersionEnv, "v0.28.0")
	if err := s.e.Leave(context.Background()); err != nil {
		t.Fatal(err)
	}
	e := s.engine(t)
	e.Log = slog.New(logHook{e.Log.Handler(), func(msg string) { before(s, msg) }})
	return s, e
}

// A stop that ends the launcher's service together with the launcher: the
// service is gone before the launcher says that it stops. That is no
// failure, and no other service starts.
func TestServeHomeStopEndsTheService(t *testing.T) {
	var started string
	s, e := servingHome(t, func(s *stepEnv, msg string) {
		if !strings.HasPrefix(msg, "stop requested") {
			return
		}
		// This runs in ServeHome's goroutine: a t.Fatal here would end it
		// before it returns, and the test would wait for it.
		os.Remove(started)
		pid, err := lastPID(s.logs.String())
		if err != nil {
			t.Error(err)
			return
		}
		p, err := os.FindProcess(pid)
		if err != nil {
			t.Error(err)
			return
		}
		_ = p.Kill()
		if !comesWithin(hangGuard, func() bool {
			return probeHomeService(context.Background(), s.cfg.Home).state == serviceAbsent
		}) {
			t.Error("timed out waiting for the service's end")
			return
		}
		// The time in which a wrong warning or start would come.
		time.Sleep(serviceEndHold + 500*time.Millisecond)
	})
	started = filepath.Join(AimemDir(s.cfg.Home), "service-env")
	sigs := make(chan os.Signal, 1)
	done := make(chan error, 1)
	go func() { done <- ServeHome(context.Background(), e, selfPath(t), sigs) }()
	waitFor(t, "the log of the service's answer", func() bool { return strings.Contains(s.logs.String(), "service answers") })
	sigs <- syscall.SIGTERM
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if l := s.logs.String(); strings.Contains(l, "aimem service ended") {
		t.Errorf("the stop is logged as a failure:\n%s", l)
	}
	if fileExists(started) {
		t.Error("a service was started after the stop")
	}
}

// The session ends while a start waits for `aimem version` and a turn runs:
// the start does not happen while the turn ends, nor after it.
func TestServeHomeSessionEndStartsNoService(t *testing.T) {
	var dir string
	var pending, turnEnded atomic.Bool
	s, e := servingHome(t, func(s *stepEnv, msg string) {
		switch {
		case strings.HasPrefix(msg, "the turn model "):
			// The probe is over: the client is now a turn that runs on.
			os.Setenv(fakeTurnEnv, filepath.Join(s.root, "turn.json"))
			os.Setenv(fakeTurnSleepEnv, (2 * hangGuard).String())
		case msg == "turn ended":
			turnEnded.Store(true)
			if err := os.WriteFile(filepath.Join(dir, "version-go"), nil, 0o600); err != nil {
				t.Error(err)
			}
			// Only a version check that still runs answers now. One that ran
			// into its bound was ended by it and never does.
			pending.Store(comesWithin(serviceVersionTimeout+time.Second, func() bool {
				return fileExists(filepath.Join(dir, "version-done"))
			}))
			// The time in which a wrong start would come.
			time.Sleep(time.Second)
		}
	})
	dir = AimemDir(s.cfg.Home)
	t.Setenv(fakeTurnEnv, "")
	t.Setenv(fakeTurnSleepEnv, "")
	t.Setenv(fakeServiceVersionEnv, "wait")
	if _, err := s.store.SendMessage(context.Background(), s.coord, "turn-1", store.NewMessage{SessionID: s.coordSess.ID,
		Generation: s.coordSess.Generation, To: s.agentID, Text: "a turn"}); err != nil {
		t.Fatal(err)
	}
	// The engine sleeps until the test has its turn; the refresh that then
	// follows fails, and the session is no longer held.
	due := make(chan struct{})
	e.Sleep = func(ctx context.Context, _ time.Duration) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-due:
			return nil
		}
	}
	done := make(chan error, 1)
	go func() { done <- ServeHome(context.Background(), e, selfPath(t), make(chan os.Signal)) }()
	waitFor(t, "a start that waits for the version", func() bool { return fileExists(filepath.Join(dir, "version-asked")) })
	waitFor(t, "the running turn", func() bool { return fileExists(filepath.Join(s.root, "turn.json")) })
	if err := os.WriteFile(filepath.Join(s.root, "fail-refresh"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	close(due)
	if err := <-done; err == nil {
		t.Fatal("the session's end is no error")
	}
	if !turnEnded.Load() {
		t.Fatalf("no turn ended with the session:\n%s", s.logs.String())
	}
	if fileExists(filepath.Join(dir, "service-env")) {
		t.Error("a service was started after the session's end")
	}
	if !pending.Load() && !t.Failed() {
		t.Skip("not tested: the version was asked for longer than its bound, so no start was pending")
	}
}

func TestHomeServiceReport(t *testing.T) {
	ctx := context.Background()
	home := serviceHome(t, "ok")
	self := selfPath(t)
	line := func() string {
		r := hubNameSection(ctx, home, self)
		return r.Lines[len(r.Lines)-1]
	}
	is := func(name, want string) {
		t.Helper()
		if got := line(); got != want {
			t.Errorf("%s:\n%s\nwant\n%s", name, got, want)
		}
	}
	writeAgentDoc(t, home, map[string]any{})
	is("a run home", "local aimem service: not expected: only `aicrew-agent serve` runs it, and this home is not in turns mode")
	writeAgentDoc(t, home, map[string]any{"wake": map[string]any{"mode": WakeTurns}})
	is("the member does not run", "local aimem service: not running: the member does not run, and its start brings the service")
	t.Setenv(fakeServiceVersionEnv, "v0.27.0")
	is("an old aimem", "local aimem service: not answering: the home's aimem is v0.27.0, and messages need 0.28.0 or later; upgrade aimem")
	t.Setenv(fakeServiceVersionEnv, "v0.28.0")
	if err := os.MkdirAll(filepath.Dir(StepSocket(home)), 0o700); err != nil {
		t.Fatal(err)
	}
	launcher, err := net.Listen("unix", StepSocket(home))
	if err != nil {
		t.Fatal(err)
	}
	defer launcher.Close()
	is("the launcher runs without it", "local aimem service: not answering: nothing listens on the home's aimem socket; "+
		"the member's launcher starts it again, and its log has the reason")
	ln, err := net.Listen("unix", AimemSocket(home))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: healthHandler(AimemDir(home), "v0.28.0")}
	go srv.Serve(ln)
	defer srv.Close()
	is("it answers", "local aimem service: answering (v0.28.0)")
	srv.Handler = healthHandler(home, "v0.28.0")
	is("another root", "local aimem service: not answering: the listener on the home's aimem socket serves another state root; "+stopListenerStep)
	os.Remove(hubNameRecordPath(home))
	is("no bound name", "local aimem service: not expected: this home has no bound hub name")
}
