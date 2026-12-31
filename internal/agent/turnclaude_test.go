package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeTurnEnv makes the test binary a fake Claude Code turn: it records its
// arguments, working directory and whole standard input in the file the variable
// names, prints the file named by fakeTurnStreamEnv as its stream, and then
// sleeps for fakeTurnSleepEnv and exits with fakeTurnExitEnv.
const (
	fakeTurnEnv       = "AICREW_FAKE_TURN_LOG"
	fakeTurnStreamEnv = "AICREW_FAKE_TURN_STREAM"
	fakeTurnSleepEnv  = "AICREW_FAKE_TURN_SLEEP"
	fakeTurnExitEnv   = "AICREW_FAKE_TURN_EXIT"
)

func fakeTurnMain() int {
	wd, _ := os.Getwd()
	in, _ := io.ReadAll(os.Stdin)
	rec, _ := json.Marshal(map[string]any{"args": os.Args[1:], "dir": wd, "stdin": string(in)})
	_ = os.WriteFile(os.Getenv(fakeTurnEnv), rec, 0o600)
	if f, err := os.OpenFile(os.Getenv(fakeTurnEnv)+".calls", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		_, _ = f.WriteString("call\n") // how often the client was run
		f.Close()
	}
	if log := os.Getenv(fakeTurnTempEnv); log != "" {
		// The turn runs a command, as a client runs one of its tools.
		if self, err := os.Executable(); err != nil || exec.Command(self, "temp-helper", log).Run() != nil {
			return 9
		}
	}
	if b, err := os.ReadFile(os.Getenv(fakeTurnStreamEnv)); err == nil {
		os.Stdout.Write(b)
	}
	if d, err := time.ParseDuration(os.Getenv(fakeTurnSleepEnv)); err == nil {
		time.Sleep(d)
	}
	if os.Getenv(fakeTurnExitEnv) == "1" {
		return 1
	}
	return 0
}

const (
	streamInit    = `{"type":"system","subtype":"init","session_id":"s","permissionMode":"dontAsk"}`
	streamCall    = `{"type":"assistant","message":{"model":"m","usage":{"input_tokens":10,"cache_read_input_tokens":690,"cache_creation_input_tokens":300}}}`
	streamAllowed = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1800000000,"rateLimitType":"five_hour"}}`
	streamSuccess = `{"type":"result","subtype":"success","is_error":false,"result":"Read the inbox and acknowledged one message.",` +
		`"total_cost_usd":0.25,"usage":{"input_tokens":12,"output_tokens":40,"cache_read_input_tokens":700,"cache_creation_input_tokens":300},` +
		`"modelUsage":{"m":{"contextWindow":10000,"costBasis":"list"}},"permission_denials":[{"tool_name":"Bash"},{"tool_name":"Write"}]}`
)

// Claude Code 2.1.310's answer to a model its provider does not serve: its
// own message, then a 404 result, with no model call.
const (
	streamNoModel = `{"type":"assistant","message":{"model":"<synthetic>","usage":{"input_tokens":0}},` +
		`"error":"model_not_found"}`
	streamNoModelResult = `{"type":"result","subtype":"success","is_error":true,"api_error_status":404,` +
		`"terminal_reason":"api_error","total_cost_usd":0,"result":"There's an issue with the selected model (x)."}`
)

func stream(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

// A turn's stream gives its outcome: a normal end, a spent budget, a
// refused key, a provider limit with its reset time, any other error; and
// the usage, cost, denials and the share of the context window its last
// model call used. The first authentication retry ends the turn at once.
func TestReadTurnStream(t *testing.T) {
	read := func(s string) (TurnResult, int) {
		aborts := 0
		return ReadTurnStream(strings.NewReader(s), func() { aborts++ }), aborts
	}
	res, _ := read(stream(streamInit, "not json", streamCall, streamAllowed, streamSuccess))
	if res.Outcome != TurnFinished || res.ClientTotalUSD != 0.25 || res.CostUSD != 0 || res.CostSource != CostClientTotal ||
		!slices.Equal(res.Models, []string{"m"}) || res.Usage.Output != 40 || res.Usage.CacheRead != 700 ||
		!slices.Equal(res.Denials, []string{"Bash", "Write"}) || res.Context != 0.1 || res.CostBasis != "list" ||
		res.Summary != "Read the inbox and acknowledged one message." {
		t.Fatalf("a finished turn: %+v", res)
	}
	res, _ = read(stream(`{"type":"result","subtype":"error_max_budget_usd","is_error":true,"terminal_reason":"budget_exhausted","total_cost_usd":2.1}`))
	if res.Outcome != TurnLimitReached || res.LimitKind != "budget" || res.ClientTotalUSD != 2.1 || res.CostSource != CostClientTotal {
		t.Errorf("a spent budget: %+v", res)
	}
	res, _ = read(stream(`{"type":"result","subtype":"success","is_error":true,"api_error_status":401,"result":"Invalid API key"}`))
	if res.Outcome != TurnNeedsLogin {
		t.Errorf("a refused key: %+v", res)
	}
	res, aborts := read(stream(streamInit,
		`{"type":"system","subtype":"api_retry","error_status":401,"error":"authentication_failed","attempt":1,"max_retries":10}`,
		`{"type":"system","subtype":"api_retry","error_status":401,"error":"authentication_failed","attempt":2,"max_retries":10}`))
	if res.Outcome != TurnNeedsLogin || aborts != 1 {
		t.Errorf("an authentication retry: %+v, %d aborts", res, aborts)
	}
	res, _ = read(stream(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1900000000}}`,
		`{"type":"result","subtype":"success","is_error":true,"api_error_status":429}`))
	if res.Outcome != TurnLimitReached || res.LimitKind != "provider" || !res.ResetAt.Equal(time.Unix(1900000000, 0)) {
		t.Errorf("a provider limit: %+v", res)
	}
	readRateLimitCells(t)
	res, _ = read(stream(`{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["boom"]}`))
	if res.Outcome != TurnFailed || !strings.Contains(res.Error, "boom") {
		t.Errorf("an error: %+v", res)
	}
	res, _ = read(stream(streamInit, streamNoModel, streamNoModelResult))
	if res.Outcome != TurnModelUnavailable || len(res.Models) != 0 {
		t.Errorf("a model the provider does not serve: %+v", res)
	}
	res, _ = read(stream(`{"type":"result","subtype":"success","is_error":true,"api_error_status":404}`))
	if res.Outcome != TurnModelUnavailable {
		t.Errorf("a 404 result: %+v", res)
	}
	if res, _ = read(stream(streamInit)); res.Outcome != "" {
		t.Errorf("a stream without a result: %+v", res)
	}
}

