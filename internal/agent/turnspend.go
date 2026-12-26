package agent

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// What a turn spent when it ended without the client's final result (task
// 01a2b159-0a53). The usage of each model call is in the stream's assistant
// events: one event per content block, all with the call's id and the same
// usage, so a call counts once per id. The input and cache tokens are then
// the result's own; the output tokens are a value from the start of the
// answer, too low and never too high. The sum is a lower bound.

// The cost sources of a turn without a final result. aicrewd takes them as
// any other source and names them in a budget's hold (internal/store/turns.go).
const (
	// CostLowerBound: the turn cost at least this.
	CostLowerBound = "lower_bound"
	// CostNotKnown: the turn made calls and no model of them is in the
	// price list. The cost is the turn's budget, counted in its place.
	CostNotKnown = "not_known"
	// CostNoCall: the client made no model call; the cost is 0.
	CostNoCall = "no_call"
)

// noUsageRead is the note of a turn whose client started, and of which no
// call's usage was read.
const noUsageRead = "no call's usage was read"

// maxCallTokens bounds one kind of token of one call, far above any model's
// context: a larger value is not a count.
const maxCallTokens = 10_000_000

// turnSpend collects the usage of a turn's model calls.
type turnSpend struct {
	// started: the client reached its init event or a model call.
	started bool
	// called: a model call was seen, with or without its usage.
	called bool
	calls  map[string]modelCall
}

// modelCall is one model call, kept by its id. The calls of a model that
// carry no id count as one.
type modelCall struct {
	model string
	usage TurnUsage
}

// read takes one line of the stream, an event of type system/init or
// assistant. It decodes leniently and on its own: a value that is not what
// it should be costs that value, never the event.
func (s *turnSpend) read(ev streamEvent, line []byte) {
	switch {
	case ev.Type == "system" && ev.Subtype == "init":
		s.started = true
		return
	case ev.Type != "assistant":
		return
	}
	var event struct {
		Message struct {
			ID    string          `json:"id"`
			Model string          `json:"model"`
			Usage json.RawMessage `json:"usage"`
		} `json:"message"`
	}
	_ = json.Unmarshal(line, &event)
	m := event.Message
	if m.Model == syntheticModel {
		return
	}
	s.started, s.called = true, true
	usage := object(m.Usage)
	if usage == nil {
		return
	}
	split := object(usage["cache_creation"])
	u := TurnUsage{
		Input:        tokenCount(usage["input_tokens"]),
		Output:       tokenCount(usage["output_tokens"]),
		CacheRead:    tokenCount(usage["cache_read_input_tokens"]),
		CacheWrite:   tokenCount(usage["cache_creation_input_tokens"]),
		CacheWrite5m: tokenCount(split["ephemeral_5m_input_tokens"]),
		CacheWrite1h: tokenCount(split["ephemeral_1h_input_tokens"]),
	}
	if s.calls == nil {
		s.calls = map[string]modelCall{}
	}
	key := "id " + m.ID
	if m.ID == "" {
		key = "model " + m.Model
	}
	prev, seen := s.calls[key]
	if seen && prev.model != m.Model {
		return // one call has one model: the first event's stands
	}
	have := prev.usage
	s.calls[key] = modelCall{model: m.Model, usage: TurnUsage{
		Input:        max(have.Input, u.Input),
		Output:       max(have.Output, u.Output),
		CacheRead:    max(have.CacheRead, u.CacheRead),
		CacheWrite:   max(have.CacheWrite, u.CacheWrite),
		CacheWrite5m: max(have.CacheWrite5m, u.CacheWrite5m),
		CacheWrite1h: max(have.CacheWrite1h, u.CacheWrite1h),
	}}
}

