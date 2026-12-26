package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// killed is the panic that ends the launcher in a test: nothing after the
// point it is raised at runs, so the home holds what a kill there leaves.
type killed struct{}

// killedAt runs f until it kills the launcher.
func killedAt(t *testing.T, f func()) {
	t.Helper()
	defer func() {
		switch r := recover(); r {
		case killed{}:
		case nil:
			t.Fatal("the launcher was not killed")
		default:
			panic(r)
		}
	}()
	f()
}

// hubHost is aicrewd as a turn's report meets it: a turn counts once by its
// id, on the day its report arrives. before and after run around a report's
// arrival.
type hubHost struct {
	*fakeHost
	before, after func()
	sent          int
	turns         map[string]turnReport
	now           func() time.Time
	arrived       map[string]string
}

func (h *hubHost) TurnTotals(_ context.Context, attemptID string) (turnTotals, error) {
	t := turnTotals{Day: dayOf(h.now())}
	for id, r := range h.turns {
		if h.arrived[id] == t.Day {
			t.DayUSD += r.CostUSD
		}
		if attemptID != "" && r.AttemptID == attemptID {
			t.AttemptUSD += r.CostUSD
		}
	}
	return t, nil
}

func (h *hubHost) ReportTurn(_ context.Context, r turnReport) error {
	h.sent++
	if h.before != nil {
		h.before()
	}
	if h.reportErr != nil {
		return h.reportErr
	}
	if _, ok := h.turns[r.ID]; !ok {
		h.turns[r.ID], h.arrived[r.ID] = r, dayOf(h.now())
	}
	if h.after != nil {
		h.after()
	}
	return nil
}

// killOnRecord kills the launcher as it says that it counts a turn: after
// the record was appended and before the state is written.
type killOnRecord struct{ slog.Handler }

func (k killOnRecord) Handle(_ context.Context, r slog.Record) error {
	if strings.HasPrefix(r.Message, "the launcher ended while a turn ran") {
		panic(killed{})
	}
	return nil
}

const restartBudget = 1.75

// restartEnv is a loop whose launcher the test kills and starts again.
type restartEnv struct {
	*loopEnv
	hub *hubHost
}

func newRestartEnv(t *testing.T) *restartEnv {
	t.Helper()
	e := &restartEnv{loopEnv: newLoopEnv(t)}
	e.hub = &hubHost{fakeHost: e.host, turns: map[string]turnReport{}, arrived: map[string]string{},
		now: func() time.Time { return e.clock }}
	e.loop.Host = e.hub
	writeAgentDoc(t, e.home, map[string]any{"turns": map[string]any{"turn_budget_usd": restartBudget}})
	e.host.attempt = &memberAttempt{ID: "att-1", State: "open", Phase: "working"}
	e.host.pending = []PendingMessage{msg("m1", "message")}
	return e
}

// killInTurn runs a turn whose stream file gets body and kills the launcher
// before the client ends.
func (e *restartEnv) killInTurn(t *testing.T, body string) {
	t.Helper()
	next := e.next
	e.next = func(spec TurnSpec, _ *fakeHost) TurnResult {
		if spec.Transcript != nil {
			_, _ = io.WriteString(spec.Transcript, body)
			_ = spec.Transcript.(io.Closer).Close()
		}
		panic(killed{})
	}
	killedAt(t, func() { e.tick(t) })
	e.next = next
	if readTurnState(e.home).Running == nil {
		t.Fatal("the state has no mark of the running turn")
	}
}

// start is a launcher's start: the recovery, and no tick.
func (e *restartEnv) start() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = e.loop.Loop(ctx)
}

func (e *restartEnv) streamPath() string {
	return filepath.Join(e.home, filepath.FromSlash(TurnTranscriptDir), readTurnState(e.home).Running.ID+".jsonl")
}

func (e *restartEnv) files(t *testing.T) string {
	t.Helper()
	var all []string
	for _, f := range []string{TurnStateFile, TurnLogFile} {
		b, err := os.ReadFile(filepath.Join(e.home, filepath.FromSlash(f)))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, string(b))
	}
	return strings.Join(all, "\n---\n")
}