// A turn runs Claude Code headless in the home: -p with the prompt on
// standard input, then closed, stream-json, dontAsk without prompts, the
// managed per-turn settings, a fresh conversation, the model and the turn
// budget; never a dangerous flag or a resume. Its time limit stops it, and a
// client that exits without a result fails.
func TestRunClaudeTurn(t *testing.T) {
	home := t.TempDir()
	dir := t.TempDir()
	logf, streamf := filepath.Join(dir, "args.json"), filepath.Join(dir, "stream.jsonl")
	os.WriteFile(streamf, []byte(stream(streamInit, streamCall, streamSuccess)), 0o600)
	self, _ := os.Executable()
	env := append(os.Environ(), fakeTurnEnv+"="+logf, fakeTurnStreamEnv+"="+streamf)
	prompt := TurnPrompt("Attempt att-1: running/working.\n\n## Who and where\n\n- Role: worker.\n")
	spec := TurnSpec{Client: self, Home: home, Env: env, Prompt: prompt,
		Conversation: "11111111-2222-4333-8444-555555555555", Model: "haiku", BudgetUSD: 2, Timeout: hangGuard}
	var transcript strings.Builder
	spec.Transcript = &transcript
	res := RunClaudeTurn(context.Background(), spec)
	spec.Transcript = nil
	if !strings.Contains(transcript.String(), `"subtype":"success"`) || !strings.Contains(transcript.String(), `"type":"assistant"`) {
		t.Errorf("the transcript holds %q", transcript.String())
	}
	var got struct {
		Args  []string `json:"args"`
		Dir   string   `json:"dir"`
		Stdin string   `json:"stdin"`
	}
	raw, _ := os.ReadFile(logf)
	if err := json.Unmarshal(raw, &got); err != nil || res.Outcome != TurnFinished {
		t.Fatalf("the turn: %+v %s", res, raw)
	}
	want := []string{"-p", "--output-format", "stream-json", "--verbose", "--permission-mode",
		"dontAsk", "--permission-prompts", "none", "--settings", TurnSettingsFile, "--session-id", spec.Conversation,
		"--model", "haiku", "--max-budget-usd", "2.00"}
	if !slices.Equal(got.Args, want) || got.Stdin != prompt {
		t.Fatalf("args %q, stdin %q", got.Args, got.Stdin)
	}
	if a, _ := filepath.EvalSymlinks(got.Dir); a != mustEval(t, home) {
		t.Errorf("the turn ran in %s, not the home", got.Dir)
	}
	for _, a := range ClaudeTurnArgs(spec) {
		if strings.Contains(a, "dangerously") || strings.Contains(a, "bypass") || a == "--fallback-model" || a == "--resume" {
			t.Errorf("a dangerous argument: %s", a)
		}
	}
	// The fake sleeps twice the hang guard, so only the turn's stop at its
	// limit ends it before the guard.
	spec.Env = append(env, fakeTurnSleepEnv+"="+(2*hangGuard).String())
	spec.Timeout = 300 * time.Millisecond
	if res := runTurnBounded(t, context.Background(), spec); res.Outcome != TurnStopped || res.LoopStopping {
		t.Errorf("a turn past its limit: %+v", res)
	}
	// The parent's cancellation is the loop stopping, not the turn's limit.
	// It comes once the fake has started, which it marks by writing a log
	// of its own that no earlier turn wrote.
	startedLog := filepath.Join(dir, "started.json")
	spec.Env = append(env, fakeTurnSleepEnv+"="+(2*hangGuard).String(), fakeTurnEnv+"="+startedLog)
	spec.Timeout = 2 * hangGuard
	cctx, cancel := context.WithCancel(context.Background())
	go func() {
		defer cancel()
		for deadline := time.Now().Add(hangGuard); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(startedLog); err == nil {
				return
			}
		}
	}()
	res = runTurnBounded(t, cctx, spec)
	if _, err := os.Stat(startedLog); err != nil {
		t.Fatal("the fake turn never started")
	}
	if res.Outcome != TurnStopped || !res.LoopStopping {
		t.Errorf("a turn whose loop is stopping: %+v", res)
	}
	os.WriteFile(streamf, []byte(stream(streamInit, streamNoModel, streamNoModelResult)), 0o600)
	spec.Env, spec.Timeout = append(env, fakeTurnExitEnv+"=1"), hangGuard
	if res := RunClaudeTurn(context.Background(), spec); res.Outcome != TurnModelUnavailable ||
		!strings.Contains(res.Error, `"haiku"`) || !strings.Contains(res.Error, "turns.model") {
		t.Errorf("a turn whose model is not served: %+v", res)
	}
	os.WriteFile(streamf, []byte(stream(streamInit)), 0o600)
	if res := RunClaudeTurn(context.Background(), spec); res.Outcome != TurnFailed || !strings.Contains(res.Error, "without a result") {
		t.Errorf("a client that exits without a result: %+v", res)
	}
}

