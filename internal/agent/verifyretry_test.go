package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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

// verifyAimem answers each verification with the next of texts, aimem's
// stderr, or with success for "" and past their end; it notes when each
// try began and which handle it was given.
type verifyAimem struct {
	stubAimem
	clock   *fakeClock
	start   time.Time
	cost    time.Duration // how long each try takes
	texts   []string
	always  string // every try's answer, instead of texts
	raw     error  // every try's error, not from an exit of aimem
	at      []time.Duration
	handles []string
}

func (a *verifyAimem) Refresh(_ context.Context, _, handle string) error {
	a.at = append(a.at, a.clock.now().Sub(a.start))
	a.handles = append(a.handles, handle)
	a.clock.advance(a.cost)
	text := a.always
	if text == "" && len(a.texts) > 0 {
		text, a.texts = a.texts[0], a.texts[1:]
	}
	switch {
	case a.raw != nil:
		return a.raw
	case text == "":
		return nil
	}
	return verifyFailure(&aimemFailure{command: "team-session refresh", msg: text, stderr: text + "\n"})
}

// verifying is an engine in a session whose old handle lives for left, on a
// clock that only its sleeps and its aimem move.
func verifying(t *testing.T, left time.Duration, a *verifyAimem) (*Engine, *stubCrew, *bytes.Buffer) {
	t.Helper()
	crew, logs := &stubCrew{}, new(bytes.Buffer)
	e := stubEngine(t, crew, &stubAimem{})
	e.Aimem, e.Log = a, slog.New(slog.NewTextHandler(logs, nil))
	a.clock = newFakeClock()
	a.start = a.clock.now()
	e.Now = a.clock.now
	e.Sleep = func(ctx context.Context, d time.Duration) error {
		a.clock.advance(d)
		return ctx.Err()
	}
	e.session = Session{ID: "sess"}
	e.handleEnd = a.start.Add(left)
	return e, crew, logs
}

func seconds(at []time.Duration) string {
	var out []string
	for _, d := range at {
		out = append(out, fmt.Sprint(d.Seconds()))
	}
	return strings.Join(out, " ")
}

// aimem's texts as aimem v0.33.0 prints them.
var (
	hubAwayLines = map[string]string{
		"row 1, unreachable": `aimem: the handle was not verified: hub unreachable: Get "https://hub.test/v1/access/identity": EOF`,
		"row 1, no answer in time": `aimem: the handle was not verified: hub unreachable: Get "https://hub.test/v1/access/identity": ` +
			`context deadline exceeded`,
		"row 2, context_unavailable": "aimem: the handle was not verified: context_unavailable: The team context could not be " +
			"verified with aicrew. Next: Retry later; nothing was authorized or applied. (correlation c)",
		"row 2, identity_unavailable": "aimem: the handle was not verified: identity_unavailable: Identity storage is unavailable.",
		"row 3, 502":                  "aimem: the handle was not verified: the hub answered 502 to the context report",
		"row 3, 503":                  "aimem: the handle was not verified: the hub answered 503 to the context report",
		"row 3, 504":                  "aimem: the handle was not verified: the hub answered 504 to the context report",
	}
	finalLines = map[string]string{
		"row 4, context_stale":      "aimem: the handle was not verified: context_stale: The team session is no longer current.",
		"row 4, identity_mismatch":  "aimem: the handle was not verified: identity_mismatch: The team session belongs to another identity.",
		"row 4, role_forbidden":     "aimem: the handle was not verified: role_forbidden: The verified team role cannot perform this operation.",
		"row 4, invalid_credential": "aimem: the handle was not verified: invalid_credential: The individual credential is missing.",
		"row 4, rate_limited":       "aimem: the handle was not verified: rate_limited: Too many requests were made with this credential.",
		"row 4, a refusal that quotes an outage": "aimem: the handle was not verified: context_stale: no longer current. " +
			"Next: hub unreachable: context_unavailable: ",
		"row 6, another status":    "aimem: the handle was not verified: the hub answered 500 to the context report",
		"row 6, a cut-off answer":  "aimem: the handle was not verified: unexpected EOF",
		"row 6, another session":   "aimem: the hub reports this handle for another service, team or session; nothing was written",
		"row 6, not open here":     "aimem: team session sess is not open here: no such file",
		"row 6, no text":           " ",
		"row 6, the words alone":   "hub unreachable: connection refused",
		"row 6, a changed wording": "aimem: the handle was not verified: the hub is unreachable: connection refused",
	}
)

