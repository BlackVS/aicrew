package agent

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The streams of a turn that ends without a result, by what was read
// before the end (the columns of pull request 377's table). The calls of
// the priced stream are two: the first in two events, one per content
// block, with the same id and usage.
const (
	spendCallA = `{"type":"assistant","message":{"id":"msg_a","model":"claude-opus-5-5","usage":{"input_tokens":3,` +
		`"output_tokens":100,"cache_read_input_tokens":10000,"cache_creation_input_tokens":2000,` +
		`"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":2000}}}}`
	spendCallB = `{"type":"assistant","message":{"id":"msg_b","model":"claude-opus-5-5","usage":{"input_tokens":1,` +
		`"output_tokens":50,"cache_read_input_tokens":20000,"cache_creation_input_tokens":0}}}`
	spendUnlisted = `{"type":"assistant","message":{"id":"msg_c","model":"claude-haiku-5-5","usage":{"input_tokens":7,` +
		`"output_tokens":9}}}`
	spendAuthRetry = `{"type":"system","subtype":"api_retry","error_status":401,"error":"authentication_failed","attempt":1}`
	spendMarker    = `{"type":"system","subtype":"the stream was read"}`

	// 4 input, 150 output, 30000 cache-read and 2000 1-hour cache-write
	// tokens at 4, 20, 0.20 and 8 USD per million: 0.025016, an exact
	// millionth, which a lower bound records one lower.
	spendPriced = 0.025015
	spendBudget = 1.75
)

var spendPricedUsage = TurnUsage{Input: 4, Output: 150, CacheRead: 30000, CacheWrite: 2000, CacheWrite1h: 2000}

// endedContext is a context that end ends with err.
type endedContext struct {
	context.Context
	done chan struct{}
	err  error
}

func (c *endedContext) Done() <-chan struct{} { return c.done }

func (c *endedContext) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

// markerWriter ends its context once the stream's marker was read, so the
// turn is stopped after what the test wants read, at any speed.
type markerWriter struct {
	seen strings.Builder
	ctx  *endedContext
}

func (m *markerWriter) Write(p []byte) (int, error) {
	had := strings.Contains(m.seen.String(), spendMarker)
	m.seen.Write(p)
	if !had && strings.Contains(m.seen.String(), spendMarker) {
		close(m.ctx.done)
	}
	return len(p), nil
}

type spendCell struct {
	name   string
	lines  []string
	source string
	cost   float64
	usage  TurnUsage
	models []string
	note   string
}

func (c spendCell) check(t *testing.T, res TurnResult) {
	t.Helper()
	if res.CostSource != c.source || math.Abs(res.CostUSD-c.cost) > 1e-9 || res.Usage != c.usage ||
		!slices.Equal(res.Models, c.models) || res.CostNote != c.note {
		t.Errorf("cost %v from %q (%s), usage %+v, models %q; want %v from %q (%s), usage %+v, models %q", res.CostUSD,
			res.CostSource, res.CostNote, res.Usage, res.Models, c.cost, c.source, c.note, c.usage, c.models)
	}
}

// spendColumns are what was read before the end, with what is recorded.
func spendColumns() []spendCell {
	return []spendCell{
		{name: "A no init", source: CostNoCall},
		{name: "B no usage", lines: []string{streamInit}, source: CostLowerBound, note: "no call's usage was read"},
		{name: "C a listed model", lines: []string{streamInit, spendCallA, spendCallA, spendCallB},
			source: CostLowerBound, cost: spendPriced, usage: spendPricedUsage, models: []string{"claude-opus-5-5"}},
		{name: "D no listed model", lines: []string{streamInit, spendUnlisted}, source: CostNotKnown, cost: spendBudget,
			usage: TurnUsage{Input: 7, Output: 9}, models: []string{"claude-haiku-5-5"}},
	}
}

