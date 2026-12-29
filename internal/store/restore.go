package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The operator's way back for a removed member (CREW-CONTRACT.md, "Bringing
// a removed member back"): the kept membership is made active again, with the
// role it had. No code and no proof: the agent's link to its aimem user
// still stands, so its own home enters by itself.

type memberRestore struct {
	TeamID  string `json:"team_id"`
	AgentID string `json:"agent_id"`
}

// RestoredMember is a membership after RestoreMember.
type RestoredMember struct {
	TeamID  string `json:"team_id"`
	AgentID string `json:"agent_id"`
	Label   string `json:"label"`
	Role    Role   `json:"role"`
	// AlreadyMember: the agent was a member, and nothing was changed.
	AlreadyMember bool `json:"already_member"`
	// Name is the hub name that aicrewd recorded for the membership, "" for
	// none. The hub enables it at the member's next ensure, not before.
	Name string `json:"name,omitempty"`
	// Paused is the member's own pause, which a removal leaves in force.
	Paused     *Pause `json:"paused,omitempty"`
	TeamPaused *Pause `json:"team_paused,omitempty"`
}

// RestoreMember makes a removed member of the team active again. Operator
// only. A present member is answered as it is; an agent that never was a
// member of the team is ErrNotFound. It holds the agent's name as a removal
// does: without that, a repeated removal that had read the agent as removed
// could disable the name after the member's return.
func (s *Store) RestoreMember(ctx context.Context, c Caller, key, teamID, agentID string) (RestoredMember, error) {
	if err := requireOperator(c); err != nil {
		return RestoredMember{}, err
	}
	for _, id := range []string{teamID, agentID} {
		if id == "" || len(id) > maxRefLen {
			return RestoredMember{}, fmt.Errorf("%w: name the team and the agent by ID, each of 1 to %d bytes", ErrInvalid, maxRefLen)
		}
	}
	release, err := s.HoldAgentName(ctx, agentID)
	if err != nil {
		return RestoredMember{}, err
	}
	defer release()
	var out RestoredMember
	err = s.run(ctx, c, command{
		op: opRestoreMember, scope: teamID, key: key, input: memberRestore{TeamID: teamID, AgentID: agentID}, authorize: requireOperator,
		apply: func(ctx context.Context, tx *sql.Tx, now time.Time) (any, error) {
			return restoreMember(ctx, tx, teamID, agentID, now)
		},
	}, &out)
	return out, err
}

func restoreMember(ctx context.Context, tx *sql.Tx, teamID, agentID string, now time.Time) (RestoredMember, error) {
	var m RestoredMember
	var removed bool
	err := tx.QueryRowContext(ctx, `SELECT m.team_id, m.agent_id, a.label, m.role, m.removed, COALESCE(n.name, '')
		FROM memberships m JOIN agents a ON a.id = m.agent_id
		LEFT JOIN team_names n ON n.team_id = m.team_id AND n.agent_id = m.agent_id
		WHERE m.team_id = ? AND m.agent_id = ?`, teamID, agentID).
		Scan(&m.TeamID, &m.AgentID, &m.Label, &m.Role, &removed, &m.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return m, fmt.Errorf("agent %q was never a member of team %q: %w", agentID, teamID, ErrNotFound)
	}
	if err != nil {
		return m, fmt.Errorf("read the membership: %w", err)
	}
	m.AlreadyMember = !removed
	if removed {
		if _, err := addMembership(ctx, tx, m.TeamID, m.AgentID, m.Role, now); err != nil {
			return m, err
		}
	}
	if m.Paused, err = getPause(ctx, tx, m.TeamID, m.AgentID); err != nil {
		return m, err
	}
	m.TeamPaused, err = getPause(ctx, tx, m.TeamID, "")
	return m, err
}