// object is raw's fields, nil when raw is not an object.
func object(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

// tokenCount is raw as a count of tokens: a whole number in plain decimal
// digits, at most maxCallTokens. Anything else, such as a value that is
// absent or has a sign, a fraction or an exponent, counts 0, so a sum stays
// a lower bound.
func tokenCount(raw json.RawMessage) int64 {
	n, err := strconv.ParseUint(string(raw), 10, 64)
	if err != nil || n > maxCallTokens {
		return 0
	}
	return int64(n)
}

// into sets res's usage, models and cost to what the calls read say, for a
// turn without a final result. refused: the provider refused the client's
// authentication, so a turn in which no call was seen made none.
func (s *turnSpend) into(res *TurnResult, refused bool) {
	switch {
	case !s.called && (refused || !s.started):
		res.CostSource = CostNoCall
		return
	case len(s.calls) == 0:
		res.CostSource, res.CostNote = CostLowerBound, noUsageRead
		return
	}
	models := map[string]TurnUsage{}
	for _, c := range s.calls {
		u := c.usage
		// A write whose lifetimes do not add up to it has no known split.
		if u.CacheWrite != u.CacheWrite5m+u.CacheWrite1h {
			u.CacheWrite5m, u.CacheWrite1h = 0, 0
		}
		models[c.model] = models[c.model].plus(u)
		res.Usage = res.Usage.plus(u)
	}
	listed := false
	var unpriced []string
	for model, u := range models {
		if model != "" {
			res.Models = append(res.Models, model)
		}
		if _, ok := PriceList[model]; !ok {
			unpriced = append(unpriced, modelWords(model))
			continue
		}
		listed = true
		usd, kinds := listSum(model, u)
		res.CostUSD += usd
		for _, k := range kinds {
			unpriced = append(unpriced, k+" of "+model)
		}
	}
	slices.Sort(res.Models)
	if !listed {
		res.CostUSD, res.CostSource = 0, CostNotKnown
		return
	}
	res.CostUSD, res.CostSource = roundDown(res.CostUSD), CostLowerBound
	if len(unpriced) > 0 {
		slices.Sort(unpriced)
		res.CostNote = "not priced: " + strings.Join(slices.Compact(unpriced), ", ")
	}
}

// modelWords names a model outside the price list. The name comes from the
// stream and goes into a brief, so only a name of a model's shape is
// repeated.
func modelWords(model string) string {
	if !modelShape.MatchString(model) {
		return "a model without a usable name"
	}
	return model
}

func (u TurnUsage) plus(o TurnUsage) TurnUsage {
	return TurnUsage{Input: u.Input + o.Input, Output: u.Output + o.Output, CacheRead: u.CacheRead + o.CacheRead,
		CacheWrite: u.CacheWrite + o.CacheWrite, CacheWrite5m: u.CacheWrite5m + o.CacheWrite5m,
		CacheWrite1h: u.CacheWrite1h + o.CacheWrite1h}
}

// roundDown is usd, a sum of floats, as a lower bound is recorded: in whole
// millionths of a dollar and never above the exact sum. The margin is far
// larger than the sum's error, which grows with the sum, so an exact whole
// millionth may be recorded one lower.
func roundDown(usd float64) float64 {
	micros := usd * 1e6
	return max(0, math.Floor(micros-1e-6-micros*1e-12)) / 1e6
}

// wholeMicros is the most whole millionths of a dollar that are not above
// usd.
func wholeMicros(usd float64) int64 {
	n := int64(usd*1e6) + 1
	for float64(n)/1e6 > usd {
		n--
	}
	return n
}

// costWords is a turn's cost as a ledger line says it. A lower bound is
// rounded down to the cent: rounded up it would be false.
func costWords(usd float64, source, note string) string {
	switch source {
	case CostLowerBound:
		cents := wholeMicros(usd) / 10_000
		s := fmt.Sprintf("at least $%d.%02d", cents/100, cents%100)
		if note != "" {
			s += " (" + note + ")"
		}
		return s
	case CostNotKnown:
		return fmt.Sprintf("cost not known (counted as $%.2f)", usd)
	case CostNoCall:
		return "$0.00 (no model call)"
	}
	return fmt.Sprintf("$%.2f", usd)
}
