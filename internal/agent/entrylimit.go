package agent

import (
	"errors"
	"fmt"
	"time"
)

// entryLimit decides whether an entry with an EntryLimit sends another
// request: none that starts after the limit, a new challenge or a new entry
// alike. The one exception is an entry whose answer was lost. aicrewd may
// have taken it, and answers only its repeat under the same key with the
// session's secrets; so it is repeated until its challenge expires. A
// request already sent is never cut: its answer counts whenever it comes.
type entryLimit struct {
	limit time.Duration // zero: none
	now   func() time.Time
	end   time.Time
	last  error // the last failed answer
	// lost: an entry was sent under the current key, and no answer since
	// says what became of it.
	lost bool
}

func (e *Engine) newEntryLimit() *entryLimit {
	return &entryLimit{limit: e.EntryLimit, now: e.now, end: e.now().Add(e.EntryLimit)}
}

// entryEnded is an entry given up at its limit.
type entryEnded struct {
	limit time.Duration
	lost  bool
	last  error
}

func (x *entryEnded) Error() string {
	s := fmt.Sprintf("the entry was not made within %s", x.limit)
	if x.last != nil {
		s += ": " + x.last.Error()
	}
	return s
}

func (x *entryEnded) Unwrap() error { return x.last }

// lostEntry is what a report adds when an entry that was given up may have
// been taken; no command ends such a session, so it names no step.
func lostEntry(err error) string {
	var x *entryEnded
	if !errors.As(err, &x) || !x.lost {
		return ""
	}
	return ". The last entry got no answer: if aicrewd took it, it holds a session this home does not record, " +
		"and refuses this agent's later entries with session_active; aicrew has no command that ends such a session"
}

// answered notes an entry's failed answer. request_in_progress and
// rate_limited say nothing of an earlier request under the key; every other
// refusal that is retried comes after aicrewd looked for the key's committed
// entry and found none.
func (l *entryLimit) answered(err error) {
	l.last = err
	var r *Refusal
	switch {
	case !errors.As(err, &r) || r.Code == "outcome_unknown" || r.Code == "request_in_progress":
		l.lost = true
	case r.Code != "rate_limited":
		l.lost = false
	}
}

func (l *entryLimit) ended() error { return &entryEnded{limit: l.limit, lost: l.lost, last: l.last} }

// passed is the error of a new challenge or a new entry after the limit.
func (l *entryLimit) passed() error {
	if l.limit > 0 && l.now().After(l.end) {
		return l.ended()
	}
	return nil
}

// wait is how long to wait, d at most, before the last request is sent
// again: the limit cuts it, or the challenge's expiry for a lost entry. It
// is an error when that comes sooner than a retry may (hint, or the base).
func (l *entryLimit) wait(d, hint time.Duration, expires time.Time) (time.Duration, error) {
	if l.limit <= 0 {
		return d, nil
	}
	end := l.end
	if l.lost && expires.After(end) {
		end = expires
	}
	left := end.Sub(l.now())
	if left < backoff(0, hint) {
		return 0, l.ended()
	}
	return min(d, left), nil
}