// Rows 1 to 3 before the bound: the same new handle is verified again every
// 10 seconds, each failed try is one INFO line, and the refresh succeeds.
func TestVerifyRetriesWhileTheHubIsAway(t *testing.T) {
	for name, line := range hubAwayLines {
		t.Run(name, func(t *testing.T) {
			a := &verifyAimem{texts: []string{line, line}}
			e, crew, logs := verifying(t, 5*time.Minute, a)
			if err := e.refresh(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := seconds(a.at); got != "0 10 20" {
				t.Errorf("tries at %s s", got)
			}
			if len(crew.refreshKeys) != 1 || slices.ContainsFunc(a.handles, func(h string) bool { return h != "acs1_new" }) {
				t.Errorf("%d handles asked for, verified %q", len(crew.refreshKeys), a.handles)
			}
			if n := strings.Count(logs.String(), `level=INFO msg="the hub could not verify the new handle"`); n != 2 {
				t.Errorf("%d lines for 2 failed tries:\n%s", n, logs)
			}
			if strings.Contains(logs.String(), "level=ERROR") || strings.Contains(logs.String(), "level=WARN") {
				t.Errorf("a refresh that succeeded warned:\n%s", logs)
			}
			if !e.handleEnd.After(a.start.Add(6 * time.Minute)) {
				t.Error("the new handle's end was not taken")
			}
		})
	}
}

// Rows 1 to 3 at the bound: no try starts once the old handle has ended.
func TestVerifyStopsWhenTheOldHandleEnds(t *testing.T) {
	for name, line := range hubAwayLines {
		t.Run(name, func(t *testing.T) {
			a := &verifyAimem{always: line}
			e, crew, _ := verifying(t, 5*time.Minute, a)
			err := e.refresh(context.Background())
			if err == nil || !strings.Contains(err.Error(), "before the old one ended (tries: 6)") || !strings.Contains(err.Error(), line) {
				t.Errorf("the end: %v", err)
			}
			if got := seconds(a.at); got != "0 10 20 30 40 50" {
				t.Errorf("tries at %s s", got)
			}
			if len(crew.refreshKeys) != 1 {
				t.Errorf("%d handles asked for", len(crew.refreshKeys))
			}
		})
	}
	line := hubAwayLines["row 1, unreachable"]
	for _, c := range []struct {
		name  string
		left  time.Duration
		cost  time.Duration
		tries string
	}{
		{"the old handle's own expiry comes first", 25 * time.Second, 0, "0 10 20"},
		{"each try takes aimem's 30 seconds", 5 * time.Minute, 30 * time.Second, "0 40"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := &verifyAimem{always: line, cost: c.cost}
			e, _, _ := verifying(t, c.left, a)
			if err := e.refresh(context.Background()); err == nil {
				t.Error("no error")
			}
			if got := seconds(a.at); got != c.tries {
				t.Errorf("tries at %s s, want %s", got, c.tries)
			}
		})
	}
	t.Run("a sleep that lasts past the bound", func(t *testing.T) {
		a := &verifyAimem{always: line}
		e, _, _ := verifying(t, 5*time.Minute, a)
		e.Sleep = func(context.Context, time.Duration) error { a.clock.advance(2 * time.Minute); return nil }
		if err := e.refresh(context.Background()); err == nil || len(a.at) != 1 {
			t.Errorf("%d tries, %v", len(a.at), err)
		}
	})
}

