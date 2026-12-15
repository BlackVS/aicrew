package store

import (
	"context"
	"fmt"
	"regexp"
)

// The head an accept names (aicrew task 01a2781e-7386, the merge on the
// hub, part 1). The coordinator's accept names the full commit SHA it
// reviewed; the accept's route reads the pull request with the hub's own
// forge identity before the store step and refuses another head, so the
// store records only a head the hub read. A project with no forge identity
// set keeps accepting with no head: the gate check then answers person.

// schemaV42 records the head an accept names. It is one-way: an older
// aicrewd refuses the store (ErrSchemaTooNew). Accepts recorded before it
// name no head.
var schemaV42 = []string{
	`ALTER TABLE attempts ADD COLUMN accepted_head TEXT NOT NULL DEFAULT ''`,
}

// headPattern is a full commit SHA as the forges give it: 40 lower-case
// hexadecimal digits, or 64 on a SHA-256 repository.
var headPattern = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// FullHead says h is a full commit SHA: 40 or 64 lower-case hexadecimal
// digits. An abbreviation, upper case or surrounding spaces are not.
func FullHead(h string) bool { return headPattern.MatchString(h) }

// AcceptSubject is what the accept's route reads before it reads the
// forge: the attempt and the pull request its worker's launcher reported
// (nil when none is). Only the team's current coordinator, from the
// token's session, may read it, so nobody else makes the hub read the
// forge. The store step checks everything again in its transaction.
func (s *Store) AcceptSubject(ctx context.Context, token, attemptID string) (Attempt, *PullSeen, error) {
	t, c, err := s.tokenCaller(ctx, token)
	if err != nil {
		return Attempt{}, nil, err
	}
	var (
		a Attempt
		p *PullSeen
	)
	err = s.snapshot(ctx, func(q querier) error {
		sess, err := currentCoordinator(ctx, q, c, t.sessionID, t.generation)
		if err != nil {
			return err
		}
		if a, err = getAttempt(ctx, q, attemptID); err != nil {
			return err
		}
		if a.TeamID != sess.TeamID {
			return fmt.Errorf("attempt %s: %w", attemptID, ErrNotFound)
		}
		p, err = pullSeen(ctx, q, attemptID)
		return err
	})
	if err != nil {
		return Attempt{}, nil, err
	}
	return a, p, nil
}

// ErrPullChanged is an accept refused because the worker's launcher
// reported another pull request for the attempt between the route's forge
// read and the store step. It is an ErrAttemptState.
var ErrPullChanged = fmt.Errorf("the attempt's pull request changed while the accept was checked; review it again: %w",
	ErrAttemptState)

// acceptedHeadCheck is the store step's own check of an accept's head and
// pull request: a head is a full SHA, it comes with the pull request the
// route read it on (pull, 0 when it read none), and that pull request is
// still the attempt's recorded one.
func acceptedHeadCheck(ctx context.Context, q querier, a Attempt, head string, pull int64) error {
	if head != "" && !FullHead(head) {
		return fmt.Errorf("%w: head must be a full commit SHA: 40 or 64 lowercase hexadecimal digits", ErrInvalid)
	}
	if pull == 0 {
		if head != "" {
			return fmt.Errorf("%w: an accept's head needs the pull request the hub read it on", ErrInvalid)
		}
		return nil
	}
	p, err := pullSeen(ctx, q, a.ID)
	if err != nil {
		return err
	}
	if p == nil || p.Number != pull {
		return fmt.Errorf("attempt %s: %w", a.ID, ErrPullChanged)
	}
	return nil
}
