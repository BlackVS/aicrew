package agent

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/store"
)

func waitsOf(n ...int) (d []time.Duration) {
	for _, s := range n {
		d = append(d, time.Duration(s)*time.Second)
	}
	return d
}

func refusalBody(code string) string {
	return fmt.Sprintf(`{"code":%q,"message":"m","next_action":"n"}`, code)
}

var errEnough = errors.New("the test has its waits")

// failingProof is an aimem that gives no proof while fails says so.
type failingProof struct {
	Aimem
	fails func() bool
}

func (p failingProof) Proof(ctx context.Context, service, hub, challenge string) (string, error) {
	if p.fails() {
		return "", errors.New("aimem identity prove failed: no hub")
	}
	return p.Aimem.Proof(ctx, service, hub, challenge)
}

// Every end of the entry step that is waited out, with its waits as numbers.
// The engine is the real one over HTTP; its clock is the test's.
func TestWaitsOutsideTheTeam(t *testing.T) {
	person := waitsOf(10, 20, 40, 80, 160, 300, 300, 300)
	itself := waitsOf(10, 20, 40, 60, 60, 60, 60, 60)
	type row struct {
		stub    entryStub
		noProof bool
		renewal bool          // aimem gives each ask its first proof and no second one
		jump    time.Duration // the clock is set by it during each wait
		want    []time.Duration
		sent    [2]int // the challenges and the entries asked for in all; zero: not looked at
	}
	rows := map[string]row{
		"a refusal of the challenge":         {stub: entryStub{challenge: always(403, refusalBody("identity_link_required"))}, want: person},
		"five challenges used up":            {stub: entryStub{entry: always(400, refusalBody("challenge_invalid"))}, want: itself, sent: [2]int{40, 40}},
		"no proof":                           {noProof: true, want: itself, sent: [2]int{8, 0}},
		"no fresh proof after a refused one": {stub: entryStub{entry: always(400, badProof)}, renewal: true, want: itself, sent: [2]int{8, 8}},
		"a host clock ten minutes ahead of aicrewd's": {stub: entryStub{challenge: func(s *entryStub, n int) (int, string) {
			return 200, fmt.Sprintf(`{"challenge_id":"c-%d","hub_id":"h","service_id":"s","expires_at":%q}`, n, s.now.Add(-5*time.Minute).Format(time.RFC3339))
		}, entry: always(403, refusalBody("role_forbidden"))}, want: itself, sent: [2]int{40, 40}},
		"the clock set back during each wait":    {stub: entryStub{entry: always(403, refusalBody("role_forbidden"))}, jump: -time.Hour, want: person},
		"the clock set forward during each wait": {stub: entryStub{entry: always(403, refusalBody("role_forbidden"))}, jump: 10 * time.Minute, want: person, sent: [2]int{8, 8}},
	}
	for _, code := range []string{"role_forbidden", "session_active", "coordinator_active", "identity_link_required",
		"identity_mismatch", "credential_inactive", "aimem_unconfigured", "proof_invalid", "invalid_request",
		"invalid_target", "idempotency_conflict", "a_code_of_a_later_release", "Not a code",
		"rate_limited"} { // not marked retryable, unlike aicrewd's own: final like any other
		rows["the entry refused with "+code] = row{stub: entryStub{entry: always(403, refusalBody(code))}, want: person}
	}
	for name, tc := range rows {
		t.Run(name, func(t *testing.T) {
			s := &tc.stub
			if s.entry == nil {
				s.entry = always(200, entered)
			}
			e := s.engine(t, t.TempDir())
			proofs := 0
			e.Aimem = failingProof{e.Aimem, func() bool {
				proofs++
				return tc.noProof || tc.renewal && proofs%2 == 0
			}}
			var waits []time.Duration
			e.Sleep = func(_ context.Context, d time.Duration) error {
				waits = append(waits, d)
				s.now = s.now.Add(d + tc.jump)
				if len(waits) == len(tc.want) {
					return errEnough
				}
				return nil
			}
			if err := e.startWaiting(context.Background()); !errors.Is(err, errEnough) {
				t.Fatalf("ended with %v after the waits %v", err, waits)
			}
			if !slices.Equal(waits, tc.want) {
				t.Fatalf("waits %v, want %v", waits, tc.want)
			}
			if sent := [2]int{s.challenges, len(s.keys)}; tc.sent != [2]int{} && sent != tc.sent {
				t.Fatalf("%d challenges and %d entries in 8 asks, want %v", sent[0], sent[1], tc.sent)
			}
		})
	}
}

// The wait stays at its bound for as long as the member is out: doubled
// without an end, it would overflow at the 31st ask and be no wait at all.
func TestTheWaitKeepsItsBound(t *testing.T) {
	for _, tc := range []struct {
		most time.Duration
		from int // the first ask, from 0, whose doubled wait is over the bound
	}{{300 * time.Second, 5}, {60 * time.Second, 3}} {
		for n := range 201 {
			if n == 200 {
				n = math.MaxInt
			}
			got := entryWait(n, tc.most)
			if got <= 0 || got > tc.most || (got == tc.most) != (n >= tc.from) {
				t.Fatalf("the wait after ask %d is %s, with the bound %s", n, got, tc.most)
			}
		}
	}
}