// counted checks that the home's one turn is recorded once with outcome and
// source, and counted once at cost on its day, on its attempt and on
// aicrewd, and that one more start changes nothing.
func (e *restartEnv) counted(t *testing.T, outcome, source string, cost float64) TurnRecord {
	t.Helper()
	near := func(got float64) bool { return math.Abs(got-cost) < 1e-9 }
	recs := e.records(t)
	if len(recs) != 1 || recs[0].Outcome != outcome || recs[0].CostSource != source || !near(recs[0].CostUSD) {
		t.Fatalf("records %+v; want one, %s, with %v from %q", recs, outcome, cost, source)
	}
	st := readTurnState(e.home)
	if st.Running != nil || st.RunningBudgetUSD != 0 || st.RunningNoStream || len(st.Unreported) != 0 {
		t.Errorf("the state keeps the mark or the report: %+v", st)
	}
	if day := st.Days[dayOf(recs[0].StartedAt)]; !near(day) || !near(st.attempt("att-1").CostUSD) {
		t.Errorf("counted %v on the day and %v on the attempt, want %v", day, st.attempt("att-1").CostUSD, cost)
	}
	r, ok := e.hub.turns[recs[0].ID]
	if len(e.hub.turns) != 1 || !ok || r.AttemptID != "att-1" || r.CostSource != source || !near(r.CostUSD) {
		t.Errorf("aicrewd has %+v; want the turn once at %v from %q", e.hub.turns, cost, source)
	}
	files, sent := e.files(t), e.hub.sent
	e.start()
	if e.files(t) != files || e.hub.sent != sent {
		t.Errorf("one more start changed the home or sent a report:\n%s\nbefore:\n%s", e.files(t), files)
	}
	return recs[0]
}