// Every way a turn ends without the client's result, crossed with what was
// read before the end: the turn is recorded with a lower bound, with the
// turn's budget in place of a cost that is not known, or with 0 when no
// call was made, and never with a 0 that says nothing.
func TestTurnSpendWithoutAResult(t *testing.T) {
	self, _ := os.Executable()
	run := func(t *testing.T, lines []string, tail string, end error, exit bool) TurnResult {
		t.Helper()
		dir := t.TempDir()
		streamf := filepath.Join(dir, "stream.jsonl")
		if end != nil {
			lines = append(slices.Clone(lines), spendMarker)
		}
		body := tail
		if len(lines) > 0 {
			body = stream(lines...) + tail
		}
		if err := os.WriteFile(streamf, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx := &endedContext{Context: context.Background(), done: make(chan struct{}), err: end}
		env := append(os.Environ(), fakeTurnEnv+"="+filepath.Join(dir, "args.json"), fakeTurnStreamEnv+"="+streamf)
		if end != nil {
			env = append(env, fakeTurnSleepEnv+"="+(2*hangGuard).String())
		}
		if exit {
			env = append(env, fakeTurnExitEnv+"=1")
		}
		return runTurnBounded(t, ctx, TurnSpec{Client: self, Home: dir, Env: env, Prompt: "x", Conversation: "c",
			BudgetUSD: spendBudget, Timeout: 4 * hangGuard, Transcript: &markerWriter{ctx: ctx}})
	}
	outcome := func(t *testing.T, res TurnResult, want, text string) {
		t.Helper()
		if res.Outcome != want || !strings.Contains(res.Error, text) {
			t.Fatalf("the turn ended %q (%s), want %q (%s)", res.Outcome, res.Error, want, text)
		}
	}
	long := `{"type":"user","message":"` + strings.Repeat("x", maxStreamLine) + `"}` + "\n" + stream(spendUnlisted)
	for _, c := range spendColumns() {
		t.Run("2 the launcher's stop/"+c.name, func(t *testing.T) {
			res := run(t, c.lines, "", context.Canceled, false)
			outcome(t, res, TurnStopped, "the turn loop is stopping")
			c.check(t, res)
		})
		t.Run("3 the time limit/"+c.name, func(t *testing.T) {
			res := run(t, c.lines, "", context.DeadlineExceeded, false)
			outcome(t, res, TurnStopped, "time limit")
			c.check(t, res)
		})
		t.Run("4 the client exits/"+c.name, func(t *testing.T) {
			res := run(t, c.lines, "", nil, false)
			outcome(t, res, TurnFailed, "without a result")
			c.check(t, res)
		})
		t.Run("4 the client fails/"+c.name, func(t *testing.T) {
			res := run(t, c.lines, "", nil, true)
			outcome(t, res, TurnFailed, "without a result: exit status 1")
			c.check(t, res)
		})
		// The line over the bound ends the reading: the call after it is
		// not read, and what came before it still counts.
		t.Run("5 a line over the bound/"+c.name, func(t *testing.T) {
			res := run(t, c.lines, long, nil, false)
			outcome(t, res, TurnFailed, "without a result")
			c.check(t, res)
		})
		t.Run("5 half a line/"+c.name, func(t *testing.T) {
			res := run(t, c.lines, spendUnlisted[:len(spendUnlisted)-1], nil, false)
			outcome(t, res, TurnFailed, "without a result")
			c.check(t, res)
		})
		t.Run("6 the authentication is refused/"+c.name, func(t *testing.T) {
			if len(c.lines) == 1 {
				// The first request was refused: no call was made.
				c = spendCell{lines: c.lines, source: CostNoCall}
			}
			res := run(t, append(slices.Clone(c.lines), spendAuthRetry), "", nil, false)
			outcome(t, res, TurnNeedsLogin, "refused")
			c.check(t, res)
		})
	}
	t.Run("A the client never started", func(t *testing.T) {
		res := RunClaudeTurn(context.Background(), TurnSpec{Client: filepath.Join(t.TempDir(), "absent"), Home: t.TempDir(),
			BudgetUSD: spendBudget, Timeout: hangGuard})
		outcome(t, res, TurnFailed, "start the client")
		spendCell{source: CostNoCall}.check(t, res)
	})
	// A turn with a result keeps the result's cost, whatever ended it after.
	const result = `{"type":"result","subtype":"success","total_cost_usd":0.5,"usage":{"input_tokens":1000}}`
	for name, end := range map[string]error{"no stop": nil, "a stop": context.Canceled, "the time limit": context.DeadlineExceeded} {
		t.Run("1 the result, then "+name, func(t *testing.T) {
			res := run(t, []string{streamInit, spendCallA, spendCallB, result}, "", end, false)
			spendCell{source: CostPriceList, cost: 0.004, usage: TurnUsage{Input: 1000},
				models: []string{"claude-opus-5-5"}}.check(t, res)
			res = run(t, []string{streamInit, spendUnlisted, result}, "", end, false)
			spendCell{source: CostClientTotal, usage: TurnUsage{Input: 1000}, models: []string{"claude-haiku-5-5"}}.check(t, res)
			if res.ClientTotalUSD != 0.5 {
				t.Errorf("the client's total: %+v", res)
			}
			// Column B: no model call between init and the result.
			res = run(t, []string{streamInit, result}, "", end, false)
			spendCell{source: CostClientTotal, usage: TurnUsage{Input: 1000}}.check(t, res)
			if res.ClientTotalUSD != 0.5 {
				t.Errorf("the client's total without a call: %+v", res)
			}
		})
	}
}

func readSpend(lines ...string) TurnResult {
	return ReadTurnStream(strings.NewReader(stream(lines...)), func() {})
}

func spendCall(id, model, usage string) string {
	return `{"type":"assistant","message":{"id":` + id + `,"model":` + model + `,"usage":` + usage + `}}`
}

// The part of a turn that has no price counts 0 and is named; without any
// listed model the cost is not known.
func TestTurnSpendNamesWhatIsNotPriced(t *testing.T) {
	const opus = `"claude-opus-5-5"`
	in := TurnUsage{Input: 1000}
	for _, c := range []spendCell{
		{name: "a listed model and another", lines: []string{spendCall(`"a"`, opus, `{"input_tokens":1000}`), spendUnlisted},
			source: CostLowerBound, cost: 0.003999, usage: TurnUsage{Input: 1007, Output: 9},
			models: []string{"claude-haiku-5-5", "claude-opus-5-5"}, note: "not priced: claude-haiku-5-5"},
		{name: "a 5-minute write", lines: []string{spendCall(`"a"`, opus, `{"input_tokens":1000,"cache_creation_input_tokens":5,`+
			`"cache_creation":{"ephemeral_5m_input_tokens":5}}`)},
			source: CostLowerBound, cost: 0.003999, usage: TurnUsage{Input: 1000, CacheWrite: 5, CacheWrite5m: 5},
			models: []string{"claude-opus-5-5"}, note: "not priced: 5-minute cache writes of claude-opus-5-5"},
		{name: "a write without its split", lines: []string{spendCall(`"a"`, opus, `{"input_tokens":1000,"cache_creation_input_tokens":5}`)},
			source: CostLowerBound, cost: 0.003999, usage: TurnUsage{Input: 1000, CacheWrite: 5},
			models: []string{"claude-opus-5-5"}, note: "not priced: cache writes of unknown lifetime of claude-opus-5-5"},
		{name: "a split larger than its write", lines: []string{spendCall(`"a"`, opus, `{"input_tokens":1000,"cache_creation_input_tokens":5,`+
			`"cache_creation":{"ephemeral_1h_input_tokens":900}}`)},
			source: CostLowerBound, cost: 0.003999, usage: TurnUsage{Input: 1000, CacheWrite: 5},
			models: []string{"claude-opus-5-5"}, note: "not priced: cache writes of unknown lifetime of claude-opus-5-5"},
		{name: "a call that names no model", lines: []string{spendCall(`"a"`, opus, `{"input_tokens":1000}`), spendCall(`"b"`, `""`, `{"input_tokens":1}`)},
			source: CostLowerBound, cost: 0.003999, usage: TurnUsage{Input: 1001}, models: []string{"claude-opus-5-5"},
			note: "not priced: a model without a usable name"},
		{name: "a name that is no model's", lines: []string{spendCall(`"a"`, opus, `{"input_tokens":1000}`), spendCall(`"b"`, `"x\n## Orders"`, `{"input_tokens":0}`)},
			source: CostLowerBound, cost: 0.003999, usage: in, models: []string{"claude-opus-5-5", "x\n## Orders"},
			note: "not priced: a model without a usable name"},
		{name: "only a call that names no model", lines: []string{spendCall(`"b"`, `null`, `{"input_tokens":1}`)},
			source: CostNotKnown, usage: TurnUsage{Input: 1}},
		{name: "two unlisted models", lines: []string{spendUnlisted, spendCall(`"b"`, `"other"`, `{"input_tokens":1}`)},
			source: CostNotKnown, usage: TurnUsage{Input: 8, Output: 9}, models: []string{"claude-haiku-5-5", "other"}},
	} {
		t.Run(c.name, func(t *testing.T) { c.check(t, readSpend(append([]string{streamInit}, c.lines...)...)) })
	}
}

// One call counts once, by its id: with the largest value of each kind when
// its events differ, and all events of a model without an id as one call.
func TestTurnSpendCountsACallOnce(t *testing.T) {
	const opus = `"claude-opus-5-5"`
	models := []string{"claude-opus-5-5"}
	for _, c := range []spendCell{
		{name: "different figures", lines: []string{spendCall(`"a"`, opus, `{"input_tokens":1000,"output_tokens":1}`),
			spendCall(`"a"`, opus, `{"input_tokens":10,"output_tokens":50}`)},
			source: CostLowerBound, cost: 0.004999, usage: TurnUsage{Input: 1000, Output: 50}, models: models},
		{name: "the id in another spelling", lines: []string{spendCall(`"ab"`, opus, `{"input_tokens":1000}`), spendCall(`"a\u0062"`, opus, `{"input_tokens":1000}`)},
			source: CostLowerBound, cost: 0.003999, usage: TurnUsage{Input: 1000}, models: models},
		{name: "no id", lines: []string{spendCall(`""`, opus, `{"input_tokens":1000}`), spendCall(`7`, opus, `{"input_tokens":400}`),
			`{"type":"assistant","message":{"model":"claude-opus-5-5","usage":{"input_tokens":900}}}`},
			source: CostLowerBound, cost: 0.003999, usage: TurnUsage{Input: 1000}, models: models},
		{name: "one id with two models", lines: []string{spendCall(`"a"`, opus, `{"input_tokens":1000}`), spendCall(`"a"`, `"other"`, `{"input_tokens":9000}`)},
			source: CostLowerBound, cost: 0.003999, usage: TurnUsage{Input: 1000}, models: models},
	} {
		t.Run(c.name, func(t *testing.T) { c.check(t, readSpend(append([]string{streamInit}, c.lines...)...)) })
	}
	// The first event of an id that carries usage sets the call's model and
	// figures; an earlier one without usage sets nothing.
	t.Run("the first event has no usage", func(t *testing.T) {
		bare := `{"type":"assistant","message":{"id":"a","model":"other"}}`
		spendCell{source: CostLowerBound, cost: 0.003999, usage: TurnUsage{Input: 1000}, models: models}.
			check(t, readSpend(streamInit, bare, spendCall(`"a"`, opus, `{"input_tokens":1000}`), spendCall(`"a"`, `"other"`, `{"input_tokens":9}`)))
	})
	// The largest value of every kind stands, in either order.
	large := spendCall(`"a"`, opus, `{"input_tokens":10,"output_tokens":20,"cache_read_input_tokens":30,`+
		`"cache_creation_input_tokens":90,"cache_creation":{"ephemeral_5m_input_tokens":40,"ephemeral_1h_input_tokens":50}}`)
	small := spendCall(`"a"`, opus, `{"input_tokens":1,"output_tokens":2,"cache_read_input_tokens":3,`+
		`"cache_creation_input_tokens":9,"cache_creation":{"ephemeral_5m_input_tokens":4,"ephemeral_1h_input_tokens":5}}`)
	want := TurnUsage{Input: 10, Output: 20, CacheRead: 30, CacheWrite: 90, CacheWrite5m: 40, CacheWrite1h: 50}
	for name, lines := range map[string][]string{"larger first": {large, small}, "larger last": {small, large}} {
		if res := readSpend(append([]string{streamInit}, lines...)...); res.Usage != want {
			t.Errorf("%s: %+v, want %+v", name, res.Usage, want)
		}
	}
}

// A usage value that is not a whole number in plain digits counts 0 for its
// kind of its call; the call's other kinds count.
func TestTurnSpendUnreadableValues(t *testing.T) {
	for name, v := range map[string]string{"null": `null`, "text": `"500"`, "negative": `-500`, "an object": `{"n":500}`,
		"a list": `[500]`, "true": `true`, "past a float": `1e999`, "an exponent": `1e3`, "a fraction": `1000.75`,
		"a fraction of zeros": `1000.0`, "a negative zero": `-0`, "too long to hold": `100000000000000000000000000000`} {
		t.Run(name, func(t *testing.T) {
			res := readSpend(streamInit, spendCall(`"a"`, `"claude-opus-5-5"`, `{"input_tokens":`+v+`,"output_tokens":100}`))
			spendCell{source: CostLowerBound, cost: 0.001999, usage: TurnUsage{Output: 100}, models: []string{"claude-opus-5-5"}}.check(t, res)
		})
	}
	// A usage that is no object is no usage: the call was seen, its usage
	// was not, even when the authentication is refused after it.
	for name, v := range map[string]string{"null": `null`, "text": `"x"`, "a number": `5`, "a list": `[]`} {
		t.Run("the whole usage is "+name, func(t *testing.T) {
			call := spendCall(`"a"`, `"claude-opus-5-5"`, v)
			want := spendCell{source: CostLowerBound, note: noUsageRead}
			want.check(t, readSpend(streamInit, call))
			want.check(t, readSpend(streamInit, call, spendAuthRetry))
		})
	}
	// The client's own message about an error is no call.
	spendCell{source: CostLowerBound, note: noUsageRead}.check(t, readSpend(streamInit, streamNoModel))
}

// Ten million tokens of one kind in one call is the most that counts; one
// more is no count and counts 0.
func TestTurnSpendIgnoresAnAbsurdTokenCount(t *testing.T) {
	const opus = `"claude-opus-5-5"`
	models := []string{"claude-opus-5-5"}
	spendCell{source: CostLowerBound, cost: 39.999999, usage: TurnUsage{Input: 10_000_000}, models: models}.
		check(t, readSpend(streamInit, spendCall(`"a"`, opus, `{"input_tokens":10000000}`)))
	for _, v := range []string{"10000001", "10000000.0000000001", "10000000.5", "1e7", "10000000.0", "9223372036854775807", "1e300"} {
		spendCell{source: CostLowerBound, usage: TurnUsage{}, models: models}.
			check(t, readSpend(streamInit, spendCall(`"a"`, opus, `{"input_tokens":`+v+`}`)))
	}
}

// The words of a turn's cost in the ledger. A lower bound is rounded down.
func TestCostWords(t *testing.T) {
	for _, c := range []struct {
		usd          float64
		source, note string
		want         string
	}{
		{0.316, CostLowerBound, "", "at least $0.31"},
		{0.009999, CostLowerBound, "", "at least $0.00"},
		{0.00999999999, CostLowerBound, "", "at least $0.00"},
		{0.01, CostLowerBound, "", "at least $0.01"},
		{12.05, CostLowerBound, "", "at least $12.05"},
		{0.29, CostLowerBound, "", "at least $0.29"},
		{0.31, CostLowerBound, "not priced: claude-haiku-5-5", "at least $0.31 (not priced: claude-haiku-5-5)"},
		{0, CostLowerBound, noUsageRead, "at least $0.00 (no call's usage was read)"},
		{2, CostNotKnown, "", "cost not known (counted as $2.00)"},
		{0, CostNoCall, "", "$0.00 (no model call)"},
		{0.316, CostPriceList, "", "$0.32"},
		{0.5, "", "", "$0.50"},
	} {
		if got := costWords(c.usd, c.source, c.note); got != c.want {
			t.Errorf("%v from %q: %q, want %q", c.usd, c.source, got, c.want)
		}
	}
}

// A lower bound is only ever rounded down, from the stream to the record,
// the ledger's line and the report: the tokens below cost a hair under a
// whole cent, a whole cent and a millionth over one.
func TestTurnSpendRoundsALowerBoundDown(t *testing.T) {
	for _, c := range []struct {
		name, usage, words string
		cost               float64
	}{
		{"a hair under a cent", `{"input_tokens":3,"output_tokens":1,"cache_read_input_tokens":49839}`, "at least $0.00", 0.009999},
		{"a whole cent", `{"input_tokens":2500}`, "at least $0.00", 0.009999},
		{"over a cent", `{"input_tokens":2500,"cache_read_input_tokens":6}`, "at least $0.01", 0.010001},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newLoopEnv(t)
			e.host.attempt = &memberAttempt{ID: "att-1", State: "running", Phase: "working", Task: TaskRef{TaskID: "task-1"}}
			e.host.pending = []PendingMessage{msg("m1", "message")}
			e.next = func(TurnSpec, *fakeHost) TurnResult {
				res := readSpend(streamInit, spendCall(`"a"`, `"claude-opus-5-5"`, c.usage))
				res.Outcome = TurnStopped
				return res
			}
			e.tick(t)
			recs, ledger := e.records(t), readLedger(e.home, "att-1")
			if len(recs) != 1 || len(ledger) != 1 || len(e.host.reports) != 1 {
				t.Fatalf("one turn: records %+v, ledger %+v, reports %+v", recs, ledger, e.host.reports)
			}
			if recs[0].CostUSD != c.cost || e.host.reports[0].CostUSD != c.cost {
				t.Errorf("recorded %v, reported %v, want %v", recs[0].CostUSD, e.host.reports[0].CostUSD, c.cost)
			}
			if line := ledgerLine(ledger[0]); !strings.HasSuffix(strings.SplitN(line, ", head", 2)[0], " step(s), "+c.words) {
				t.Errorf("the ledger's line %q does not say %q", line, c.words)
			}
		})
	}
}