// What an ask repeats by itself never reaches the loop as a final refusal,
// however long it lasts: at the entry it ends with the fifth challenge, and
// the loop waits at most 60 seconds; at the challenge it does not end.
func TestWhatAnAskRepeatsIsNoRefusal(t *testing.T) {
	for name, answer := range map[string]struct {
		status int
		body   string
	}{
		"rate_limited":         {429, limited},
		"request_in_progress":  {503, inProgress},
		"identity_unavailable": {503, unavailable},
		"no answer":            {502, badGateway},
	} {
		run := func(t *testing.T, s *entryStub, enough func(loop []string, all int) bool) (loop []string) {
			e := s.engine(t, t.TempDir())
			var log bytes.Buffer
			e.Log = slog.New(slog.NewTextHandler(&log, nil))
			all := 0
			e.Sleep = func(_ context.Context, d time.Duration) error {
				all++
				s.now = s.now.Add(d)
				if d > time.Minute {
					t.Errorf("wait %d is %s", all, d)
				}
				loop = nil
				for _, line := range strings.Split(log.String(), "\n") {
					if _, wait, ok := strings.Cut(line, " wait="); ok && strings.Contains(line, "the launcher asks again") {
						loop = append(loop, wait)
					}
				}
				if enough(loop, all) {
					return errEnough
				}
				return nil
			}
			if err := e.startWaiting(context.Background()); !errors.Is(err, errEnough) {
				t.Fatalf("ended with %v", err)
			}
			return loop
		}
		t.Run(name+" at the entry", func(t *testing.T) {
			s := &entryStub{entry: always(answer.status, answer.body)}
			loop := run(t, s, func(loop []string, _ int) bool { return len(loop) == 7 })
			if want := []string{"10s", "20s", "40s", "1m0s", "1m0s", "1m0s", "1m0s"}; !slices.Equal(loop, want) {
				t.Fatalf("the loop's waits %v, want %v", loop, want)
			}
			if s.challenges != 35 {
				t.Fatalf("%d challenges in 7 asks, want 35", s.challenges)
			}
		})
		t.Run(name+" at the challenge", func(t *testing.T) {
			s := &entryStub{challenge: always(answer.status, answer.body), entry: always(200, entered)}
			if loop := run(t, s, func(_ []string, all int) bool { return all == 200 }); len(loop) > 0 {
				t.Fatalf("the loop waited %v", loop)
			}
		})
	}
}

// One count for both kinds of cause, and an ask's own waits are neither
// counted nor start the count again.
func TestWaitsOfMixedCauses(t *testing.T) {
	var proofless bool
	entries := []string{"role_forbidden", "role_forbidden", "role_forbidden", "role_forbidden", "role_forbidden", "role_forbidden",
		"limited", "502", "502", "502", "502", "role_forbidden"}
	s := &entryStub{entry: func(_ *entryStub, n int) (int, string) {
		switch code := entries[min(n, len(entries))-1]; code {
		case "limited":
			return 429, limited
		case "502":
			return 502, badGateway
		default:
			return 403, refusalBody(code)
		}
	}}
	e := s.engine(t, t.TempDir())
	e.Aimem = failingProof{e.Aimem, func() bool { return proofless }}
	var waits []time.Duration
	e.Sleep = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		s.now = s.now.Add(d)
		proofless = len(waits) == 6 // the seventh ask has no proof
		if len(waits) == 13 {
			return errEnough
		}
		return nil
	}
	if err := e.startWaiting(context.Background()); !errors.Is(err, errEnough) {
		t.Fatalf("ended with %v", err)
	}
	want := waitsOf(10, 20, 40, 80, 160, 300, // six refusals
		60,                 // no proof
		10, 20, 40, 60, 60, // the eighth ask's own waits
		300) // and its refusal
	if !slices.Equal(waits, want) {
		t.Fatalf("waits %v, want %v", waits, want)
	}
}

// waitingHome is a home whose ServeHome runs against a real aicrewd, and
// calls counts the runs of its client: the model probe is the only one before
// the turn loop. outside runs at each wait of the start with its number from
// 1; the waits of a launcher in session are real.
func waitingHome(t *testing.T, outside func(ctx context.Context, n int, d time.Duration) error) (s *stepEnv, e *Engine, calls func() int) {
	t.Helper()
	s, e = servingHome(t, func(*stepEnv, string) {})
	turns := filepath.Join(s.root, "turn.json")
	t.Setenv(fakeTurnEnv, turns)
	n := 0
	e.Sleep = func(ctx context.Context, d time.Duration) error {
		if e.SessionID() != "" {
			return sleepCtx(ctx, d)
		}
		n++
		return outside(ctx, n, d)
	}
	return s, e, func() int {
		b, _ := os.ReadFile(turns + ".calls")
		return bytes.Count(b, []byte("\n"))
	}
}

