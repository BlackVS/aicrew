package store

import (
	"context"
	"errors"
	"fmt"
)

// Confirmed sessions (docs/CREW-CONTRACT.md, "A session is confirmed by its
// token"). An entry whose answer never reached its launcher leaves an active
// session that nobody holds. So a session starts not confirmed, and the first
// request that carries its valid token confirms it, once and for good: a
// resume neither sets nor clears it. Until then a new entry of the same agent
// replaces the session (startSessionTx); after that it is refused with
// ErrSessionActive for as long as a launcher renews the session's token
// (notRenewed).
//
// The mark has one writer, ConfirmToken, which the service calls before a
// route acts on a session token. tokenBinding refuses the token of a session
// that is not confirmed, so an operation reached without it does nothing in
// a session that can still be replaced.

// schemaV46 counts every session of an older store as confirmed: one of them
// may be at work, and its launcher must not be replaced by the upgrade.
var schemaV46 = []string{
	`ALTER TABLE sessions ADD COLUMN confirmed INTEGER NOT NULL DEFAULT 1 CHECK (confirmed IN (0, 1))`,
}

// ErrNotConfirmed refuses the valid token of a session that ConfirmToken has
// not confirmed.
var ErrNotConfirmed = errors.New("session not confirmed")

// ConfirmToken confirms the session of a valid session token. An invalid
// token confirms nothing and is no error here: the operation it is meant for
// refuses it. An error means that the confirmation could not be read or
// written; the caller then refuses the request, to be tried again.
func (s *Store) ConfirmToken(ctx context.Context, token string) error {
	if !tokenShape.MatchString(token) {
		return nil
	}
	// Nearly every request finds its session confirmed, and a read takes no
	// write lock.
	err := s.snapshot(ctx, func(q querier) error {
		_, err := tokenBinding(ctx, q, token, s.now())
		return err
	})
	switch {
	case err == nil, errors.Is(err, ErrTokenInvalid):
		return nil
	case !errors.Is(err, ErrNotConfirmed):
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	// An entry may have replaced the session since the read.
	b, err := boundToken(ctx, tx, token, s.now())
	if errors.Is(err, ErrTokenInvalid) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET confirmed = 1 WHERE id = ?`, b.SessionID); err != nil {
		return fmt.Errorf("confirm session: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}