// Against exact whole-number arithmetic, a recorded lower bound is at most
// the exact sum and less than two millionths below it, also for sums far
// larger than a turn's, and its words are its whole cents.
func TestRoundDownNeverExceedsTheExactSum(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for range 200_000 {
		scale := int64(1) << rng.IntN(24)
		n := func() int64 { return rng.Int64N(min(scale, maxCallTokens) + 1) }
		u := TurnUsage{Input: n(), Output: n(), CacheRead: n(), CacheWrite1h: n()}
		u.CacheWrite = u.CacheWrite1h
		// Tenths of a millionth: 4, 20, 0.20 and 8 USD per million tokens.
		exact := u.Input*40 + u.Output*200 + u.CacheRead*2 + u.CacheWrite1h*80
		usd, _ := listSum("claude-opus-5-5", u)
		micros := wholeMicros(roundDown(usd))
		if micros*10 > exact || exact-micros*10 >= 20 {
			t.Fatalf("%+v: %d millionths recorded, the exact sum is %d tenths of one", u, micros, exact)
		}
		if got, want := costWords(roundDown(usd), CostLowerBound, ""), fmt.Sprintf("at least $%d.%02d", micros/1_000_000,
			micros/10_000%100); got != want {
			t.Fatalf("%+v: %q, want %q", u, got, want)
		}
	}
}

