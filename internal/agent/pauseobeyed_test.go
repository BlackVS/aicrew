package agent

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// The pause a member obeys (aicrew task 01a28a37-d681): a tick that reads a
// pause reports it, in the normal branch and in a backoff; a tick that reads
// none reports nothing; a turn running when the pause comes is not
// reported until the next tick; a report that fails changes nothing but
// the log. The rows are those of the task's table (comment 1030).
func TestTurnLoopReportsTheObeyedPause(t *testing.T) {
	p1 := time.Date(2026, 12, 19, 10, 0, 0, 123456789, time.UTC)
	obeyed := func(e *loopEnv) []time.Time {
		e.host.mu.Lock()
		defer e.host.mu.Unlock()
		return append([]time.Time(nil), e.host.obeyed...)
	}

	t.Run("between turns", func(t *testing.T) {
		e := newLoopEnv(t)
		e.host.pending = []PendingMessage{msg("m1", "message")}
		e.host.paused = &PauseNote{Reason: "upgrade", PausedAt: p1}
		e.tick(t)
		e.tick(t)
		if got := obeyed(e); len(e.specs) != 0 || len(got) != 2 || !got[0].Equal(p1) || !got[1].Equal(p1) {
			t.Fatalf("turns %d, reports %v", len(e.specs), got)
		}
		// A tick that reads no pause reports nothing.
		e.host.paused = nil
		e.tick(t)
		if got := obeyed(e); len(e.specs) != 1 || len(got) != 2 {
			t.Fatalf("after the resume: turns %d, reports %v", len(e.specs), got)
		}
	})

	t.Run("the pause named by the session status", func(t *testing.T) {
		e := newLoopEnv(t)
		e.host.pending = []PendingMessage{msg("m1", "message")}
		e.host.statusPaused = &PauseNote{PausedAt: p1}
		e.tick(t)
		if got := obeyed(e); len(e.specs) != 0 || len(got) != 1 || !got[0].Equal(p1) {
			t.Fatalf("turns %d, reports %v", len(e.specs), got)
		}
	})

	// Row 2: the pause comes while a turn runs. That tick ends with the
	// turn and reports nothing; the next tick reads the pause and reports.
	t.Run("a turn running at the pause", func(t *testing.T) {
		e := newLoopEnv(t)
		e.host.pending = []PendingMessage{msg("m1", "message")}
		e.next = func(_ TurnSpec, h *fakeHost) TurnResult {
			h.mu.Lock()
			h.paused, h.statusPaused = &PauseNote{PausedAt: p1}, &PauseNote{PausedAt: p1}
			h.mu.Unlock()
			return TurnResult{Outcome: TurnFinished, CostUSD: 0.5, Denials: []string{}}
		}
		e.tick(t)
		if got := obeyed(e); len(e.specs) != 1 || len(got) != 0 {
			t.Fatalf("the turn's tick: turns %d, reports %v", len(e.specs), got)
		}
		e.tick(t)
		if got := obeyed(e); len(e.specs) != 1 || len(got) != 1 || !got[0].Equal(p1) {
			t.Fatalf("the next tick: turns %d, reports %v", len(e.specs), got)
		}
	})

	// Row 4: a member held in a backoff reads the pause on every tick.
	t.Run("in a backoff", func(t *testing.T) {
		e := newLoopEnv(t)
		e.host.pending = []PendingMessage{msg("m1", "message")}
		st := readTurnState(e.home)
		st.HoldUntil, st.Hold = e.clock.Add(24*time.Hour), "the provider's limit"
		if err := writeTurnState(e.home, st); err != nil {
			t.Fatal(err)
		}
		e.tick(t)
		if got := obeyed(e); len(got) != 0 {
			t.Fatalf("a report in a backoff with no pause: %v", got)
		}
		e.host.paused = &PauseNote{PausedAt: p1}
		e.tick(t)
		if got := obeyed(e); len(e.specs) != 0 || len(got) != 1 || !got[0].Equal(p1) {
			t.Fatalf("turns %d, reports %v", len(e.specs), got)
		}
		if st := readTurnState(e.home); st.Hold != "the provider's limit" {
			t.Fatalf("the backoff changed: %+v", st)
		}
	})

	// Rows 7 and 18: a report that fails, slowly or refused, changes nothing
	// but the log, each kind once in a row, and never admits a turn.
	t.Run("a failed report", func(t *testing.T) {
		e := newLoopEnv(t)
		var logs bytes.Buffer
		e.loop.Log = slog.New(slog.NewTextHandler(&logs, nil))
		e.host.pending = []PendingMessage{msg("m1", "message")}
		e.host.paused = &PauseNote{PausedAt: p1}
		for _, err := range []error{&Refusal{Code: "not_found"}, &Refusal{Code: "not_found"}, context.DeadlineExceeded,
			errors.New("connection refused"), &Refusal{Code: "invalid_request"}} {
			e.host.obeyErr = err
			e.tick(t)
		}
		out := logs.String()
		if len(e.specs) != 0 || strings.Count(out, "upgrade aicrewd") != 1 || strings.Count(out, "was not reported") != 1 ||
			strings.Count(out, "aicrewd refused the pause") != 1 {
			t.Fatalf("turns %d, the log:\n%s", len(e.specs), out)
		}
		e.host.obeyErr = nil
		e.tick(t)
		if got := obeyed(e); len(got) != 1 {
			t.Fatalf("the report after the failures: %v", got)
		}
	})

	// A pause that names no instant (no aicrewd sends one) is not reported.
	t.Run("a pause without its instant", func(t *testing.T) {
		e := newLoopEnv(t)
		e.host.paused = &PauseNote{Reason: "upgrade"}
		e.tick(t)
		if got := obeyed(e); len(got) != 0 {
			t.Fatalf("reports %v", got)
		}
	})
}

// The report is bounded: a host that does not answer is given up on at
// pauseReportTimeout through the context, so the tick ends.
func TestPauseReportBounded(t *testing.T) {
	e := newLoopEnv(t)
	e.host.paused = &PauseNote{PausedAt: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)}
	var deadline time.Time
	e.loop.Host = &slowObeyHost{fakeHost: e.host, seen: &deadline}
	e.tick(t)
	if deadline.IsZero() {
		t.Fatal("the report's context had no deadline")
	}
}

type slowObeyHost struct {
	*fakeHost
	seen *time.Time
}

func (h *slowObeyHost) ReportPauseObeyed(ctx context.Context, _ time.Time) error {
	*h.seen, _ = ctx.Deadline()
	<-ctx.Done()
	return ctx.Err()
}