// Rows A: the turn's record is not in the log.
func TestTurnRestartWithoutARecord(t *testing.T) {
	const result = `{"type":"result","subtype":"success","total_cost_usd":0.4,"usage":{"input_tokens":4,"output_tokens":150,` +
		`"cache_read_input_tokens":30000,"cache_creation_input_tokens":2000,` +
		`"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":2000}}}`
	const noUsage = "no call's usage was read"
	calls := stream(streamInit, spendCallA, spendCallA, spendCallB)
	half := func(line string) string { return line[:len(line)-1] }
	for _, c := range []struct {
		name, body, source string
		cost               float64
		note               string
	}{
		{"A4 an empty file", "", CostLowerBound, 0, noUsage},
		{"A4 no init", stream(`{"type":"system","subtype":"hook_started"}`), CostLowerBound, 0, noUsage},
		{"A5 init", stream(streamInit), CostLowerBound, 0, noUsage},
		{"A6 a listed model", calls, CostLowerBound, spendPriced, ""},
		{"A6 a listed and an unlisted model", calls + stream(spendUnlisted), CostLowerBound, spendPriced,
			"not priced: claude-haiku-5-5"},
		{"A7 no listed model", stream(streamInit, spendUnlisted), CostNotKnown, restartBudget, ""},
		{"A8 the authentication is refused", stream(streamInit, spendAuthRetry), CostNoCall, 0, ""},
		{"A9 the result, priced", calls + stream(result), CostPriceList, 0.025016, ""},
		{"A9 the result, not priced", stream(streamInit, spendUnlisted, result), CostClientTotal, 0.4, ""},
		{"A10 half a first line", half(streamInit), CostLowerBound, 0, noUsage},
		{"A10 half a call after init", stream(streamInit) + half(spendUnlisted), CostLowerBound, 0, noUsage},
		{"A10 half a call after calls", calls + half(spendUnlisted), CostLowerBound, spendPriced, ""},
		{"A10 half a call after an unlisted model", stream(streamInit, spendUnlisted) + half(spendCallA), CostNotKnown,
			restartBudget, ""},
		{"A10 half a result", calls + half(result), CostLowerBound, spendPriced, ""},
		{"A10 half a line after the result", calls + stream(result) + half(spendCallA), CostPriceList, 0.025016, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newRestartEnv(t)
			e.killInTurn(t, c.body)
			e.start()
			if r := e.counted(t, TurnInterrupted, c.source, c.cost); r.CostNote != c.note || !r.BriefUnacted {
				t.Errorf("note %q, unacted %v; want %q, true", r.CostNote, r.BriefUnacted, c.note)
			}
		})
	}
	t.Run("A6 the tokens and the model", func(t *testing.T) {
		e := newRestartEnv(t)
		e.killInTurn(t, calls)
		e.start()
		if r := e.records(t)[0]; r.Usage != spendPricedUsage || r.Model != "claude-opus-5-5" || r.PriceList != PriceListVersion {
			t.Errorf("record %+v", r)
		}
	})
	t.Run("A1 no stream file", func(t *testing.T) {
		e := newRestartEnv(t)
		head := e.loop.Head
		e.loop.Head = func(context.Context, string) string { panic(killed{}) }
		killedAt(t, func() { e.tick(t) })
		e.loop.Head = head
		e.start()
		e.counted(t, TurnInterrupted, CostNoCall, 0)
	})
	t.Run("A2 the stream file could not be created", func(t *testing.T) {
		e := newRestartEnv(t)
		// A file where the directory belongs.
		dir := filepath.Join(e.home, filepath.FromSlash(TurnTranscriptDir))
		if err := errors.Join(os.MkdirAll(filepath.Dir(dir), 0o700), os.WriteFile(dir, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
		e.killInTurn(t, "")
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		e.start()
		e.counted(t, TurnInterrupted, CostNotKnown, restartBudget)
	})
	t.Run("A3 the stream file cannot be read", func(t *testing.T) {
		e := newRestartEnv(t)
		e.killInTurn(t, calls)
		p := e.streamPath()
		if err := errors.Join(os.Remove(p), os.Mkdir(p, 0o700)); err != nil {
			t.Fatal(err)
		}
		e.start()
		e.counted(t, TurnInterrupted, CostNotKnown, restartBudget)
	})
	t.Run("A3 a read that fails after calls", func(t *testing.T) {
		in := &failReader{r: io.MultiReader(strings.NewReader(calls), errReader{})}
		ReadTurnStream(in, func() {})
		if in.err == nil {
			t.Error("the failed read is not kept")
		}
	})
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("the disk failed") }

// Rows B: the launcher was killed after the turn's record was written.
func TestTurnRestartWithARecord(t *testing.T) {
	ended := func(TurnSpec, *fakeHost) TurnResult {
		return TurnResult{Outcome: TurnFinished, CostUSD: 0.5, CostSource: CostPriceList, Denials: []string{}}
	}
	kill := func() { panic(killed{}) }
	t.Run("B1 the report had not arrived", func(t *testing.T) {
		e := newRestartEnv(t)
		e.next, e.hub.before = ended, kill
		killedAt(t, func() { e.tick(t) })
		if len(e.records(t)) != 1 || len(e.hub.turns) != 0 || readTurnState(e.home).Running == nil {
			t.Fatal("the launcher was not killed between the record and the report")
		}
		e.hub.before = nil
		e.start()
		e.counted(t, TurnFinished, CostPriceList, 0.5)
	})
	t.Run("B2 the report had arrived", func(t *testing.T) {
		e := newRestartEnv(t)
		e.next, e.hub.after = ended, kill
		killedAt(t, func() { e.tick(t) })
		if len(e.hub.turns) != 1 || readTurnState(e.home).Running == nil {
			t.Fatal("the launcher was not killed between the report and the state")
		}
		e.hub.after = nil
		e.start()
		e.counted(t, TurnFinished, CostPriceList, 0.5)
	})
	appendLog := func(t *testing.T, e *restartEnv, text string) {
		t.Helper()
		f, err := os.OpenFile(filepath.Join(e.home, filepath.FromSlash(TurnLogFile)), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteString(text)
		if err := errors.Join(err, f.Close()); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("B3 half the record", func(t *testing.T) {
		e := newRestartEnv(t)
		e.killInTurn(t, stream(streamInit, spendCallA, spendCallA, spendCallB))
		mark := *readTurnState(e.home).Running
		b, _ := json.Marshal(mark)
		appendLog(t, e, string(b[:len(b)-1]))
		e.start()
		raw, _ := os.ReadFile(filepath.Join(e.home, filepath.FromSlash(TurnLogFile)))
		first, rest, _ := strings.Cut(string(raw), "\n")
		if first != string(b[:len(b)-1]) {
			t.Fatalf("the half record's line is %q", first)
		}
		// The rest of the log is one whole record.
		if err := os.WriteFile(filepath.Join(e.home, filepath.FromSlash(TurnLogFile)), []byte(rest), 0o600); err != nil {
			t.Fatal(err)
		}
		e.counted(t, TurnInterrupted, CostLowerBound, spendPriced)
	})
	t.Run("B3 the whole record without its newline", func(t *testing.T) {
		e := newRestartEnv(t)
		e.killInTurn(t, stream(streamInit))
		r := *readTurnState(e.home).Running
		r.CostUSD, r.CostSource = 0.5, CostPriceList
		r.end(TurnFinished)
		b, _ := json.Marshal(r)
		appendLog(t, e, string(b))
		e.start()
		e.counted(t, TurnFinished, CostPriceList, 0.5)
		if raw, _ := os.ReadFile(filepath.Join(e.home, filepath.FromSlash(TurnLogFile))); string(raw) != string(b)+"\n" {
			t.Errorf("the log is %q", raw)
		}
	})
	t.Run("B4 the record twice", func(t *testing.T) {
		e := newRestartEnv(t)
		e.killInTurn(t, stream(streamInit))
		r := *readTurnState(e.home).Running
		for _, usd := range []float64{0.25, 0.5} {
			r.CostUSD, r.CostSource = usd, CostPriceList
			b, _ := json.Marshal(r)
			appendLog(t, e, string(b)+"\n")
		}
		e.start()
		st := readTurnState(e.home)
		if len(e.records(t)) != 2 || st.Days[dayOf(r.StartedAt)] != 0.5 || e.hub.turns[r.ID].CostUSD != 0.5 {
			t.Errorf("days %v, aicrewd %+v; want the newest record's 0.5 once", st.Days, e.hub.turns)
		}
	})
}

// largeEnv is a coordinator whose turns record every subject of large
// messages, so the product's own record of a turn passes 64 KiB.
type largeEnv struct {
	*restartEnv
	batch int
}

func newLargeEnv(t *testing.T) *largeEnv {
	t.Helper()
	e := &largeEnv{restartEnv: newRestartEnv(t)}
	e.host.role, e.host.attempt = "coordinator", nil
	return e
}

// messages puts two messages of 110 board changes each, and plain ones, in
// the inbox in place of the last turn's.
func (e *largeEnv) messages(t *testing.T, plain int) {
	t.Helper()
	e.batch++
	e.host.pending, e.host.inbox = nil, nil
	id := func(kind, n int) string { return fmt.Sprintf("%08d-0000-7000-%04d-%012d", e.batch, kind, n) }
	add := func(m inboxMessage) {
		m.Seq = msgSeq.Add(1)
		e.host.inbox = append(e.host.inbox, m)
		e.host.pending = append(e.host.pending, PendingMessage{ID: m.ID, Seq: m.Seq, Kind: m.Kind})
	}
	for k := range 2 {
		subjects := make([]string, 110)
		for i := range subjects {
			subjects[i] = fmt.Sprintf(`{"kind":"board","task":{"hub_id":%q,"project_id":%q,"task_id":%q},`+
				`"board":{"revision":2,"from":"BACKLOG","to":"READY"}}`, id(1, 0), id(2, 0), id(3+k, i))
		}
		m := inboxMessage{ID: id(5, k), Kind: "action.needed"}
		if err := json.Unmarshal([]byte(`{"action":{"subjects":[`+strings.Join(subjects, ",")+`]}}`), &m); err != nil {
			t.Fatal(err)
		}
		add(m)
	}
	for i := range plain {
		add(inboxMessage{ID: id(6, i), Kind: "message"})
	}
}

// finishes makes the next turn finish at 0.5 with a summary of n bytes; its
// stream file holds calls that a lower bound prices at spendPriced.
func (e *largeEnv) finishes(n int) {
	e.next = func(spec TurnSpec, _ *fakeHost) TurnResult {
		_, _ = io.WriteString(spec.Transcript, stream(streamInit, spendCallA, spendCallA, spendCallB))
		return TurnResult{Outcome: TurnFinished, CostUSD: 0.5, CostSource: CostPriceList, Denials: []string{},
			Summary: strings.Repeat("s", n)}
	}
}

// killAtReport runs a turn and kills the launcher before or after its
// report arrives. It returns the size of the log's last line.
func (e *largeEnv) killAtReport(t *testing.T, arrived bool) int {
	t.Helper()
	kill := func() { panic(killed{}) }
	if arrived {
		e.hub.after = kill
	} else {
		e.hub.before = kill
	}
	killedAt(t, func() { e.tick(t) })
	e.hub.before, e.hub.after = nil, nil
	raw := e.log(t)
	return len(raw) - 1 - strings.LastIndex(raw[:len(raw)-1], "\n")
}

func (e *largeEnv) logPath() string { return filepath.Join(e.home, filepath.FromSlash(TurnLogFile)) }

func (e *largeEnv) log(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(e.logPath())
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// once checks that the log ends with one record of the last turn, with
// outcome and cost, that n turns were counted at total, and that one more
// start changes nothing.
func (e *largeEnv) once(t *testing.T, outcome string, cost float64, n int, total float64) {
	t.Helper()
	recs := e.records(t)
	last := recs[len(recs)-1]
	if len(recs) != n || last.Outcome != outcome || math.Abs(last.CostUSD-cost) > 1e-9 {
		t.Fatalf("%d records, the last %s at %v; want %d, %s at %v", len(recs), last.Outcome, last.CostUSD, n, outcome, cost)
	}
	st := readTurnState(e.home)
	if st.Running != nil || math.Abs(st.Days[dayOf(last.StartedAt)]-total) > 1e-9 || len(e.hub.turns) != n ||
		math.Abs(e.hub.turns[last.ID].CostUSD-cost) > 1e-9 {
		t.Errorf("counted %v, aicrewd has %d turns, this one at %v; want %v, %d, %v", st.Days, len(e.hub.turns),
			e.hub.turns[last.ID].CostUSD, total, n, cost)
	}
	files, sent := e.files(t), e.hub.sent
	e.start()
	if e.files(t) != files || e.hub.sent != sent {
		t.Error("one more start changed the home or sent a report")
	}
}

// A coordinator's record above 64 KiB is found whole, whatever is before it
// in the log, and a half-written one is not taken for a record.
func TestTurnRestartWithALargeRecord(t *testing.T) {
	const kib64 = 64 << 10
	for _, arrived := range []bool{false, true} {
		name := "B1 the report had not arrived"
		if arrived {
			name = "B2 the report had arrived"
		}
		t.Run(name, func(t *testing.T) {
			e := newLargeEnv(t)
			e.messages(t, 98)
			e.finishes(maxTurnSummary)
			if n := e.killAtReport(t, arrived); n <= kib64 {
				t.Fatalf("the record is %d bytes, not above 64 KiB", n)
			}
			log := e.log(t)
			e.start()
			if e.log(t) != log {
				t.Fatal("the recovery wrote to the log")
			}
			e.once(t, TurnFinished, 0.5, 1, 0.5)
		})
	}
	t.Run("B1 at the edge of 64 KiB", func(t *testing.T) {
		const plain, summary = 80, 1000
		m := newLargeEnv(t)
		m.messages(t, plain)
		m.finishes(summary)
		base := m.killAtReport(t, false)
		for _, size := range []int{kib64 - 2, kib64 - 1, kib64, kib64 + 1, kib64 + 2} {
			e := newLargeEnv(t)
			e.messages(t, plain)
			e.finishes(summary + size - base)
			if n := e.killAtReport(t, false); n != size {
				t.Fatalf("the record's line is %d bytes, want %d", n, size)
			}
			e.start()
			e.once(t, TurnFinished, 0.5, 1, 0.5)
		}
	})
	t.Run("B1 far above 64 KiB", func(t *testing.T) {
		e := newLargeEnv(t)
		e.messages(t, 8000)
		e.finishes(maxTurnSummary)
		if n := e.killAtReport(t, false); n <= 8*kib64 {
			t.Fatalf("the record is %d bytes", n)
		}
		e.start()
		e.once(t, TurnFinished, 0.5, 1, 0.5)
	})
	t.Run("B1 after older large records", func(t *testing.T) {
		e := newLargeEnv(t)
		e.finishes(maxTurnSummary)
		for range 3 {
			e.messages(t, 98)
			e.tick(t)
		}
		e.messages(t, 98)
		e.killAtReport(t, false)
		if n := len(e.log(t)); n <= 4*kib64 {
			t.Fatalf("the log is %d bytes, not four large records", n)
		}
		e.start()
		e.once(t, TurnFinished, 0.5, 4, 2)
	})
	t.Run("B3 half the record", func(t *testing.T) {
		for _, cut := range []int{2, 100, 1000} {
			e := newLargeEnv(t)
			e.messages(t, 130)
			e.finishes(maxTurnSummary)
			n := e.killAtReport(t, false)
			if err := os.Truncate(e.logPath(), int64(n-cut)); err != nil {
				t.Fatal(err)
			}
			half := e.log(t)
			e.start()
			if n-cut <= kib64 || !strings.HasPrefix(e.log(t), half+"\n{") {
				t.Fatalf("%d bytes of the record: the new record is not on a line of its own", n-cut)
			}
			// The rest of the log is the recovery's record.
			if err := os.WriteFile(e.logPath(), []byte(e.log(t)[len(half)+1:]), 0o600); err != nil {
				t.Fatal(err)
			}
			e.once(t, TurnInterrupted, spendPriced, 1, spendPriced)
		}
	})
	t.Run("B3 the record without its newline", func(t *testing.T) {
		e := newLargeEnv(t)
		e.messages(t, 98)
		e.finishes(maxTurnSummary)
		n := e.killAtReport(t, false)
		if err := os.Truncate(e.logPath(), int64(n-1)); err != nil {
			t.Fatal(err)
		}
		e.start()
		e.once(t, TurnFinished, 0.5, 1, 0.5)
	})
	t.Run("D1 the recovery's own record", func(t *testing.T) {
		e := newLargeEnv(t)
		e.messages(t, 130)
		e.killInTurn(t, stream(streamInit, spendCallA, spendCallA, spendCallB))
		log := e.loop.Log
		e.loop.Log = slog.New(killOnRecord{log.Handler()})
		killedAt(t, e.start)
		e.loop.Log = log
		if n := len(e.log(t)); n <= kib64 {
			t.Fatalf("the record is %d bytes, not above 64 KiB", n)
		}
		e.start()
		e.once(t, TurnInterrupted, spendPriced, 1, spendPriced)
	})
}

// The record looked for is the marked turn's: an earlier turn's in the log is
// not taken for it, and both count.
func TestTurnRestartAfterAnEarlierTurn(t *testing.T) {
	e := newRestartEnv(t)
	e.tick(t)
	e.host.pending = []PendingMessage{msg("m2", "message")}
	e.killInTurn(t, stream(streamInit, spendCallA, spendCallA, spendCallB))
	e.start()
	recs, st := e.records(t), readTurnState(e.home)
	if len(recs) != 2 || recs[1].Outcome != TurnInterrupted || len(e.hub.turns) != 2 {
		t.Fatalf("records %+v, aicrewd %+v", recs, e.hub.turns)
	}
	want := 0.5 + spendPriced
	if math.Abs(st.Days[dayOf(e.clock)]-want) > 1e-9 || math.Abs(st.attempt("att-1").CostUSD-want) > 1e-9 {
		t.Errorf("counted %v and %+v, want %v", st.Days, st.attempt("att-1"), want)
	}
}

// A restart on a later day: the home counts the turn on the day it started,
// and aicrewd on the day its report arrives. The home has no figure for the
// new day, so the next admission takes aicrewd's: the turn is in it once
// its report arrived, and the attempt has it once.
func TestTurnRestartOnALaterDay(t *testing.T) {
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
	for _, c := range []struct {
		name    string
		outcome string
		source  string
		cost    float64
		kill    func(t *testing.T, e *restartEnv)
	}{
		{"without a record", TurnInterrupted, CostLowerBound, spendPriced, func(t *testing.T, e *restartEnv) {
			e.killInTurn(t, stream(streamInit, spendCallA, spendCallA, spendCallB))
		}},
		{"with a record", TurnFinished, CostPriceList, 0.5, func(t *testing.T, e *restartEnv) {
			e.next = func(TurnSpec, *fakeHost) TurnResult {
				return TurnResult{Outcome: TurnFinished, CostUSD: 0.5, CostSource: CostPriceList, Denials: []string{}}
			}
			e.hub.before = func() { panic(killed{}) }
			killedAt(t, func() { e.tick(t) })
			e.hub.before = nil
		}},
	} {
		setup := func(t *testing.T) (e *restartEnv, started, today string) {
			t.Helper()
			e = newRestartEnv(t)
			c.kill(t, e)
			started = dayOf(e.clock)
			e.clock = e.clock.Add(24 * time.Hour)
			return e, started, dayOf(e.clock)
		}
		// admit runs the next turn and returns the home's figure for today
		// as the turn's admission left it.
		admit := func(t *testing.T, e *restartEnv, today string) float64 {
			t.Helper()
			ran, admitted := false, 0.0
			e.next = func(TurnSpec, *fakeHost) TurnResult {
				ran, admitted = true, readTurnState(e.home).Days[today]
				return TurnResult{Outcome: TurnFinished, Denials: []string{}}
			}
			e.host.pending = []PendingMessage{msg("m2", "message")}
			e.tick(t)
			if !ran {
				t.Fatal("no turn ran")
			}
			return admitted
		}
		t.Run(c.name, func(t *testing.T) {
			e, started, today := setup(t)
			e.start()
			e.counted(t, c.outcome, c.source, c.cost)
			st := readTurnState(e.home)
			if _, ok := st.Days[today]; ok || !near(st.Days[started], c.cost) {
				t.Fatalf("counted on %v, want %v on %s alone", st.Days, c.cost, started)
			}
			if got := admit(t, e, today); !near(got, c.cost) {
				t.Errorf("the admission has %v for today, want aicrewd's %v", got, c.cost)
			}
			if st = readTurnState(e.home); !near(st.Days[started], c.cost) || !near(st.attempt("att-1").CostUSD, c.cost) {
				t.Errorf("after the next turn: %v, the attempt %v", st.Days, st.attempt("att-1").CostUSD)
			}
		})
		t.Run(c.name+", the report arrives before the next turn", func(t *testing.T) {
			e, _, today := setup(t)
			e.host.reportErr = errors.New("aicrewd is away")
			e.start()
			e.host.reportErr = nil
			if got := admit(t, e, today); !near(got, c.cost) {
				t.Errorf("the admission has %v for today, want aicrewd's %v", got, c.cost)
			}
		})
		t.Run(c.name+", the report does not arrive", func(t *testing.T) {
			e, started, today := setup(t)
			e.host.reportErr = errors.New("the report is refused for now")
			e.start()
			if got := admit(t, e, today); got != 0 {
				t.Errorf("the admission has %v for today, want 0", got)
			}
			if st := readTurnState(e.home); !near(st.Days[started], c.cost) || !near(st.attempt("att-1").CostUSD, c.cost) {
				t.Errorf("counted %v, the attempt %v; want %v on %s", st.Days, st.attempt("att-1").CostUSD, c.cost, started)
			}
		})
	}
}

// Rows C: the launcher was killed after the state's last write.
func TestTurnRestartWithoutAMark(t *testing.T) {
	t.Run("C nothing is counted", func(t *testing.T) {
		e := newRestartEnv(t)
		e.tick(t)
		if st := readTurnState(e.home); st.Running != nil || st.RunningBudgetUSD != 0 || st.RunningNoStream {
			t.Errorf("the mark outlives the turn: %+v", st)
		}
		files, sent := e.files(t), e.hub.sent
		e.start()
		if e.files(t) != files || e.hub.sent != sent || len(e.hub.turns) != 1 {
			t.Errorf("the start changed the home or sent a report: %s", e.files(t))
		}
	})
	t.Run("C a queued report is sent before the next turn", func(t *testing.T) {
		e := newRestartEnv(t)
		e.host.reportErr = errors.New("aicrewd is away")
		e.tick(t)
		e.start()
		if len(readTurnState(e.home).Unreported) != 1 || len(e.hub.turns) != 0 {
			t.Fatal("the report is not kept")
		}
		e.host.reportErr = nil
		e.host.pending = []PendingMessage{msg("m2", "message")}
		e.tick(t)
		if len(e.records(t)) != 2 || len(e.hub.turns) != 2 || readTurnState(e.home).Days[dayOf(e.clock)] != 1 {
			t.Errorf("records %d, aicrewd %+v", len(e.records(t)), e.hub.turns)
		}
	})
}

// Rows D: the recovery itself is killed, and the launcher starts again.
func TestTurnRestartKilledInItsRecovery(t *testing.T) {
	kill := func() { panic(killed{}) }
	calls := stream(streamInit, spendCallA, spendCallA, spendCallB)
	t.Run("D1 before the state was written", func(t *testing.T) {
		e := newRestartEnv(t)
		e.killInTurn(t, calls)
		log := e.loop.Log
		e.loop.Log = slog.New(killOnRecord{log.Handler()})
		killedAt(t, e.start)
		e.loop.Log = log
		if len(e.records(t)) != 1 || readTurnState(e.home).Running == nil {
			t.Fatal("the recovery was not killed between the record and the state")
		}
		e.start()
		e.counted(t, TurnInterrupted, CostLowerBound, spendPriced)
	})
	t.Run("D2 before the report", func(t *testing.T) {
		e := newRestartEnv(t)
		e.killInTurn(t, calls)
		e.hub.before = kill
		killedAt(t, e.start)
		e.hub.before = nil
		if st := readTurnState(e.home); st.Running != nil || len(st.Unreported) != 1 || len(e.hub.turns) != 0 {
			t.Fatalf("the recovery was not killed before the report: %+v", st)
		}
		e.start()
		e.loop.reportTurnsNow(t, e.home)
		e.counted(t, TurnInterrupted, CostLowerBound, spendPriced)
	})
	t.Run("D3 after the report", func(t *testing.T) {
		e := newRestartEnv(t)
		e.killInTurn(t, calls)
		e.hub.after = kill
		killedAt(t, e.start)
		e.hub.after = nil
		if st := readTurnState(e.home); len(st.Unreported) != 1 || len(e.hub.turns) != 1 {
			t.Fatalf("the recovery was not killed after the report: %+v", st)
		}
		e.loop.reportTurnsNow(t, e.home)
		e.counted(t, TurnInterrupted, CostLowerBound, spendPriced)
	})
}

// reportTurnsNow sends the state's queue as the tick before a turn does.
func (l *TurnLoop) reportTurnsNow(t *testing.T, home string) {
	t.Helper()
	st := readTurnState(home)
	l.reportTurns(context.Background(), &st)
	if err := writeTurnState(home, st); err != nil {
		t.Fatal(err)
	}
}

// aicrewd away at the restart: the report stays queued and the turn is
// counted once.
func TestTurnRestartWhileAicrewdIsAway(t *testing.T) {
	e := newRestartEnv(t)
	e.killInTurn(t, stream(streamInit, spendCallA, spendCallA, spendCallB))
	e.host.reportErr = errors.New("aicrewd is away")
	e.start()
	if len(readTurnState(e.home).Unreported) != 1 {
		t.Fatal("the report is not kept")
	}
	e.host.reportErr = nil
	e.loop.reportTurnsNow(t, e.home)
	e.counted(t, TurnInterrupted, CostLowerBound, spendPriced)
}

// The turn's budget is the one it was started with; a mark of an older
// launcher names none and takes the budget configured now. The new fields
// stand beside the mark, which an older launcher reads as before.
func TestTurnRestartMarksOfBothLaunchers(t *testing.T) {
	marked := func(t *testing.T, drop bool) *restartEnv {
		t.Helper()
		e := newRestartEnv(t)
		e.killInTurn(t, stream(streamInit, spendUnlisted))
		raw, err := os.ReadFile(turnStatePath(e.home))
		if err != nil {
			t.Fatal(err)
		}
		var top map[string]json.RawMessage
		var mark TurnRecord
		if err := errors.Join(json.Unmarshal(raw, &top), json.Unmarshal(top["running"], &mark)); err != nil {
			t.Fatal(err)
		}
		if mark.ID == "" || mark.AttemptID != "att-1" || string(top["running_budget_usd"]) != "1.75" {
			t.Fatalf("the state is %s", raw)
		}
		if drop {
			delete(top, "running_budget_usd")
			delete(top, "running_no_stream")
			raw, _ = json.Marshal(top)
			if err := os.WriteFile(turnStatePath(e.home), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// The budget was changed while the launcher was down.
		writeAgentDoc(t, e.home, map[string]any{"turns": map[string]any{"turn_budget_usd": 3}})
		return e
	}
	t.Run("a mark with its budget", func(t *testing.T) {
		e := marked(t, false)
		e.start()
		e.counted(t, TurnInterrupted, CostNotKnown, restartBudget)
	})
	t.Run("a mark of an older launcher", func(t *testing.T) {
		e := marked(t, true)
		e.start()
		e.counted(t, TurnInterrupted, CostNotKnown, 3)
	})
	t.Run("a mark of an older launcher, and limits that cannot be read", func(t *testing.T) {
		e := marked(t, true)
		if err := os.Remove(filepath.Join(e.home, "agent.json")); err != nil {
			t.Fatal(err)
		}
		e.start()
		e.counted(t, TurnInterrupted, CostNotKnown, defaultTurnBudgetUSD)
	})
}

// A turn that opened its attempt and was cut before its record: the mark
// names no attempt, so the turn counts on the day alone.
func TestTurnRestartOfATurnThatOpenedItsAttempt(t *testing.T) {
	e := newRestartEnv(t)
	opened := e.host.attempt
	e.host.attempt = nil
	e.killInTurn(t, stream(streamInit, spendCallA, spendCallA, spendCallB))
	e.host.attempt = opened
	e.start()
	st, recs := readTurnState(e.home), e.records(t)
	if len(recs) != 1 || recs[0].AttemptID != "" || math.Abs(st.Days[dayOf(e.clock)]-spendPriced) > 1e-9 ||
		st.Attempts["att-1"] != nil || e.hub.turns[recs[0].ID].AttemptID != "" {
		t.Errorf("records %+v, state %+v, aicrewd %+v", recs, st, e.hub.turns)
	}
}