// Rows 4 and 6: one try, before the bound and after it.
func TestVerifyFinalAnswersAreNotRetried(t *testing.T) {
	check := func(t *testing.T, a *verifyAimem, before time.Duration) {
		t.Helper()
		e, crew, logs := verifying(t, 5*time.Minute, a)
		if before > 0 {
			crew.refreshErrs = []error{unreachable()}
			e.Sleep = func(context.Context, time.Duration) error { a.clock.advance(before); return nil }
		}
		err := e.refresh(context.Background())
		var away *HubAwayError
		if err == nil || errors.As(err, &away) || len(a.at) != 1 {
			t.Errorf("%d tries, %v", len(a.at), err)
		}
		if strings.Contains(logs.String(), "could not verify") {
			t.Errorf("logged as an outage:\n%s", logs)
		}
	}
	for name, line := range finalLines {
		t.Run(name, func(t *testing.T) { check(t, &verifyAimem{always: line}, 0) })
		t.Run(name+", past the bound", func(t *testing.T) { check(t, &verifyAimem{always: line}, 2*time.Minute) })
	}
	t.Run("row 6, aimem cannot be run", func(t *testing.T) {
		_, err := ExecAimem{Command: filepath.Join(t.TempDir(), "none")}.run(context.Background(), "", "team-session", "refresh")
		if err == nil {
			t.Fatal("a missing aimem ran")
		}
		check(t, &verifyAimem{raw: verifyFailure(err)}, 0)
	})
}

// Row 5: a late answer is a success, also from a try that began before the
// bound and ended after it.
func TestVerifyLateSuccessCounts(t *testing.T) {
	line := hubAwayLines["row 1, unreachable"]
	for _, c := range []struct {
		name  string
		texts []string
		tries string
		ends  time.Duration
	}{
		{"the first try", nil, "0", 29 * time.Second},
		{"a try that ends after the bound", []string{line}, "0 39", 68 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := &verifyAimem{texts: c.texts, cost: 29 * time.Second}
			e, _, _ := verifying(t, 5*time.Minute, a)
			if err := e.refresh(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := seconds(a.at); got != c.tries || a.clock.now().Sub(a.start) != c.ends {
				t.Errorf("tries at %s s, done after %v", got, a.clock.now().Sub(a.start))
			}
		})
	}
}

// aicrewd's lost replies use the old handle's time: the bound counts from
// the first request. The first verification is made all the same.
func TestVerifyBoundCountsFromTheFirstRequest(t *testing.T) {
	line := hubAwayLines["row 1, unreachable"]
	for _, c := range []struct {
		lost  int
		text  string
		tries string
		ok    bool
	}{
		{1, line, "10 20 30 40 50", false},
		{3, line, "70", false},
		{3, "", "70", true},
	} {
		t.Run(fmt.Sprintf("%d lost, then %q", c.lost, c.text), func(t *testing.T) {
			a := &verifyAimem{always: c.text}
			e, crew, _ := verifying(t, 5*time.Minute, a)
			for range c.lost {
				crew.refreshErrs = append(crew.refreshErrs, unreachable())
			}
			if err := e.refresh(context.Background()); (err == nil) != c.ok {
				t.Error(err)
			}
			if got := seconds(a.at); got != c.tries {
				t.Errorf("tries at %s s, want %s", got, c.tries)
			}
		})
	}
}

// A stop between two tries leaves the session.
func TestVerifyStopBetweenTriesLeaves(t *testing.T) {
	a := &verifyAimem{always: hubAwayLines["row 1, unreachable"]}
	e, crew, _ := verifying(t, 5*time.Minute, a)
	ctx, stop := context.WithCancel(context.Background())
	e.Sleep = func(ctx context.Context, d time.Duration) error {
		if len(a.at) > 0 {
			stop()
		}
		a.clock.advance(d)
		return ctx.Err()
	}
	e.handleAt, e.tokenEnds = a.start, a.start.Add(8*time.Hour)
	if err := e.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if len(a.at) != 1 || len(crew.leaveKeys) != 1 {
		t.Errorf("%d tries, %d leaves", len(a.at), len(crew.leaveKeys))
	}
}