// What the loop does with such a turn: the record, the ledger, the brief of
// the next turn, the day's and the attempt's spend and the report to
// aicrewd carry the cost with its source, and the budget check counts a
// cost that is not known as the turn's budget, a turn whose usage was not
// read as 0.
func TestTurnLoopCountsATurnWithoutAResult(t *testing.T) {
	for _, c := range []struct {
		name    string
		res     TurnResult
		words   string
		list    string
		blocked bool
	}{
		{"a lower bound", TurnResult{CostSource: CostLowerBound, CostUSD: 1.5, CostNote: "not priced: other",
			Models: []string{"claude-opus-5-5", "other"}}, "at least $1.50 (not priced: other)", PriceListVersion, true},
		{"not known", TurnResult{CostSource: CostNotKnown, CostUSD: 2, Models: []string{"other"}},
			"cost not known (counted as $2.00)", "", true},
		{"no usage read", TurnResult{CostSource: CostLowerBound, CostNote: noUsageRead},
			"at least $0.00 (no call's usage was read)", "", false},
		{"no call", TurnResult{CostSource: CostNoCall}, "$0.00 (no model call)", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newLoopEnv(t)
			e.acks = true
			writeAgentDoc(t, e.home, map[string]any{"turns": map[string]any{"attempt_budget_usd": 1}})
			e.host.attempt = &memberAttempt{ID: "att-1", State: "running", Phase: "working", Task: TaskRef{TaskID: "task-1"}}
			e.host.pending = []PendingMessage{msg("m1", "message")}
			c.res.Outcome, c.res.Error = TurnStopped, "the turn's time limit (30m0s) passed"
			e.next = func(TurnSpec, *fakeHost) TurnResult { e.host.steps++; return c.res }
			e.tick(t)
			recs, ledger := e.records(t), readLedger(e.home, "att-1")
			if len(recs) != 1 || len(ledger) != 1 || len(e.host.reports) != 1 {
				t.Fatalf("one turn: records %+v, ledger %+v, reports %+v", recs, ledger, e.host.reports)
			}
			if r := recs[0]; r.CostUSD != c.res.CostUSD || r.CostSource != c.res.CostSource || r.CostNote != c.res.CostNote ||
				r.PriceList != c.list {
				t.Errorf("the record: %+v", r)
			}
			if got := ledgerLine(ledger[0]); !strings.Contains(got, " step(s), "+c.words) {
				t.Errorf("the ledger's line %q does not say %q", got, c.words)
			}
			if r := e.host.reports[0]; r.CostUSD != c.res.CostUSD || r.CostSource != c.res.CostSource || r.AttemptID != "att-1" {
				t.Errorf("the report: %+v", r)
			}
			st := readTurnState(e.home)
			if st.Days[dayOf(e.clock)] != c.res.CostUSD || st.Attempts["att-1"].CostUSD != c.res.CostUSD {
				t.Errorf("the spend: days %v, attempt %+v, want %v", st.Days, st.Attempts["att-1"], c.res.CostUSD)
			}
			e.tick(t)
			if blocked := len(e.specs) == 1; blocked != c.blocked {
				t.Fatalf("%d turns after a second tick, want the budget to stop it: %v", len(e.specs), c.blocked)
			}
			if !c.blocked && !strings.Contains(e.specs[1].Prompt, c.words) {
				t.Errorf("the next brief does not say %q:\n%s", c.words, e.specs[1].Prompt)
			}
		})
	}
}