func (c *crewEnv) addMember(t *testing.T) {
	t.Helper()
	if m, err := c.store.RestoreMember(context.Background(), c.operator, "again", c.teamID, c.agentID); err != nil || m.AlreadyMember {
		t.Errorf("restore: %+v, %v", m, err)
	}
}

// asked is how many challenges aicrewd gave out: one for each ask.
func (c *crewEnv) asked(t *testing.T) string {
	t.Helper()
	return c.queryString(t, "SELECT count(*) FROM challenges")
}

func ends(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(hangGuard):
		t.Fatal("serve did not end")
		return nil
	}
}

// Criteria 1, 2 and 5: serve asks again in its own process after each cause,
// runs the model once, says the last answer in the home's report, and is in
// the team at the first ask after the cause has ended.
func TestServeWaitsUntilTheEntryIsTaken(t *testing.T) {
	expire := &Refusal{Status: 400, Code: "challenge_invalid"}
	for name, tc := range map[string]struct {
		cause, repair   func(t *testing.T, s *stepEnv, e *Engine)
		waits           []time.Duration
		status, outcome string
	}{
		"removed and restored": {
			cause:  func(t *testing.T, s *stepEnv, _ *Engine) { s.removeMember(t) },
			repair: func(t *testing.T, s *stepEnv, _ *Engine) { s.addMember(t) },
			waits:  waitsOf(10, 20, 40), status: JoinEntryRefused, outcome: contactRefused,
		},
		"no proof from aimem": {
			cause: func(_ *testing.T, _ *stepEnv, e *Engine) {
				e.Aimem = failingProof{e.Aimem, func() bool { return true }}
			},
			repair: func(_ *testing.T, _ *stepEnv, e *Engine) { e.Aimem = e.Aimem.(failingProof).Aimem },
			waits:  waitsOf(10, 20, 40, 60, 60), status: JoinEntryUnknown, outcome: contactLocal,
		},
		"five challenges used up": {
			cause: func(_ *testing.T, _ *stepEnv, e *Engine) {
				e.Crew = &refusedCrew{Crew: e.Crew.(*Crew), err: expire}
			},
			repair: func(_ *testing.T, _ *stepEnv, e *Engine) { e.Crew = e.Crew.(*refusedCrew).Crew },
			waits:  waitsOf(10, 20, 40, 60, 60), status: JoinEntryUnknown, outcome: contactRetrying,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var s *stepEnv
			var e *Engine
			var calls func() int
			var waits []time.Duration
			s, e, calls = waitingHome(t, func(_ context.Context, n int, d time.Duration) error {
				waits = append(waits, d)
				if got := calls(); got != 1 {
					t.Errorf("wait %d: the client was run %d times, want the one probe", n, got)
				}
				if r := entryReport(s.cfg.Home, testDoc(t, s.cfg.AgentID, s.cfg.TeamID), time.Now()); r.Status != tc.status || r.Outcome != tc.outcome {
					t.Errorf("wait %d: the report is %s/%s, want %s/%s", n, r.Status, r.Outcome, tc.status, tc.outcome)
				}
				if n == len(tc.waits) {
					tc.repair(t, s, e)
				}
				if n > len(tc.waits) {
					return errEnough
				}
				return nil
			})
			tc.cause(t, s, e)
			sigs, done := make(chan os.Signal, 1), make(chan error, 1)
			go func() { done <- ServeHome(context.Background(), e, selfPath(t), sigs) }()
			waitFor(t, "the turn loop, or serve's end", func() bool {
				return len(done) > 0 || strings.Contains(s.logs.String(), "the turn loop runs")
			})
			if !strings.Contains(s.logs.String(), "the turn loop runs") {
				t.Fatalf("serve ended: %v\n%s", ends(t, done), s.logs.String())
			}
			sigs <- syscall.SIGTERM
			if err := ends(t, done); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(waits, tc.waits) {
				t.Errorf("waits %v, want %v", waits, tc.waits)
			}
		})
	}
}

// refusedCrew answers every entry with err.
type refusedCrew struct {
	*Crew
	err error
}

