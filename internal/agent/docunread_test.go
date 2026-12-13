package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/automation"
	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/store"
)

// The ways a joined home's agent.json is not read (01a2574d-4a39): a
// document that is not JSON, a directory in its place, and, inside the
// running service, a document that is absent.
var unreadableDocs = []struct {
	name string
	make func(t *testing.T, home string)
}{
	{"not JSON", func(t *testing.T, home string) {
		if err := os.WriteFile(agentJSONPath(home), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}},
	{"a directory", func(t *testing.T, home string) {
		os.Remove(agentJSONPath(home))
		if err := os.Mkdir(agentJSONPath(home), 0o700); err != nil {
			t.Fatal(err)
		}
	}},
	{"absent", func(t *testing.T, home string) {
		if err := os.Remove(agentJSONPath(home)); err != nil {
			t.Fatal(err)
		}
	}},
}

// restoreDoc puts raw back as the home's agent.json, whatever stands there.
func restoreDoc(t *testing.T, home string, raw []byte) {
	t.Helper()
	os.RemoveAll(agentJSONPath(home))
	if err := os.WriteFile(agentJSONPath(home), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func logTo(buf *lockedBuffer) *slog.Logger { return slog.New(slog.NewTextHandler(buf, nil)) }

// Row 1: a tick whose turn limits cannot be read starts no turn and sets no
// hold, and says so once for the stretch; the next readable tick runs the
// turn and says the limits are read again.
func TestTickWithUnreadableLimits(t *testing.T) {
	for _, c := range unreadableDocs {
		e := newLoopEnv(t)
		logs := new(lockedBuffer)
		e.loop.Log = logTo(logs)
		raw, _ := os.ReadFile(agentJSONPath(e.home))
		e.host.pending = []PendingMessage{msg("m1", "lifecycle")}
		c.make(t, e.home)
		for range 3 {
			e.tick(t)
			e.clock = e.clock.Add(time.Minute)
		}
		if len(e.specs) != 0 || len(e.host.holds) != 0 {
			t.Errorf("%s: %d turns, holds %v", c.name, len(e.specs), e.host.holds)
		}
		if n := strings.Count(logs.String(), "the turn limits could not be read"); n != 1 {
			t.Errorf("%s: the notice was said %d times over three ticks\n%s", c.name, n, logs.String())
		}
		restoreDoc(t, e.home, raw)
		e.tick(t)
		if len(e.specs) != 1 || strings.Count(logs.String(), "the turn limits are read again") != 1 {
			t.Errorf("%s: after the document is back: %d turns\n%s", c.name, len(e.specs), logs.String())
		}
	}
}

// Criterion 3: while agent.json is replaced again and again, as check and
// join replace it beside a running service, no read of the turn limits
// returns the defaults, and none is refused.
func TestTurnLimitsReadDuringReplaces(t *testing.T) {
	home := t.TempDir()
	writeAgentDoc(t, home, map[string]any{"turns": map[string]any{"turn_budget_usd": 1.5}})
	doc, _, err := readAgentDoc(home)
	if err != nil {
		t.Fatal(err)
	}
	// The writer starts its next replace only once a read has started
	// after the last one ended: a read's retries meet at most one replace,
	// as with check and join, which replace rarely. Released when a read
	// starts, not when it ends, the replace can still meet the read.
	started := make(chan struct{}, 1)
	done := make(chan struct{})
	var writes atomic.Int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			if doc.write(home) == nil {
				writes.Add(1)
			}
			select {
			case <-started: // a read that started before the replace ended
			default:
			}
			select {
			case <-started:
			case <-done:
				return
			}
		}
	}()
	stopWriter := func() {
		close(done)
		wg.Wait()
	}
	// The reads go on until overlapped of them saw a replace end while they
	// ran, counted by the test itself, so a runner that schedules the
	// writer slowly only makes the test longer.
	const overlapped = 100
	reads, during, defaults, refused, missing := 0, 0, 0, 0, 0
	deadline := time.Now().Add(hangGuard)
	for during < overlapped {
		if time.Now().After(deadline) {
			stopWriter()
			t.Fatalf("%d reads saw only %d replaces end while they ran", reads, during)
		}
		before := writes.Load()
		select {
		case started <- struct{}{}:
		default:
		}
		l, err := ReadTurnLimits(home)
		reads++
		if writes.Load() != before {
			during++
		}
		switch {
		case errors.Is(err, errAgentDocMissing):
			missing++
		case err != nil:
			refused++
			t.Logf("refused: %v", err)
		case l.TurnBudgetUSD != 1.5:
			defaults++
		}
	}
	stopWriter()
	// A moment of the replace that shows no file is an error the service
	// skips a tick on (row 1), never the defaults.
	t.Logf("%d reads, %d of them during a replace, of %d replaces: %d absent for a moment", reads, during, writes.Load(), missing)
	if defaults != 0 || refused != 0 {
		t.Fatalf("%d reads during %d replaces: %d returned the defaults, %d were refused", reads, writes.Load(), defaults, refused)
	}
}

// The common base: a refused open is read again until it opens, within the
// bound; one that stays refused ends at the bound as an error; any other
// error is not read again.
func TestAgentDocOpenRetry(t *testing.T) {
	home := t.TempDir()
	writeAgentDoc(t, home, map[string]any{"label": "x"})
	inUse := errors.New("in use")
	// A fake clock: each pause moves it by step, and each open records
	// the time it started.
	t0 := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	var now time.Time
	var openedAt []time.Duration
	swap := func(refusals int, step time.Duration) {
		now, openedAt = t0, nil
		oldOpen, oldUse, oldNow, oldSleep := openAgent, agentDocInUse, agentDocNow, agentDocSleep
		openAgent = func(p string) (*os.File, error) {
			openedAt = append(openedAt, now.Sub(t0))
			if refusals < 0 || len(openedAt) <= refusals {
				return nil, inUse
			}
			return os.Open(p)
		}
		agentDocInUse = func(err error) bool { return errors.Is(err, inUse) }
		agentDocNow = func() time.Time { return now }
		// The pause asked for is the reader's own; the late row moves the
		// clock further than that, never the pause (task 01a257a7, 6).
		agentDocSleep = func(d time.Duration) {
			if d != agentDocPause {
				t.Errorf("the retry paused %s, not %s", d, agentDocPause)
			}
			now = now.Add(step)
		}
		t.Cleanup(func() { openAgent, agentDocInUse, agentDocNow, agentDocSleep = oldOpen, oldUse, oldNow, oldSleep })
	}
	swap(3, agentDocPause)
	if l, err := HomeLabel(home); err != nil || l != "x" || len(openedAt) != 4 {
		t.Fatalf("three refusals: %q %v after opens at %v", l, err, openedAt)
	}
	// A refusal that stays: an open every pause from 0 to the last before
	// the bound, then the refusal is the answer, at the bound exactly.
	swap(-1, agentDocPause)
	_, _, err := readAgentDoc(home)
	want := int(agentDocBound / agentDocPause)
	if !errors.Is(err, inUse) || len(openedAt) != want || openedAt[want-1] != agentDocBound-agentDocPause || now.Sub(t0) != agentDocBound {
		t.Fatalf("a refusal that stays: %v, opens at %v, ended at %s", err, openedAt, now.Sub(t0))
	}
	// A pause that ends past the bound starts no further open.
	swap(-1, agentDocBound+agentDocPause)
	if _, _, err := readAgentDoc(home); !errors.Is(err, inUse) || len(openedAt) != 1 {
		t.Fatalf("a late pause: %v, opens at %v", err, openedAt)
	}
	swap(-1, agentDocPause)
	agentDocInUse = func(error) bool { return false }
	if _, _, err := readAgentDoc(home); !errors.Is(err, inUse) || len(openedAt) != 1 {
		t.Fatalf("another error: %v, opens at %v", err, openedAt)
	}
}

// Row 3: the budget an automation reads fails with the read's error, never
// the default budget.
func TestHostAttemptWithUnreadableLimits(t *testing.T) {
	a := setupAutomation(t)
	ctx := context.Background()
	got, err := a.srv.hostAttempt(ctx, &liveRun{attempt: a.id})
	if err != nil || got.ID != a.id {
		t.Fatalf("readable: %+v %v", got, err)
	}
	unreadableDocs[0].make(t, a.cfg.Home)
	if got, err := a.srv.hostAttempt(ctx, &liveRun{attempt: a.id}); err == nil || !strings.Contains(err.Error(), "the attempt's budget") {
		t.Fatalf("unreadable: %+v %v", got, err)
	}
}

// Row 4: a delivery check whose home document cannot be read is not a read
// of the check: no verdict, no count, read again on a later tick.
func TestDeliveryWithUnreadableDocument(t *testing.T) {
	for _, c := range unreadableDocs {
		e := deliveryEnv(t)
		logs := new(lockedBuffer)
		e.loop.Log = logTo(logs)
		raw, _ := os.ReadFile(agentJSONPath(e.home))
		c.make(t, e.home)
		e.tick(t)
		if d := readTurnState(e.home).Deliveries[testAttempt]; d != nil && (d.Reads != 0 || d.Verdict != "") {
			t.Errorf("%s: the check was counted: %+v", c.name, d)
		}
		if !strings.Contains(logs.String(), "delivery check: agent.json could not be read") || len(e.host.opCalls("confirm-delivery")) != 0 {
			t.Errorf("%s: %s", c.name, logs.String())
		}
		restoreDoc(t, e.home, raw)
		e.clock = e.clock.Add(time.Minute)
		e.tick(t)
		if d := readTurnState(e.home).Deliveries[testAttempt]; d == nil || d.Reads != 1 || d.Verdict != deliveryPending {
			t.Errorf("%s: after the document is back: %+v", c.name, d)
		}
	}
}

// Row 4, the check's second read: a document that turns unreadable after
// the run was prepared ends the run unread, never as a fault verdict.
func TestDeliveryVerifyWithUnreadableDocument(t *testing.T) {
	for _, c := range unreadableDocs {
		e := deliveryEnv(t)
		c.make(t, e.home)
		if r := e.loop.verify(context.Background(), deliveryRun{Pull: testPull}); r.Verdict != deliveryUnread {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

// Row 5: a capability report whose home document cannot be read reports
// nothing, instead of every capability missing.
func TestVerifyCapabilitiesWithUnreadableDocument(t *testing.T) {
	for _, c := range unreadableDocs {
		home := forgeHome(t, "gh")
		c.make(t, home)
		rows, caps, err := VerifyCapabilities(context.Background(), home, fakeAccess{token: "gh"},
			[]Requirement{requirement("app", "https://github.com/team/app.git", "write")})
		if err == nil || rows != nil || caps != nil {
			t.Errorf("%s: %+v %+v %v", c.name, rows, caps, err)
		}
	}
}

// Row 6: a poll whose home document is absent reads no pull request and
// keeps the last observation.
func TestPollPullsWithAbsentDocument(t *testing.T) {
	s := setupStepsWith(t, crewOptions{role: store.RoleIndependent, steps: true, shortHome: true})
	s.claimed(t)
	provisionTestForge(t, s.cfg.Home, "git.example.test", "member-forge-token")
	fake := &fakeStatus{token: "member-forge-token", st: forge.PullStatus{Pull: forge.Pull{Number: 4,
		URL: "https://git.example.test/crew/project-t/pulls/4", State: forge.PullOpen, Head: "work/task-1",
		HeadCommit: "0123456789abcdef0123456789abcdef01234567", Labels: []string{"review-this"}}, Checks: forge.ChecksPending}}
	oldAPI := newPullStatusAPI
	newPullStatusAPI = func() PullStatusAPI { return fake }
	t.Cleanup(func() { newPullStatusAPI = oldAPI })
	srv := s.serve(t)
	var answers []byte
	obs, _ := json.Marshal(observation("git.example.test", "crew/project-t", fake.st))
	if ans := s.call(t, &answers, StepCall{Op: "watch-pull", Body: obs}); !ans.OK {
		t.Fatalf("the baseline: %+v", ans)
	}
	ctx := context.Background()
	srv.pollPulls(ctx)
	before := fake.readCount()
	if before == 0 {
		t.Fatal("the readable poll read nothing")
	}
	unreadableDocs[2].make(t, s.cfg.Home)
	srv.pollPulls(ctx)
	if fake.readCount() != before || len(srv.Observed()) != 1 || !strings.Contains(s.logs.String(), "forge events: read agent.json") {
		t.Fatalf("absent: %d reads after %d, observed %+v", fake.readCount(), before, srv.Observed())
	}
}

// Row 15: the stop hook of a home whose document cannot be read lets the
// session stop, as when the launcher cannot be reached, instead of waiting
// on the default settings.
func TestStopHookWithUnreadableDocument(t *testing.T) {
	shortWakePoll(t)
	ctx := context.Background()
	s := setupStepsWith(t, crewOptions{role: store.RoleWorker, steps: true, shortHome: true})
	setWake(t, s.cfg.Home, `{"wait_seconds": 1, "idle_hours": 2}`)
	now := func() time.Time { return time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC) }
	s.serve(t)
	if _, err := s.store.SendMessage(ctx, s.coord, "hook-1", store.NewMessage{SessionID: s.coordSess.ID,
		Generation: s.coordSess.Generation, To: s.agentID, Text: "The review is ready."}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(agentJSONPath(s.cfg.Home))
	for _, c := range unreadableDocs {
		if d := StopHook(ctx, s.cfg.Home, "sess-a", now); d == nil || d.Decision != "block" {
			t.Fatalf("%s: readable: %+v", c.name, d)
		}
		c.make(t, s.cfg.Home)
		if d := StopHook(ctx, s.cfg.Home, "sess-a", now); d != nil {
			t.Errorf("%s: %+v", c.name, d)
		}
		restoreDoc(t, s.cfg.Home, raw)
	}
}

// Row 16: with the document unreadable nothing is admitted: neither a
// command the home's own addition admits nor one of the base list runs, and
// an automation's run fails with the read's error.
func TestAllowListWithUnreadableDocument(t *testing.T) {
	ctx := context.Background()
	s := setupStepsWith(t, crewOptions{role: store.RoleIndependent, steps: true, shortHome: true})
	srv := s.serve(t)
	wt := filepath.Join(s.cfg.Home, "worktrees", "att-doc")
	os.MkdirAll(wt, 0o700)
	git(t, wt, "init", "-q", "-b", "work/task-1")
	doc, _, err := readAgentDoc(s.cfg.Home)
	if err != nil {
		t.Fatal(err)
	}
	doc.top["turns"] = json.RawMessage(`{"allow": ["Bash(go version)"]}`)
	if err := doc.write(s.cfg.Home); err != nil {
		t.Fatal(err)
	}
	run := func(cmdline ...string) automationReport {
		rep := automationReport{AttemptID: "att-doc", Point: automation.PointBeforeSubmit, Name: "c", Source: automation.SourceCommand,
			Pull: 4, URL: "https://git.example.test/crew/project-t/pulls/4", Head: strings.Repeat("a", 40)}
		srv.runCommand(ctx, &rep, cmdline)
		return rep
	}
	if rep := run("go", "version"); rep.Exit == nil || *rep.Exit != 0 {
		t.Fatalf("the addition, readable: %s %q exit %v", rep.Outcome, rep.Error, rep.Exit)
	}
	unreadableDocs[0].make(t, s.cfg.Home)
	for _, cmdline := range [][]string{{"go", "version"}, {"git", "rev-parse", "--git-dir"}} {
		// The command does not run (no exit). The refusal's text, which
		// names the allow list, is itself withheld: the redactor cannot
		// read the document either (task 01a257a7, row 11).
		if rep := run(cmdline...); rep.Outcome != runFailed || rep.Exit != nil || rep.Error != WithheldNotice {
			t.Errorf("%q, unreadable: %s %q exit %v", cmdline, rep.Outcome, rep.Error, rep.Exit)
		}
	}
	if _, err := TurnAllowList(s.cfg.Home, nil); err == nil {
		t.Error("TurnAllowList read an unreadable document")
	}

	a := setupAutomation(t)
	unreadableDocs[0].make(t, a.cfg.Home)
	if _, err := a.srv.RunAutomation(ctx, AutomationRun{AttemptID: a.id, Name: "t.star", Pull: 7,
		Source: []byte("def main(event):\n    run(\"git\", \"status\")\n")}); err == nil || !strings.Contains(err.Error(), "the turn's allow list") {
		t.Fatalf("an automation, unreadable: %v", err)
	}
}

// Row 17: a worker's turn whose toolchain settings cannot be written for an
// unreadable document runs with the home's common settings: no toolchain
// file, nothing beyond the common file, one notice for the stretch.
func TestWorkerSettingsWithUnreadableDocument(t *testing.T) {
	e := newLoopEnv(t)
	logs := new(lockedBuffer)
	e.loop.Log = logTo(logs)
	if err := SaveTeam(e.home, TeamRecord{Projects: []TeamProject{{HubID: "hub-a", ProjectID: "p0", Toolchain: "dev-go"}}}); err != nil {
		t.Fatal(err)
	}
	common := filepath.Join(e.home, filepath.FromSlash(TurnSettingsFile))
	os.MkdirAll(filepath.Dir(common), 0o700)
	commonRaw := []byte(turnSettings(e.home, false))
	if err := os.WriteFile(common, commonRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(agentJSONPath(e.home))
	toolchainFile := filepath.Join(e.home, filepath.FromSlash(WorkerToolchainSettingsFile))
	for _, c := range unreadableDocs {
		os.Remove(toolchainFile)
		c.make(t, e.home)
		for range 2 {
			if got := e.loop.workerSettings(); got != TurnSettingsFile {
				t.Errorf("%s: %s", c.name, got)
			}
		}
		after, _ := os.ReadFile(common)
		if _, err := os.Stat(toolchainFile); err == nil || string(after) != string(commonRaw) || strings.Contains(string(after), "go test") {
			t.Errorf("%s: the toolchain file %v, the common file %s", c.name, err, after)
		}
		if n := strings.Count(logs.String(), "turns run with the common settings until it is"); n != 1 {
			t.Errorf("%s: the notice was said %d times over two turns", c.name, n)
		}
		restoreDoc(t, e.home, raw)
		if got := e.loop.workerSettings(); got != WorkerToolchainSettingsFile {
			t.Errorf("%s: after the document is back: %s", c.name, got)
		}
		logs.mu.Lock()
		logs.buf.Reset()
		logs.mu.Unlock()
	}
}

// Rows 2 and 14: the service's start, and a person's commands, fail on an
// unreadable document instead of acting on the defaults; an absent one is
// still a home not joined.
func TestHomeReadersWithUnreadableDocument(t *testing.T) {
	home := t.TempDir()
	if ws, err := ReadWakeSettings(home); err != nil || ws.Mode != WakeStopHook {
		t.Errorf("not joined: the wake settings %+v %v", ws, err)
	}
	if l, err := HomeLabel(home); err != nil || l != filepath.Base(home) {
		t.Errorf("not joined: the label %q %v", l, err)
	}
	if c, err := HomeClients(home); err != nil || c != nil {
		t.Errorf("not joined: the clients %v %v", c, err)
	}
	if _, err := StartCommand(home, nil); err != nil {
		t.Errorf("not joined: the start command %v", err)
	}
	unreadableDocs[0].make(t, home)
	if _, err := ReadWakeSettings(home); err == nil {
		t.Error("the wake settings of an unreadable document")
	}
	if _, err := HomeLabel(home); err == nil {
		t.Error("the label of an unreadable document")
	}
	if _, err := HomeClients(home); err == nil {
		t.Error("the clients of an unreadable document")
	}
	if _, err := StartCommand(home, nil); err == nil {
		t.Error("the start command of an unreadable document")
	}
	if err := ServeHome(context.Background(), &Engine{Cfg: Config{Home: home}}, "", nil); err == nil || errors.Is(err, ErrNotTurnsHome) {
		t.Errorf("the service's start: %v, want the read's error (exit 1, restarted), not ErrNotTurnsHome", err)
	}
}

// #324, external review 1, B1: ServeHome reads the wake mode of a joined
// home. A turns home's agent.json absent at that read is the read's error,
// not ErrNotTurnsHome (exit 2, never restarted); once the file is back, the
// joined reader reads turns mode.
func TestServeHomeReadsAJoinedHome(t *testing.T) {
	home := t.TempDir()
	writeAgentDoc(t, home, map[string]any{"wake": map[string]any{"mode": WakeTurns}})
	raw, _ := os.ReadFile(agentJSONPath(home))
	e := &Engine{Cfg: Config{Home: home}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	unreadableDocs[2].make(t, home)
	if err := ServeHome(context.Background(), e, "", nil); !errors.Is(err, errAgentDocMissing) {
		t.Fatalf("absent at the read: %v, want the read's error", err)
	}
	restoreDoc(t, home, raw)
	if ws, err := ReadJoinedWakeSettings(home); err != nil || ws.Mode != WakeTurns {
		t.Fatalf("the joined reader: %+v %v", ws, err)
	}
}
