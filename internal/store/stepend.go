package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The end of a recorded step (docs/CREW-CONTRACT.md, "Attempt steps"). A
// launcher whose begin got no answer cannot tell from a later refusal
// whether that begin committed. It asks here, by the begin's key. If the
// agent began nothing under the key, the key is closed in the same
// transaction: no begin of that agent commits under it afterwards, one that
// is already on its way included. A closed key is an ordinary receipt of
// this operation, without a scope, so it holds in every session of the agent
// and for no other agent.

const opEndStep = "attempt.end_step"

// beginOps are the operations that begin a step: run refuses each of them
// under a key that is not free (keyFree), and EndStepWithToken looks for their
// receipts.
var beginOps = []string{opOfferTask, opClaimTask, opAcceptOffer, opReleaseOffer, opReleaseStopped, opUpdateWork,
	opSupersedeUpdate, opFinalizeWork}

// ErrKeyClosed refuses a begin under a key that its agent closed.
var ErrKeyClosed = errors.New("key_closed")

// StepEndState is what became of the step begun under a key.
type StepEndState string

const (
	StepNotBegun StepEndState = "not_begun"
	StepPending  StepEndState = "pending"
	StepSettled  StepEndState = "settled"
)

// StepEnd is where the step begun under a key stands. Only State is set for
// StepNotBegun, and Outcome only for StepSettled.
type StepEnd struct {
	State      StepEndState  `json:"state"`
	Attempt    Attempt       `json:"-"`
	RequestKey string        `json:"-"`
	Operation  ReservationOp `json:"-"`
	Outcome    string        `json:"-"`
}

// stepBegun ends EndStepWithToken's command without a write: the key was
// used, so it is not closed.
type stepBegun struct{ end StepEnd }

func (e *stepBegun) Error() string { return "a step was begun under the key" }

// EndStepWithToken says where the step stands that the token's agent began
// under key, in any of its sessions, and closes key when it began none.
func (s *Store) EndStepWithToken(ctx context.Context, key, token string) (StepEnd, error) {
	t, c, err := s.tokenCaller(ctx, token)
	if err != nil {
		return StepEnd{}, err
	}
	cmd, _ := s.withToken(command{
		op: opEndStep, key: key, input: struct{}{}, authorize: requireAgent,
		apply: func(ctx context.Context, tx *sql.Tx, _ time.Time) (any, error) {
			end, began, err := begunUnder(ctx, tx, c, key)
			if err != nil {
				return nil, err
			}
			if began {
				return nil, &stepBegun{end}
			}
			return StepEnd{State: StepNotBegun}, nil
		},
	}, token, t)
	var out StepEnd
	var begun *stepBegun
	if err := s.run(ctx, c, cmd, &out); errors.As(err, &begun) {
		return begun.end, nil
	} else if err != nil {
		return StepEnd{}, err
	}
	return out, nil
}

// begunUnder finds the step that c began under key; began is false when
// there is none. A store from before keyFree looked into the agent's other
// sessions can hold two steps under one key, the second begun after the first
// had settled: the pending one answers, else the newest that committed, else
// the newest.
func begunUnder(ctx context.Context, tx *sql.Tx, c Caller, key string) (end StepEnd, began bool, err error) {
	args := []any{c.kind.String(), c.id, key}
	for _, op := range beginOps {
		args = append(args, op)
	}
	rows, err := tx.QueryContext(ctx, `SELECT result FROM receipts
		WHERE caller_kind = ? AND caller_id = ? AND key = ? AND operation IN (?`+strings.Repeat(", ?", len(beginOps)-1)+`)
		ORDER BY audit_id DESC`, args...)
	if err != nil {
		return StepEnd{}, false, fmt.Errorf("find the key's step: %w", err)
	}
	defer rows.Close()
	var begun []Attempt
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return StepEnd{}, false, fmt.Errorf("read the key's step: %w", err)
		}
		var a Attempt
		if err := json.Unmarshal([]byte(raw), &a); err != nil {
			return StepEnd{}, false, fmt.Errorf("decode the key's step: %w", err)
		}
		begun = append(begun, a)
	}
	if err := rows.Err(); err != nil {
		return StepEnd{}, false, fmt.Errorf("find the key's step: %w", err)
	}
	for i, a := range begun {
		at, err := stepAt(ctx, tx, a.ID, a.PendingKey)
		if err != nil {
			return StepEnd{}, false, err
		}
		if at.State == StepPending {
			return at, true, nil
		}
		if i == 0 || (at.Outcome == string(outcomeCommitted) && end.Outcome != string(outcomeCommitted)) {
			end = at
		}
	}
	return end, len(begun) > 0, nil
}

// stepAt is where attemptID's step with requestKey stands now. A key that a
// later update superseded is still pending with it (updates.go).
func stepAt(ctx context.Context, q querier, attemptID, requestKey string) (StepEnd, error) {
	a, err := getAttempt(ctx, q, attemptID)
	if err != nil {
		return StepEnd{}, err
	}
	end := StepEnd{State: StepPending, Attempt: a, RequestKey: requestKey, Operation: a.PendingOp}
	if a.PendingKey == requestKey {
		return end, nil
	}
	alias, err := isSuperseded(ctx, q, attemptID, requestKey)
	if err != nil || alias {
		return end, err
	}
	end.State = StepSettled
	end.Operation, end.Outcome, _, err = readOutcome(ctx, q, attemptID, requestKey)
	return end, err
}

// keyFree refuses a begin under a key that c closed, or under which c began
// an offer or a claim in another session. A begin key is its agent's in every
// session: without this, a replay from the agent's next session would begin a
// second attempt. The other begins' receipts are scoped by their attempt, so
// run finds them from any session.
func keyFree(ctx context.Context, tx *sql.Tx, c Caller, cmd command) error {
	if !slices.Contains(beginOps, cmd.op) {
		return nil
	}
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM receipts
		WHERE caller_kind = ? AND caller_id = ? AND operation = ? AND scope = '' AND key = ?`,
		c.kind.String(), c.id, opEndStep, cmd.key).Scan(&one)
	switch {
	case err == nil:
		return fmt.Errorf("%s: %w", cmd.op, ErrKeyClosed)
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("read the key's end: %w", err)
	case cmd.op != opOfferTask && cmd.op != opClaimTask:
		return nil
	}
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM receipts
		WHERE caller_kind = ? AND caller_id = ? AND operation IN (?, ?) AND scope != ? AND key = ?`,
		c.kind.String(), c.id, opOfferTask, opClaimTask, cmd.scope, cmd.key).Scan(&one)
	switch {
	case err == nil:
		return fmt.Errorf("%s: its key began a step in another session of the agent: %w", cmd.op, ErrAttemptState)
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("read the key's other sessions: %w", err)
	}
	return nil
}