// outage is a served member with a running turn whose next refresh meets an
// absent hub. The hub returns when the engine waits after its failed try
// number back, or never for 0. The engine's own waits pass at once.
func outage(t *testing.T, back int) (s *stepEnv, e *Engine, sigs chan os.Signal, done chan error, refreshed chan struct{}) {
	t.Helper()
	turnLog := ""
	s, e = servingHome(t, func(_ *stepEnv, msg string) {
		if strings.HasPrefix(msg, "the turn model ") {
			// The probe is over: the client is now a turn that runs on.
			os.Setenv(fakeTurnEnv, turnLog)
			os.Setenv(fakeTurnSleepEnv, (2 * hangGuard).String())
		}
	})
	turnLog = filepath.Join(s.root, "turn.json")
	t.Setenv(fakeTurnEnv, "")
	t.Setenv(fakeTurnSleepEnv, "")
	if _, err := s.store.SendMessage(context.Background(), s.coord, "turn-1", store.NewMessage{SessionID: s.coordSess.ID,
		Generation: s.coordSess.Generation, To: s.agentID, Text: "a turn"}); err != nil {
		t.Fatal(err)
	}
	clock, due := newFakeClock(), make(chan struct{})
	refreshed = make(chan struct{})
	away := filepath.Join(s.root, "fail-refresh")
	var waits, fails atomic.Int32
	e.Now = clock.now
	e.Sleep = func(ctx context.Context, d time.Duration) error {
		switch {
		case waits.Add(1) == 1:
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-due:
			}
		case d == verifyPause:
			if int(fails.Add(1)) == back {
				if err := os.Remove(away); err != nil {
					t.Error(err)
				}
			}
		default: // the wait for the next refresh: this one succeeded
			close(refreshed)
			<-ctx.Done()
			return ctx.Err()
		}
		clock.advance(d)
		return ctx.Err()
	}
	sigs, done = make(chan os.Signal, 1), make(chan error, 1)
	go func() { done <- ServeHome(context.Background(), e, selfPath(t), sigs) }()
	waitFor(t, "the running turn", func() bool { return fileExists(turnLog) })
	if err := os.WriteFile(away, []byte(hubAwayLines["row 1, unreachable"]), 0o600); err != nil {
		t.Fatal(err)
	}
	close(due)
	return s, e, sigs, done, refreshed
}

// A turn survives a hub that is away for two tries of the refresh.
func TestServeHomeTurnSurvivesAShortOutage(t *testing.T) {
	s, e, sigs, done, refreshed := outage(t, 2)
	select {
	case <-refreshed:
	case err := <-done:
		t.Fatalf("the launcher ended: %v\n%s", err, s.logs.String())
	case <-time.After(hangGuard):
		t.Fatal("the refresh neither succeeded nor ended")
	}
	logs := s.logs.String()
	if strings.Contains(logs, "turn ended") || strings.Contains(logs, "level=ERROR") ||
		strings.Count(logs, `msg="the hub could not verify the new handle"`) != 2 {
		t.Errorf("the outage:\n%s", logs)
	}
	got, err := s.store.Introspect(context.Background(), s.fileHandle(t, e.SessionID()), "hub-test", "aicrew-test")
	if err != nil || !got.Active || got.Generation != 1 {
		t.Errorf("aimem's handle after the outage: %+v, %v", got, err)
	}
	sigs <- syscall.SIGTERM
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// An outage longer than the old handle's life ends the turn and serve once,
// and the next start resumes the session.
func TestServeHomeLongOutageEndsAndResumes(t *testing.T) {
	s, e, _, done, _ := outage(t, 0)
	err := <-done
	if err == nil || !strings.Contains(err.Error(), "before the old one ended (tries: 6)") {
		t.Errorf("the end: %v", err)
	}
	logs := s.logs.String()
	if strings.Count(logs, "the team session is no longer held") != 1 || strings.Count(logs, "turn ended") != 1 ||
		strings.Count(logs, `msg="the hub could not verify the new handle"`) != 6 {
		t.Errorf("the outage:\n%s", logs)
	}
	raw, err := os.ReadFile(filepath.Join(s.cfg.Home, filepath.FromSlash(TurnLogFile)))
	var rec TurnRecord
	if err != nil || json.Unmarshal(raw, &rec) != nil || rec.Outcome != TurnStopped {
		t.Errorf("the turn's record: %s, %v", raw, err)
	}
	if err := os.Remove(filepath.Join(s.root, "fail-refresh")); err != nil {
		t.Fatal(err)
	}
	again := s.engine(t)
	if err := again.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if again.SessionID() != e.SessionID() || again.session.Generation != "2" {
		t.Errorf("after the restart: session %s generation %s, was %s", again.SessionID(), again.session.Generation, e.SessionID())
	}
}
