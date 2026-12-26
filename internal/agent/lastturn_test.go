package agent

import (
	"os"
	"strings"
	"testing"
	"time"
)

// startsAt checks what the brief knows of the last turn's start: at, or
// nothing when at is zero.
func (e *largeEnv) startsAt(t *testing.T, at time.Time) {
	t.Helper()
	got, known := lastTurnStart(e.home)
	if known != !at.IsZero() || !got.Equal(at) {
		t.Fatalf("the last turn's start is %v (%v), want %v", got, known, at)
	}
	var b strings.Builder
	e.loop.briefHandled(&b)
	want := "The start of the last turn is not known"
	if known {
		want = "Nothing since the last turn started."
	}
	if !strings.Contains(b.String(), want) {
		t.Fatalf("the brief says %q, want %q", b.String(), want)
	}
}

// ends runs a turn with plain messages beside the two large ones, or, when
// plain is 0, on one plain message alone, and ends the launcher once its
// record is written. It returns the turn's start and its line's size.
func (e *largeEnv) ends(t *testing.T, plain, summary int) (time.Time, int) {
	t.Helper()
	e.messages(t, max(plain, 1))
	if plain == 0 {
		e.host.inbox, e.host.pending = e.host.inbox[2:], e.host.pending[2:]
	}
	e.finishes(summary)
	n := e.killAtReport(t, false)
	return e.clock, n
}

// The last turn's start is found whatever the size of its record, and the
// brief says the same as after a short one.
func TestLastTurnStartAfterALongRecord(t *testing.T) {
	const kib64 = 64 << 10
	t.Run("no log", func(t *testing.T) {
		newLargeEnv(t).startsAt(t, time.Time{})
	})
	t.Run("a short record", func(t *testing.T) {
		e := newLargeEnv(t)
		at, _ := e.ends(t, 0, 10)
		e.startsAt(t, at)
	})
	_, base := newLargeEnv(t).ends(t, 80, 1000)
	for _, size := range []int{kib64 - 1, kib64, kib64 + 1, kib64 + 2} {
		e := newLargeEnv(t)
		at, n := e.ends(t, 80, 1000+size-base)
		if n != size {
			t.Fatalf("the record's line is %d bytes, want %d", n, size)
		}
		e.startsAt(t, at)
	}
	for _, plain := range []int{98, 3000, 14000} {
		e := newLargeEnv(t)
		at, n := e.ends(t, plain, maxTurnSummary)
		if n <= kib64 {
			t.Fatalf("the record is %d bytes, not above 64 KiB", n)
		}
		e.startsAt(t, at)
	}
	t.Run("a long record after a short one", func(t *testing.T) {
		e := newLargeEnv(t)
		e.ends(t, 0, 10)
		at, _ := e.ends(t, 98, maxTurnSummary)
		e.startsAt(t, at)
	})
}

// A half-written last line is no record: the whole record before it is the
// last one, whatever the size of either.
func TestLastTurnStartBeforeAHalfRecord(t *testing.T) {
	for _, c := range []struct {
		name         string
		whole, plain int
		half         int
	}{
		{"a half record alone", -1, 0, 300},
		{"a large half record alone", -1, 130, 66500},
		{"short, then short", 0, 0, 300},
		{"short, then large", 0, 98, 65000},
		{"short, then larger", 0, 130, 66500},
		{"large, then short", 98, 0, 300},
		{"large, then large", 98, 130, 66500},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newLargeEnv(t)
			var at time.Time
			before := 0
			if c.whole >= 0 {
				at, before = e.ends(t, c.whole, maxTurnSummary)
			}
			if _, n := e.ends(t, c.plain, 10); n <= c.half {
				t.Fatalf("the record is %d bytes, not above %d", n, c.half)
			}
			if err := os.Truncate(e.logPath(), int64(before+c.half)); err != nil {
				t.Fatal(err)
			}
			e.startsAt(t, at)
		})
	}
}
