package agent

import (
	"errors"
	"fmt"
	"time"
)

// entryLimit decides whether an entry with an EntryLimit sends another
// request: a challenge, a proof or an entry, none starts after the limit.
// The one exception is an entry whose answer was lost. aicrewd may have
// taken it, and answers only its repeat under the same key with the
// session's secrets; so it is repeated until its challenge expires. due is
// the guarantee, asked right before each request. A request already sent is
// never cut: its answer counts whenever it comes.
type entryLimit struct {
	limit time.Duration // zero: none
	now   func() time.Time
	end   time.Time
	last  error // the last failed answer
	// lost: an entry was sent under the current key, and no answer since
	// says what became of it. earlier: the same of a key given up since.
	lost, earlier bool
}

// entryMargin is how long before its end the last wait is over: a wait never
// ends early, so one aimed at the end would leave no time for its request.
const entryMargin = time.Second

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
// been taken: the agent's next entry replaces such a session, except at an
// aicrewd from before sessions were confirmed.
func lostEntry(err error) string {
	var x *entryEnded
	if !errors.As(err, &x) || !x.lost {
		return ""
	}
	return ". An entry got no answer: if aicrewd took it, this agent's next entry replaces the session it made. " +
		"An older aicrewd refuses that entry with session_active; then the operator ends the session: " +
		"aicrew member end-session --team-name TEAM --agent AGENT"
}

// newKey notes that the next entry goes under a new key.
func (l *entryLimit) newKey() { l.earlier, l.lost = l.earlier || l.lost, false }

// answered notes an entry's failed answer. request_in_progress,
// rate_limited and challenge_invalid say nothing of an earlier request under
// the key (a committed entry's repeat is answered challenge_invalid too, once
// its challenge has expired); every other refusal that is retried comes after
// aicrewd looked for the key's committed entry and found none.
func (l *entryLimit) answered(err error) {
	l.last = err
	var r *Refusal
	switch {
	case !errors.As(err, &r) || r.Code == "outcome_unknown" || r.Code == "request_in_progress":
		l.lost = true
	case r.Code != "rate_limited" && r.Code != "challenge_invalid":
		l.lost = false
	}
}

func (l *entryLimit) ended() error {
	return &entryEnded{limit: l.limit, lost: l.lost || l.earlier, last: l.last}
}

// until is when the last request may start: the limit, or for the repeat of
// a lost entry its challenge's expiry when that is later.
func (l *entryLimit) until(expires time.Time) time.Time {
	if l.lost && expires.After(l.end) {
		return expires
	}
	return l.end
}

// due is the error of a request that would start too late. Every request of
// the entry asks it right before it is sent, after any wait; expires is the
// challenge's for an entry, and zero for a challenge or a proof.
func (l *entryLimit) due(expires time.Time) error {
	if l.limit > 0 && l.now().After(l.until(expires)) {
		return l.ended()
	}
	return nil
}

// wait is how long to wait, d at most, before the last request is sent
// again, so that it is still due then. It is an error when the time left is
// shorter than a retry may wait (hint, or the base).
func (l *entryLimit) wait(d, hint time.Duration, expires time.Time) (time.Duration, error) {
	if l.limit <= 0 {
		return d, nil
	}
	left := l.until(expires).Sub(l.now()) - entryMargin
	if left < backoff(0, hint) {
		return 0, l.ended()
	}
	return min(d, left), nil
}
