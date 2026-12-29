package agent

import (
	"context"
	"errors"
	"time"
)

// serve stays while its member is kept out of the team: a process that ends
// is started again by its service, and each start makes a model call. It asks
// again in the same process after a wait that doubles from retryBase. After
// the cause has ended, a member stays out for the rest of that wait and for as
// long as the entry itself takes.
const (
	// refusedWait bounds the wait after aicrewd's final refusal. A person
	// ends its cause, such as a lost place, or it ends by itself:
	// session_active does once the last token of a session that no launcher
	// renewed has ended. The documents name this wait to the operator.
	refusedWait = 5 * time.Minute
	// unansweredWait bounds it where the entry got neither a session nor a
	// final refusal: a hub or an aicrewd that comes back by itself.
	unansweredWait = time.Minute
)

// errChallengesUsed is an entry that used all its challenges (entryRounds).
var errChallengesUsed = errors.New("no entry succeeded within its challenges; try again later")

// noProof is an entry for which aimem on this host gave no proof.
type noProof struct{ err error }

func (n *noProof) Error() string { return n.err.Error() }
func (n *noProof) Unwrap() error { return n.err }

// longestWait bounds the wait after an entry step that ended with err. ok is
// false for an error that is no answer to the entry, such as a home whose
// record cannot be read: the start ends with it.
func longestWait(err error) (most time.Duration, ok bool) {
	var refused *Refusal
	var unproven *noProof
	switch {
	case errors.As(err, &unproven), errors.Is(err, errChallengesUsed):
		return unansweredWait, true
	case errors.As(err, &refused):
		return refusedWait, true
	}
	return 0, false
}

// entryWait is the wait after the nth entry step in a row that failed,
// counted from 0 whatever each one's cause was.
func entryWait(n int, most time.Duration) time.Duration {
	return min(retryBase<<min(n, 5), most)
}

// startWaiting is Start for serve: it repeats the entry step until aicrewd
// takes it. Whatever fails after that ends the start, as in Start.
func (e *Engine) startWaiting(ctx context.Context) error {
	for n := 0; ; n++ {
		err := e.takeSession(ctx)
		if err == nil {
			return e.bindAndName(ctx)
		}
		most, ok := longestWait(err)
		if !ok || ctx.Err() != nil {
			return err
		}
		wait := entryWait(n, most)
		e.Log.Warn("the member is not let in; the launcher asks again", "error", err.Error(), "wait", wait.String())
		if err := e.Sleep(ctx, wait); err != nil {
			return err
		}
	}
}