func (r *refusedCrew) Challenge(context.Context, string, string) (Challenge, error) {
	return Challenge{ID: "c", HubID: "hub-test", ServiceID: "aicrew-test", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (r *refusedCrew) Enter(context.Context, string, string, string, string, string, string) (Entry, error) {
	return Entry{}, r.err
}

// stopAt is an aicrewd and an aimem at which a stop comes: during the nth
// request of a kind, which then runs until it is cancelled, or, answered,
// after its answer.
type stopAt struct {
	*Crew
	kind     string
	n        int
	answered bool
	sigs     chan<- os.Signal
	seen     map[string]int
	after    int // requests begun with a live context after the stop
	stopped  bool
}

func (s *stopAt) at(ctx context.Context, kind string) (context.Context, func()) {
	if s.stopped && ctx.Err() == nil {
		s.after++
	}
	s.seen[kind]++
	if kind != s.kind || s.seen[kind] != s.n {
		return ctx, func() {}
	}
	stop := func() {
		s.stopped = true
		s.sigs <- syscall.SIGTERM
		<-ctx.Done()
	}
	if s.answered {
		return ctx, stop
	}
	stop()
	return ctx, func() {}
}

func (s *stopAt) Challenge(ctx context.Context, key, agent string) (Challenge, error) {
	ctx, then := s.at(ctx, "challenge")
	defer then()
	return s.Crew.Challenge(ctx, key, agent)
}

func (s *stopAt) Enter(ctx context.Context, key, receipt, audience, challenge, team, session string) (Entry, error) {
	ctx, then := s.at(ctx, "entry")
	defer then()
	return s.Crew.Enter(ctx, key, receipt, audience, challenge, team, session)
}

type stopAtProof struct {
	Aimem
	s *stopAt
}

func (p stopAtProof) Proof(ctx context.Context, service, hub, challenge string) (string, error) {
	ctx, then := p.s.at(ctx, "proof")
	defer then()
	return p.Aimem.Proof(ctx, service, hub, challenge)
}

// Criterion 6: a stop during each request of the first and of a later ask,
// after its answer (between the ask and its wait), and during a wait ends
// serve with no error, which is exit 0, without another request or wait, and
// the home's last contact stays the last ask's.
func TestStopOutsideTheTeam(t *testing.T) {
	type row struct {
		kind     string
		n        int
		answered bool
		waits    int // the waits begun before the stop
	}
	rows := map[string]row{"during the first wait": {"wait", 1, false, 1}, "during the second wait": {"wait", 2, false, 2}}
	for _, kind := range []string{"challenge", "proof", "entry"} {
		rows["during the first "+kind] = row{kind, 1, false, 0}
		rows["during the second ask's "+kind] = row{kind, 2, false, 1}
		rows["after the first answer to the "+kind] = row{kind, 1, true, 0}
		rows["after the second answer to the "+kind] = row{kind, 2, true, 1}
	}
	for name, tc := range rows {
		t.Run(name, func(t *testing.T) {
			sigs := make(chan os.Signal, 1)
			stop := &stopAt{kind: tc.kind, n: tc.n, answered: tc.answered, sigs: sigs, seen: map[string]int{}}
			waits := 0
			s, e, calls := waitingHome(t, func(ctx context.Context, n int, d time.Duration) error {
				if ctx.Err() != nil { // a request cancelled by the stop: its retry does not wait
					return ctx.Err()
				}
				waits = n
				if ctx.Done() == nil {
					t.Error("no stop can end the wait")
					return errEnough
				}
				if tc.kind == "wait" && n == tc.n {
					stop.stopped = true
					sigs <- syscall.SIGTERM
					return sleepCtx(ctx, 2*hangGuard) // only the stop ends it in time
				}
				return ctx.Err()
			})
			s.removeMember(t)
			stop.Crew = e.Crew.(*Crew)
			e.Crew, e.Aimem = stop, stopAtProof{e.Aimem, stop}
			before, _, _ := loadContact(s.cfg.Home)
			done := make(chan error, 1)
			go func() { done <- ServeHome(context.Background(), e, selfPath(t), sigs) }()
			if err := ends(t, done); err != nil {
				t.Fatalf("serve after the stop: %v", err)
			}
			if stop.after != 0 || waits != tc.waits || calls() != 1 {
				t.Errorf("%d requests after the stop, %d waits (want %d), %d runs of the client", stop.after, waits, tc.waits, calls())
			}
			got, _, err := loadContact(s.cfg.Home)
			if err != nil {
				t.Fatal(err)
			}
			if tc.waits == 0 && got != before {
				t.Errorf("the stopped ask wrote %+v over %+v", got, before)
			}
			if tc.waits > 0 && (got.Outcome != contactRefused || got.Code != "role_forbidden") {
				t.Errorf("the last contact is %+v", got)
			}
			if l := s.logs.String(); strings.Contains(l, "level=ERROR") || strings.Count(l, "the launcher asks again") != tc.waits {
				t.Errorf("the stop is logged as an error, or a wait that did not come:\n%s", l)
			}
		})
	}
}

// A stop that comes with the wait's end: the wait reports its end and not the
// stop. Nothing more reaches aicrewd.
func TestStopAtTheEndOfAWait(t *testing.T) {
	sigs := make(chan os.Signal, 1)
	s, e, _ := waitingHome(t, func(ctx context.Context, n int, _ time.Duration) error {
		if n > 1 {
			return ctx.Err()
		}
		sigs <- syscall.SIGTERM
		<-ctx.Done()
		return nil
	})
	s.removeMember(t)
	before := s.asked(t)
	done := make(chan error, 1)
	go func() { done <- ServeHome(context.Background(), e, selfPath(t), sigs) }()
	if err := ends(t, done); err != nil {
		t.Fatal(err)
	}
	if got := atoi(t, s.asked(t)) - atoi(t, before); got != 1 {
		t.Fatalf("%d asks reached aicrewd, want the one before the wait", got)
	}
}

// heldLog holds the log line of a stop until release is closed.
type heldLog struct {
	slog.Handler
	held, release chan struct{}
}

func (h heldLog) Handle(ctx context.Context, r slog.Record) error {
	if strings.HasPrefix(r.Message, "stop requested") {
		close(h.held)
		<-h.release
	}
	return h.Handler.Handle(ctx, r)
}

// The wait ends by its timer while the stop's log line is being written: the
// ask that follows sends nothing. The line is held until that ask has ended,
// or until its challenge reached aicrewd.
func TestStopWhoseLogLineIsSlow(t *testing.T) {
	second, ended := make(chan struct{}), make(chan struct{})
	s := &entryStub{entry: always(403, refusalBody("role_forbidden")), challenge: func(s *entryStub, n int) (int, string) {
		if n == 2 {
			close(second)
		}
		return aChallenge(s, n)
	}}
	e := s.engine(t, t.TempDir())
	log := heldLog{slog.NewTextHandler(io.Discard, nil), make(chan struct{}), make(chan struct{})}
	sigs := make(chan os.Signal, 1)
	first := true
	e.Sleep = func(ctx context.Context, _ time.Duration) error {
		if !first {
			return cmp.Or(ctx.Err(), errEnough)
		}
		first = false
		sigs <- syscall.SIGTERM
		select { // the launcher has read the stop
		case <-log.held:
		case <-ctx.Done():
		}
		return nil // the timer's end, which does not look at the stop
	}
	go func() {
		select {
		case <-second:
			t.Error("a second challenge reached aicrewd after the launcher had read the stop")
		case <-ended:
		}
		close(log.release)
	}()
	stopped, err := start(context.Background(), slog.New(log), func(ctx context.Context) error {
		defer close(ended)
		return e.startWaiting(ctx)
	}, sigs)
	if !stopped || !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped %t: %v", stopped, err)
	}
}

func atoi(t *testing.T, s string) (n int) {
	t.Helper()
	if _, err := fmt.Sscan(s, &n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A stop while an entry that aicrewd took is being bound ends with the
// outcome of the leave, as a stop of a serving launcher does: a session that
// stays is an error, the home records it, and the next start resumes it.
func TestStopOnceTheEntryWasTaken(t *testing.T) {
	for name, tc := range map[string]struct {
		set             func(t *testing.T, s *stepEnv, e *Engine)
		check           func(err error) bool
		stays           bool
		outcome, status string
	}{
		"left": {func(*testing.T, *stepEnv, *Engine) {}, func(err error) bool { return err == nil }, false, contactLeft, JoinNotInSession},
		"kept for open work": {func(t *testing.T, s *stepEnv, _ *Engine) { s.seedOpenWork(t) }, func(err error) bool {
			var kept *WorkOutstanding
			return errors.As(err, &kept)
		}, true, contactRefused, ""},
		"the leave gets no answer": {func(_ *testing.T, _ *stepEnv, e *Engine) {
			e.Crew = &failingCrew{Crew: e.Crew.(*Crew), at: "leave", errs: slices.Repeat([]error{unreachable()}, leaveAttempts)}
		}, Retryable, true, contactRetrying, JoinEntryUnknown},
		"the leave is refused": {func(_ *testing.T, _ *stepEnv, e *Engine) {
			e.Crew = &failingCrew{Crew: e.Crew.(*Crew), at: "leave", errs: []error{&Refusal{Status: 403, Code: "credential_inactive"}}}
		}, func(err error) bool { return codeOf(err) == "credential_inactive" }, true, contactRefused, JoinEntryUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			s, e, _ := waitingHome(t, func(ctx context.Context, _ int, _ time.Duration) error { return ctx.Err() })
			e.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
			tc.set(t, s, e)
			reached := make(chan struct{}, 1)
			e.Aimem = statusGate{Aimem: e.Aimem, reached: reached}
			sigs, done := make(chan os.Signal, 1), make(chan error, 1)
			go func() { done <- ServeHome(context.Background(), e, selfPath(t), sigs) }()
			select {
			case <-reached:
			case <-time.After(hangGuard):
				t.Fatal("the start did not reach the binding")
			}
			sigs <- syscall.SIGTERM
			if err := ends(t, done); !tc.check(err) {
				t.Fatalf("serve ended with %v", err)
			}
			sess := s.sessionOf(t, e.SessionID())
			st, _, _ := LoadState(s.cfg.Home)
			if stays := sess.State == store.SessionActive; stays != tc.stays || (st.SessionID == sess.ID) != tc.stays {
				t.Fatalf("the session is %s and the home records %q", sess.State, st.SessionID)
			}
			r := entryReport(s.cfg.Home, testDoc(t, s.cfg.AgentID, s.cfg.TeamID), time.Now())
			if r.Outcome != tc.outcome || r.Request != askLeave || (tc.status != "" && r.Status != tc.status) {
				t.Fatalf("the report: %+v", r)
			}
			if tc.stays {
				s.resumes(t, sess.ID)
			}
		})
	}
}

// A stop that leaves a session at aicrewd although serve holds none and ends
// with no error: an entry whose answer the stop cut off, which the next entry
// replaces, and a session that the home records and the launcher did not get
// to resume, which the next start resumes.
func TestStopWithASessionAtAicrewd(t *testing.T) {
	t.Run("the entry's answer was cut off", func(t *testing.T) {
		s, e, _ := waitingHome(t, func(ctx context.Context, _ int, _ time.Duration) error { return ctx.Err() })
		sigs := make(chan os.Signal, 1)
		h := &lostAnswer{Crew: e.Crew.(*Crew), then: func(ctx context.Context) { sigs <- syscall.SIGTERM; <-ctx.Done() }}
		e.Crew = h
		done := make(chan error, 1)
		go func() { done <- ServeHome(context.Background(), e, selfPath(t), sigs) }()
		if err := ends(t, done); err != nil {
			t.Fatal(err)
		}
		if sess := s.sessionOf(t, h.lost); sess.State != store.SessionActive || sess.Confirmed {
			t.Fatalf("the cut-off session: %+v", sess)
		}
		s.entersAnew(t, h.lost)
	})
	t.Run("the recorded session was not resumed", func(t *testing.T) {
		s, e, _ := waitingHome(t, func(ctx context.Context, _ int, _ time.Duration) error { return ctx.Err() })
		one := s.crewEnv.engine(t)
		if err := one.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		sigs := make(chan os.Signal, 1)
		stop := &stopAt{Crew: e.Crew.(*Crew), kind: "entry", n: 1, sigs: sigs, seen: map[string]int{}}
		e.Crew = stop
		done := make(chan error, 1)
		go func() { done <- ServeHome(context.Background(), e, selfPath(t), sigs) }()
		if err := ends(t, done); err != nil {
			t.Fatal(err)
		}
		s.resumes(t, one.SessionID())
	})
}

// lostAnswer is an aicrewd whose first entry is taken and never answered.
type lostAnswer struct {
	*Crew
	lost string
	then func(ctx context.Context)
}

func (l *lostAnswer) Enter(ctx context.Context, key, receipt, audience, challenge, team, session string) (Entry, error) {
	entry, err := l.Crew.Enter(ctx, key, receipt, audience, challenge, team, session)
	if err != nil || l.lost != "" {
		return entry, err
	}
	l.lost = entry.Session.ID
	l.then(ctx)
	return Entry{}, unreachable()
}

// What is no answer to the entry ends serve at once, with its error and
// without a wait: a fault of the home before the step, and every failure once
// aicrewd took the entry.
func TestNoWaitOutsideTheEntryStep(t *testing.T) {
	block := func(t *testing.T, path string) { // a directory in the file's place
		if err := os.RemoveAll(path); err != nil {
			t.Error(err)
		}
		if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
			t.Error(err)
		}
	}
	for name, tc := range map[string]struct {
		set   func(t *testing.T, s *stepEnv, e *Engine)
		asked int
	}{
		"the record cannot be read": {func(t *testing.T, s *stepEnv, _ *Engine) { block(t, statePath(s.cfg.Home)) }, 0},
		"the record of an ended session cannot be removed": {func(t *testing.T, s *stepEnv, e *Engine) {
			one := s.crewEnv.engine(t)
			if err := one.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			s.end(t, one.SessionID())
			e.Crew = &hookedCrew{Crew: e.Crew.(*Crew), reading: map[string]func(){}}
			e.Aimem = proofThen{e.Aimem, func() { block(t, statePath(s.cfg.Home)) }}
		}, 2},
		"the taken entry cannot be recorded": {func(t *testing.T, s *stepEnv, e *Engine) {
			e.Crew = &hookedCrew{Crew: e.Crew.(*Crew), entered: func() { block(t, statePath(s.cfg.Home)) }, reading: map[string]func(){}}
		}, 1},
		"aicrewd refuses the taken entry's token": {func(t *testing.T, s *stepEnv, e *Engine) {
			other := s.copyHome(t)
			e.Crew = &hookedCrew{Crew: e.Crew.(*Crew), entered: func() { // it replaces the session
				if err := other.engine(t).Start(context.Background()); err != nil {
					t.Error(err)
				}
			}, reading: map[string]func(){}}
		}, 2},
		"aimem does not bind the session": {func(t *testing.T, s *stepEnv, _ *Engine) {
			if err := os.WriteFile(filepath.Join(s.root, "fail-open"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			s, e, _ := waitingHome(t, nil)
			e.Sleep = func(_ context.Context, d time.Duration) error { // also with a session held
				t.Errorf("a wait of %s", d)
				return errEnough
			}
			before := atoi(t, s.asked(t))
			tc.set(t, s, e)
			done := make(chan error, 1)
			go func() { done <- ServeHome(context.Background(), e, selfPath(t), make(chan os.Signal)) }()
			if err := ends(t, done); err == nil || errors.Is(err, errEnough) {
				t.Fatalf("serve ended with %v", err)
			}
			if got := atoi(t, s.asked(t)) - before; got != tc.asked {
				t.Errorf("%d challenges, want %d", got, tc.asked)
			}
		})
	}
}

// A resume refused for another cause than the session's end keeps the record:
// the next ask resumes the same session.
func TestWaitingLauncherResumesItsSession(t *testing.T) {
	c := setupCrew(t)
	one := c.engine(t)
	if err := one.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e := c.engine(t)
	e.Crew = &failingCrew{Crew: e.Crew.(*Crew), at: "entry", errs: []error{&Refusal{Status: 403, Code: "credential_inactive"}}}
	waits := 0
	e.Sleep = func(context.Context, time.Duration) error {
		if waits++; waits > 1 {
			return errEnough
		}
		return nil
	}
	if err := e.startWaiting(context.Background()); err != nil || e.SessionID() != one.SessionID() || waits != 1 {
		t.Fatalf("in session %q after %d waits, want %q: %v", e.SessionID(), waits, one.SessionID(), err)
	}
}

// A recorded session that has ended is entered anew in the same ask.
func TestAnEndedSessionIsNoWait(t *testing.T) {
	c := setupCrew(t)
	one := c.engine(t)
	if err := one.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.end(t, one.SessionID())
	e := c.engine(t)
	e.Sleep = func(_ context.Context, d time.Duration) error { t.Errorf("a wait of %s", d); return errEnough }
	if err := e.startWaiting(context.Background()); err != nil || e.SessionID() == "" || e.SessionID() == one.SessionID() {
		t.Fatalf("in session %q after %q ended: %v", e.SessionID(), one.SessionID(), err)
	}
}

// A stop during the model probe is read when the probe has ended. serve then
// ends with no error and holds no session, unless the probe says that the
// model is not served: that error comes first, and no entry is asked for.
func TestStopDuringTheProbe(t *testing.T) {
	for name, unserved := range map[string]bool{"the model may be served": false, "the model is not served": true} {
		t.Run(name, func(t *testing.T) {
			s, e, calls := waitingHome(t, func(ctx context.Context, _ int, _ time.Duration) error { return ctx.Err() })
			if unserved {
				streamf := filepath.Join(s.root, "stream")
				if err := os.WriteFile(streamf, []byte(stream(streamInit, streamNoModel, streamNoModelResult)), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv(fakeTurnStreamEnv, streamf)
				t.Setenv(fakeTurnExitEnv, "1")
			}
			asked := s.asked(t)
			sigs, done := make(chan os.Signal, 1), make(chan error, 1)
			sigs <- syscall.SIGTERM
			go func() { done <- ServeHome(context.Background(), e, selfPath(t), sigs) }()
			err := ends(t, done)
			if errors.Is(err, ErrModelUnavailable) != unserved || (err != nil) != unserved || calls() != 1 {
				t.Fatalf("serve: %v after %d runs of the client", err, calls())
			}
			if unserved && s.asked(t) != asked {
				t.Fatal("aicrewd was asked for an entry")
			}
			if _, ok, err := LoadState(s.cfg.Home); ok || err != nil {
				t.Fatalf("the home still records a session: %v", err)
			}
		})
	}
}

// Others beside a waiting launcher: another home of the agent, join's rerun
// in the same home, and a session that something else of the home entered.
func TestOthersBesideAWaitingLauncher(t *testing.T) {
	ctx := context.Background()
	t.Run("another home holds the session", func(t *testing.T) {
		c := setupCrew(t)
		one := c.engine(t)
		if err := one.Start(ctx); err != nil {
			t.Fatal(err)
		}
		other := c.copyHome(t)
		two := other.engine(t)
		waits := 0
		two.Sleep = func(context.Context, time.Duration) error {
			waits++
			other.says(t, JoinEntryRefused, contactRefused)
			if waits == 2 {
				c.end(t, one.SessionID())
			}
			return nil
		}
		if err := two.startWaiting(ctx); err != nil || waits != 2 {
			t.Fatalf("the second home after %d waits: %v", waits, err)
		}
		if sess := c.sessionOf(t, two.SessionID()); sess.State != store.SessionActive || !sess.Confirmed {
			t.Fatalf("its session: %+v", sess)
		}
	})
	t.Run("join's rerun", func(t *testing.T) {
		c := setupCrew(t)
		c.removeMember(t)
		e := c.engine(t)
		waits := 0
		e.Sleep = func(context.Context, time.Duration) error {
			waits++
			switch j := c.engine(t); waits {
			case 1: // refused like the launcher
				if _, err := enterConversation(ctx, c.cfg.Home, c.cfg.AimemHub, j, j.Crew.(SessionReader)); codeOf(err) != "role_forbidden" {
					t.Errorf("join's entry: %v", err)
				}
			case 2:
				c.says(t, JoinEntryRefused, contactRefused)
				c.addMember(t)
				conv, err := enterConversation(ctx, c.cfg.Home, c.cfg.AimemHub, j, j.Crew.(SessionReader))
				if err != nil {
					t.Errorf("join's entry: %v", err)
				} else if err := conv.Close(ctx); err != nil {
					t.Errorf("join's leave: %v", err)
				}
			}
			return nil
		}
		if err := e.startWaiting(ctx); err != nil || waits != 2 {
			t.Fatalf("the launcher after %d waits: %v", waits, err)
		}
		c.recorded(t, e.SessionID())
	})
	t.Run("a session of this home", func(t *testing.T) {
		c := setupCrew(t)
		c.removeMember(t)
		e, two := c.engine(t), c.engine(t)
		e.Sleep = func(context.Context, time.Duration) error {
			c.addMember(t)
			if err := two.Start(ctx); err != nil {
				t.Error(err)
			}
			return nil
		}
		if err := e.startWaiting(ctx); err != nil || e.SessionID() != two.SessionID() {
			t.Fatalf("in session %q, want %q: %v", e.SessionID(), two.SessionID(), err)
		}
	})
}

// The home's last contact follows each ask, also over a clock set back and
// forward again; one that cannot be written is logged once, and the waits do
// not depend on it.
func TestContactOfAWaitingLauncher(t *testing.T) {
	c := setupCrew(t)
	c.removeMember(t)
	var clock time.Duration
	e := ahead(c.engine(t), &clock)
	waits := 0
	e.Sleep = func(context.Context, time.Duration) error {
		waits++
		got, _, err := loadContact(c.cfg.Home)
		if off := e.Now().Sub(got.At); err != nil || got.Outcome != contactRefused || off < 0 || off > 30*time.Minute {
			t.Errorf("after ask %d the record is %+v, %s old: %v", waits, got, off, err)
		}
		clock = []time.Duration{-time.Hour, 0}[(waits-1)%2]
		if waits == 4 {
			return errEnough
		}
		return nil
	}
	if err := e.startWaiting(context.Background()); !errors.Is(err, errEnough) {
		t.Fatal(err)
	}

	defer swap(&contactCreate, func(string, string) (*os.File, error) { return nil, io.ErrClosedPipe })()
	defer swap(&contactPause, func() {})()
	c.logs = new(lockedBuffer)
	e = c.engine(t)
	var got []time.Duration
	e.Sleep = func(_ context.Context, d time.Duration) error {
		if got = append(got, d); len(got) == 3 {
			return errEnough
		}
		return nil
	}
	if err := e.startWaiting(context.Background()); !errors.Is(err, errEnough) || !slices.Equal(got, waitsOf(10, 20, 40)) {
		t.Fatalf("waits %v: %v", got, err)
	}
	if n := strings.Count(c.logs.String(), io.ErrClosedPipe.Error()); n != 1 {
		t.Fatalf("the failed record is logged %d times:\n%s", n, c.logs.String())
	}
}

// A launcher that was let in and whose session then ended is a new process
// with waits from the start.
func TestWaitsOfTheNextProcess(t *testing.T) {
	c := setupCrew(t)
	first := func() (d time.Duration) {
		e := c.engine(t)
		e.Sleep = func(_ context.Context, w time.Duration) error { d = w; return errEnough }
		if err := e.startWaiting(context.Background()); !errors.Is(err, errEnough) {
			t.Fatal(err)
		}
		return d
	}
	c.removeMember(t)
	e := c.engine(t)
	waits := 0
	e.Sleep = func(context.Context, time.Duration) error {
		if waits++; waits == 3 {
			c.addMember(t)
		}
		return nil
	}
	if err := e.startWaiting(context.Background()); err != nil || waits != 3 {
		t.Fatalf("after %d waits: %v", waits, err)
	}
	c.end(t, e.SessionID())
	if err := c.engine(t).Start(context.Background()); err != nil { // a session elsewhere keeps the next one out
		t.Fatal(err)
	}
	if err := os.Remove(statePath(c.cfg.Home)); err != nil {
		t.Fatal(err)
	}
	if d := first(); d != 10*time.Second {
		t.Fatalf("the next process waits %s first", d)
	}
}

// `run` waits for nobody: a person started it, and its first refusal ends it.
func TestRunEndsAtARefusal(t *testing.T) {
	c := setupCrew(t)
	c.removeMember(t)
	e := c.engine(t)
	e.Sleep = func(_ context.Context, d time.Duration) error { t.Errorf("a wait of %s", d); return errEnough }
	_, err := RunClient(context.Background(), e, Client{Path: selfPath(t), Args: []string{"probe-client", t.TempDir()}},
		Stdio{Out: io.Discard, Err: io.Discard}, make(chan os.Signal))
	if codeOf(err) != "role_forbidden" {
		t.Fatalf("run ended with %v", err)
	}
}

// sleepCtx, the launcher's wait, ends at a stop and not at its time.
func TestTheWaitEndsAtAStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var ended atomic.Bool
	go func() { defer ended.Store(true); _ = sleepCtx(ctx, 2*hangGuard) }()
	cancel()
	waitFor(t, "the wait's end", ended.Load)
}