func mustEval(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// A turn's own cost comes from its usage at the price list's prices when it
// used one priced model, whatever the running totals say. The figures are
// the last worker turn of the #154 cycle: its usage is its own, while
// total_cost_usd and modelUsage are the conversation's running totals, and
// the price list reproduces the totals' difference, $7.6582612 - $7.5250528.
// runTurnBounded runs the turn and fails t when it has not returned within
// the hang guard.
func runTurnBounded(t *testing.T, ctx context.Context, spec TurnSpec) TurnResult {
	t.Helper()
	ran := make(chan TurnResult, 1)
	go func() { ran <- RunClaudeTurn(ctx, spec) }()
	select {
	case res := <-ran:
		return res
	case <-time.After(hangGuard):
		t.Fatal("the turn was not stopped")
		return TurnResult{}
	}
}

func TestReadTurnStreamPricesTheTurn(t *testing.T) {
	result := `{"type":"result","subtype":"success","is_error":false,"result":"Nothing changed.","total_cost_usd":7.6582612,` +
		`"usage":{"input_tokens":6,"output_tokens":554,"cache_read_input_tokens":511322,"cache_creation_input_tokens":2480,` +
		`"cache_creation":{"ephemeral_1h_input_tokens":2480,"ephemeral_5m_input_tokens":0}},` +
		`"modelUsage":{"claude-opus-5-5":{"inputTokens":234,"outputTokens":41388,"cacheReadInputTokens":13447146,` +
		`"cacheCreationInputTokens":517517,"costUSD":7.6582612,"contextWindow":1000000,"costBasis":"list"}}}`
	call := `{"type":"assistant","message":{"model":"claude-opus-5-5","usage":{"input_tokens":3}}}`
	res := ReadTurnStream(strings.NewReader(stream(call, call, result)), func() {})
	if res.CostSource != CostPriceList || math.Abs(res.CostUSD-(7.6582612-7.5250528)) > 1e-6 ||
		res.ClientTotalUSD != 7.6582612 || res.Usage.CacheWrite1h != 2480 || res.Usage.CacheWrite5m != 0 ||
		!slices.Equal(res.Models, []string{"claude-opus-5-5"}) {
		t.Fatalf("the turn's own cost: %+v", res)
	}

	// The models are the turn's own calls', not modelUsage's, which names
	// every model of the conversation so far: a resumed turn on one priced
	// model is priced even after an earlier turn used another.
	resumed := `{"type":"result","subtype":"success","total_cost_usd":9,"usage":{"input_tokens":1000},` +
		`"modelUsage":{"claude-opus-5-5":{},"claude-earlier":{}}}`
	res = ReadTurnStream(strings.NewReader(stream(call, resumed)), func() {})
	if !slices.Equal(res.Models, []string{"claude-opus-5-5"}) || res.CostSource != CostPriceList || res.CostUSD != 0.004 {
		t.Fatalf("a resumed turn on one model after another: %+v", res)
	}

	// A turn with a result is rounded to the nearest millionth, here up: its
	// tokens cost 0.0099998.
	near := `{"type":"result","subtype":"success","usage":{"input_tokens":3,"output_tokens":1,"cache_read_input_tokens":49839}}`
	res = ReadTurnStream(strings.NewReader(stream(call, near)), func() {})
	if res.CostSource != CostPriceList || res.CostUSD != 0.01 {
		t.Fatalf("a result near a millionth: %+v", res)
	}

	// Without the cache-write split, or with a model the list does not
	// price, or with two models in the turn's own calls, or with no call
	// naming a model, the list does not price the turn.
	other := `{"type":"assistant","message":{"model":"other"}}`
	for name, lines := range map[string][]string{
		"no split": {call, `{"type":"result","subtype":"success","total_cost_usd":1,` +
			`"usage":{"input_tokens":1,"cache_creation_input_tokens":5},"modelUsage":{"claude-opus-5-5":{}}}`},
		"unpriced model": {other, `{"type":"result","subtype":"success","total_cost_usd":1,"usage":{"input_tokens":1},"modelUsage":{"other":{}}}`},
		"two models": {call, other, `{"type":"result","subtype":"success","total_cost_usd":1,"usage":{"input_tokens":1},` +
			`"modelUsage":{"claude-opus-5-5":{},"other":{}}}`},
		"a 5-minute write": {call, `{"type":"result","subtype":"success","total_cost_usd":1,"usage":{"input_tokens":1,` +
			`"cache_creation_input_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":5}},"modelUsage":{"claude-opus-5-5":{}}}`},
		"no call": {`{"type":"result","subtype":"success","total_cost_usd":1,"usage":{"input_tokens":1},"modelUsage":{"claude-opus-5-5":{}}}`},
	} {
		res := ReadTurnStream(strings.NewReader(stream(lines...)), func() {})
		if res.CostSource != CostClientTotal || res.CostUSD != 0 || res.ClientTotalUSD != 1 {
			t.Errorf("%s: %+v", name, res)
		}
	}
}

// aimem 0.10.14's refusal of a comment whose prose breaks the writing rule,
// as its MCP tool returns it (aimem internal/mcp/tasks_test.go at v0.10.14):
// a tool result, which the client hands to the model.
const (
	streamComment = `{"type":"assistant","message":{"model":"m","usage":{"input_tokens":10},"content":[{"type":"tool_use",` +
		`"id":"t1","name":"mcp__aimem__add_task_comment","input":{"id":"task-1","body":"CI409 SUCCESS99s","idempotency_key":"c1"}}]}}`
	streamUnreadable = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,` +
		`"content":"error: unreadable_text: body: the text is not readable prose (words and numbers joined together at \"CI409\"). ` +
		`The rule: \"The rule\" in docs/WRITING-PERSISTED-TEXT.md (the writing_rule tool returns it). Decided by the filter alone. ` +
		`Next: Separate the words from the numbers and write the sentence out, for example \"run 409 succeeded in 99 seconds\" ` +
		`instead of \"run409 SUCCESS99s\"."}]}}`
	streamRewritten = `{"type":"assistant","message":{"model":"m","usage":{"input_tokens":12},"content":[{"type":"tool_use",` +
		`"id":"t2","name":"mcp__aimem__add_task_comment","input":{"id":"task-1","body":"CI run 409 succeeded in 99 seconds.","idempotency_key":"c2"}}]}}`
	streamCommented = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2",` +
		`"content":"{\"id\":\"comment-2\",\"task_id\":\"task-1\"}"}]}}`
	streamCorrected = `{"type":"result","subtype":"success","is_error":false,"result":"Rewrote the refused comment and sent it again.",` +
		`"total_cost_usd":0.05,"usage":{"input_tokens":22,"output_tokens":30}}`
)

// A write aimem refuses with unreadable_text is a tool result the model
// corrects in the same turn: the turn that rewrote and sent it again
// finished, with no error and nothing denied (01a17698-f6c3).
func TestReadTurnStreamRefusedWriteIsNoFailure(t *testing.T) {
	res := ReadTurnStream(strings.NewReader(stream(streamInit, streamComment, streamUnreadable, streamRewritten,
		streamCommented, streamCorrected)), func() { t.Error("the turn was aborted") })
	if res.Outcome != TurnFinished || res.Error != "" || len(res.Denials) != 0 || res.LimitKind != "" {
		t.Fatalf("a turn that corrected a refused write: %+v", res)
	}
}

// The rate-limit events, in the shape a member's turn recorded with Claude
// Code 2.1.286 (top-level status, resetsAt, rateLimitType, the overage
// fields and unifiedWindows), with the statuses Claude Code 2.1.337's
// event schema names: allowed, allowed_warning (past a warning threshold)
// and rejected (at or past the limit).
func rateLimitEvent(status, window string, resetsAt int64) string {
	reset := ""
	if resetsAt > 0 {
		reset = fmt.Sprintf(`"resetsAt":%d,`, resetsAt)
	}
	return fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"status":%q,%s"rateLimitType":%q,`+
		`"overageStatus":"rejected","overageDisabledReason":"org_level_disabled","isUsingOverage":false,`+
		`"unifiedWindows":{%q:{"utilization":0.92,%s"status":%q}}}}`, status, reset, window, window, reset, status)
}

// Only a rejected event, or a result answered 429, is the provider's limit,
// and its reset time is the rejecting event's own.
func readRateLimitCells(t *testing.T) {
	t.Helper()
	const (
		weekReset = 1900000000
		hourReset = 1800000000
	)
	failed := `{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["boom"]}`
	refused := `{"type":"result","subtype":"success","is_error":true,"api_error_status":429}`
	for _, c := range []struct {
		name    string
		lines   []string
		outcome string
		reset   int64
	}{
		{"a warning, then a failure", []string{rateLimitEvent("allowed_warning", "seven_day", weekReset), failed}, TurnFailed, 0},
		{"a warning, then a finished turn", []string{rateLimitEvent("allowed_warning", "seven_day", weekReset), streamSuccess},
			TurnFinished, 0},
		{"allowed with the overage rejected, then a failure",
			[]string{rateLimitEvent("allowed", "seven_day", weekReset), failed}, TurnFailed, 0},
		{"a warning, then a 429 with no rejected event",
			[]string{rateLimitEvent("allowed_warning", "seven_day", weekReset), refused}, TurnLimitReached, 0},
		{"a 429 with no event", []string{refused}, TurnLimitReached, 0},
		{"rejected, then a failure", []string{rateLimitEvent("rejected", "five_hour", hourReset), failed}, TurnLimitReached,
			hourReset},
		{"a warning of one window, then another rejected",
			[]string{rateLimitEvent("allowed_warning", "seven_day", weekReset), rateLimitEvent("rejected", "five_hour", hourReset),
				refused}, TurnLimitReached, hourReset},
		{"a warning with a reset, then rejected without one",
			[]string{rateLimitEvent("allowed_warning", "seven_day", weekReset), rateLimitEvent("rejected", "five_hour", 0), failed},
			TurnLimitReached, 0},
		{"rejected, then allowed again, then a failure",
			[]string{rateLimitEvent("rejected", "five_hour", hourReset), rateLimitEvent("allowed", "five_hour", hourReset), failed},
			TurnFailed, 0},
	} {
		res := ReadTurnStream(strings.NewReader(stream(c.lines...)), func() {})
		wantKind := ""
		if c.outcome == TurnLimitReached {
			wantKind = "provider"
		}
		wantReset := time.Time{}
		if c.reset > 0 {
			wantReset = time.Unix(c.reset, 0).UTC()
		}
		if res.Outcome != c.outcome || res.LimitKind != wantKind || !res.ResetAt.Equal(wantReset) {
			t.Errorf("%s: %s/%s reset %s, want %s/%s reset %s", c.name, res.Outcome, res.LimitKind, res.ResetAt, c.outcome,
				wantKind, wantReset)
		}
	}
}
