package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// The latest redemption of each session (aimem docs/DESIGN-agent-messaging.md,
// section 10.2, task R3). The hub ensures a member's hub name only with a
// redemption this service made for the member's hub user within its window,
// so aicrewd keeps the id of the redemption that entered or resumed each
// session, replaced at every entry and resume. It is kept as the hub gave
// it: it proves nothing without the peer credential. Only TeamNameWithToken
// reads it; Session has no field for it, so no answer, record or log that
// carries a Session carries it.
var schemaV44 = []string{
	`ALTER TABLE sessions ADD COLUMN redemption_id TEXT NOT NULL DEFAULT ''`,
}

// setSessionRedemption records the redemption that entered or resumed the
// session, in the entry's transaction.
func setSessionRedemption(ctx context.Context, tx *sql.Tx, sessionID, redemptionID string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET redemption_id = ? WHERE id = ?`, redemptionID, sessionID); err != nil {
		return fmt.Errorf("record the session's redemption: %w", err)
	}
	return nil
}

// TeamNameMember is what the hub's ensure of a member's name is formed
// from, read for the member's own session token: its team, the team's hub
// alias, its agent and the agent's label, the session's role and the
// redemption that last entered or resumed the session ("" for a session
// entered before schema 44).
type TeamNameMember struct {
	TeamID, Hub, AgentID, Label string
	Role                        Role
	RedemptionID                string
}

// TeamNameWithToken authenticates the session token and reads, in one
// query, the membership whose hub name the member may ensure. A session
// that is no longer active at the token's generation is ErrContextStale.
func (s *Store) TeamNameWithToken(ctx context.Context, token string) (TeamNameMember, error) {
	b, err := s.AuthenticateSessionToken(ctx, token)
	if err != nil {
		return TeamNameMember{}, err
	}
	m := TeamNameMember{TeamID: b.TeamID, AgentID: b.AgentID, Role: b.Role}
	var state string
	var gen int64
	err = s.db.QueryRowContext(ctx, `SELECT s.redemption_id, s.state, s.generation, a.label, t.hub
		FROM sessions s JOIN agents a ON a.id = s.agent_id JOIN teams t ON t.id = s.team_id
		WHERE s.id = ? AND s.team_id = ? AND s.agent_id = ?`, b.SessionID, b.TeamID, b.AgentID).
		Scan(&m.RedemptionID, &state, &gen, &m.Label, &m.Hub)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return TeamNameMember{}, fmt.Errorf("session %s: %w", b.SessionID, ErrContextStale)
	case err != nil:
		return TeamNameMember{}, fmt.Errorf("read the member's session: %w", err)
	case state != string(SessionActive) || gen != b.Generation:
		return TeamNameMember{}, fmt.Errorf("session %s is %s at generation %d: %w", b.SessionID, state, gen, ErrContextStale)
	}
	return m, nil
}
