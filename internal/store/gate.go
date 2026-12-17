package store

import (
	"context"
	"fmt"
)

// StepPending says a reservation step of the attempt is in flight with
// aimem: the store refuses every work step until it settles (idleRunning).
func (a Attempt) StepPending() bool { return a.PendingKey != "" }

// GateSubject is what the hub's gate check (aicrew task 01a2607b-34f3)
// reads of an attempt from aicrewd's own records: the attempt, its latest
// result, the number of the pull request the accept read, or for an accept
// that read none the one its worker's launcher reported (only where the
// check looks; the forge's read of it is the check's own)
// and the authors no internal review may come from. Review is nil when no
// pull request is known for the attempt. StepPending is the store's own
// "a step is in flight" (Attempt.StepPending), which every work step refuses.
type GateSubject struct {
	Attempt      Attempt
	StepPending  bool
	LatestResult int64
	PullNumber   int64
	Review       *ReviewSubject
}

// GateSubject reads the gate check's subject for attempt id. The operator,
// an architect credential and the hub's merge job (aicrewd's reconciler
// caller, task 01a2607b-3504) may read it; an unknown attempt is
// ErrNotFound.
func (s *Store) GateSubject(ctx context.Context, c Caller, id string) (GateSubject, error) {
	if c.kind != callerReconciler {
		if err := requireEscalationReader(c); err != nil {
			return GateSubject{}, err
		}
	}
	if id == "" || len(id) > maxRefLen {
		return GateSubject{}, fmt.Errorf("%w: an attempt's ID is required", ErrInvalid)
	}
	var out GateSubject
	err := s.snapshot(ctx, func(q querier) error {
		a, err := getAttempt(ctx, q, id)
		if err != nil {
			return err
		}
		out.Attempt, out.StepPending = a, a.StepPending()
		if out.LatestResult, err = latestResult(ctx, q, id); err != nil {
			return err
		}
		p, err := pullSeen(ctx, q, id)
		if err != nil || p == nil {
			return err
		}
		out.PullNumber = p.Number
		if a.AcceptedPull > 0 {
			out.PullNumber = a.AcceptedPull
		}
		out.Review, err = reviewSubject(ctx, q, &MemberAttempt{ID: a.ID, Task: a.Task})
		return err
	})
	return out, err
}
