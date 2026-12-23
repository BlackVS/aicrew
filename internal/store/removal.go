package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The acts that end a member's hub name (aicrew task R7; CREW-CONTRACT.md,
// "Removing a member and moving an agent"): the operator's removal of a
// member, and the rebind of an agent to another hub user. Each disables the name on the hub
// between its check of the open work and its commit, and an ensure of the
// same agent's name must not run in between, so all three hold the agent's
// name (HoldAgentName).

// NameDisabler disables the hub name of one membership on the hub of the
// team's alias, and answers the name. A hub that has no name for the
// membership is no error, and name is then "".
type NameDisabler func(ctx context.Context, hub, teamID, agentID string) (name string, err error)

// ErrNameDisabled marks a refusal that came after the hub had disabled a
// name: the act changed nothing in the store, and the member's next ensure
// enables the name again.
var ErrNameDisabled = errors.New("a hub name of the agent is disabled until its next ensure")

// SetNameDisabler gives the store the hub's disable, which a rebind needs.
// It is called before the store serves a completion.
func (s *Store) SetNameDisabler(d NameDisabler) { s.disableName = d }

// HoldAgentName waits until no other ensure, removal or rebind of the agent
// runs, and holds the agent's name until release. The hold is in memory, as
// every flight is. A wait that ctx's deadline or the store's bound ends is
// ErrInProgress.
func (s *Store) HoldAgentName(ctx context.Context, agentID string) (release func(), err error) {
	release, err = s.flights.acquire(ctx, Caller{}, command{op: "agent.name", scope: agentID, key: "hold"}, s.flightWait)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("the hub name of agent %s: %w", agentID, ErrInProgress)
	}
	return release, err
}

// LeavingMember is a membership as its removal reads it.
type LeavingMember struct {
	TeamID, AgentID, Label string
	Hub                    string // the team's hub alias, "" for none
	Removed                bool   // the membership is already removed
	Revision               int64
}

// MemberToRemove reads the membership an operator removes, a removed one
// included. A member with open work in the team is ErrWorkOutstanding.
func (s *Store) MemberToRemove(ctx context.Context, c Caller, teamID, agentID string) (LeavingMember, error) {
	if err := requireOperator(c); err != nil {
		return LeavingMember{}, err
	}
	m := LeavingMember{TeamID: teamID, AgentID: agentID}
	err := s.snapshot(ctx, func(q querier) error {
		err := q.QueryRowContext(ctx, `SELECT a.label, t.hub, m.removed, m.revision
			FROM memberships m JOIN agents a ON a.id = m.agent_id JOIN teams t ON t.id = m.team_id
			WHERE m.team_id = ? AND m.agent_id = ?`, teamID, agentID).Scan(&m.Label, &m.Hub, &m.Removed, &m.Revision)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("agent %s was never a member of team %s: %w", agentID, teamID, ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("read the membership: %w", err)
		}
		if m.Removed {
			return nil
		}
		return refuseOpenWork(ctx, q, teamID, agentID)
	})
	return m, err
}

func refuseOpenWork(ctx context.Context, q querier, teamID, agentID string) error {
	busy, err := openWork(ctx, q, agentID, teamID)
	if err == nil && busy {
		err = fmt.Errorf("member %s of team %s has open work: %w", agentID, teamID, ErrWorkOutstanding)
	}
	return err
}

// disableForRebind disables every hub name of the agent a rebind is about to
// move, once nothing in the store refuses the rebind: the rebind itself runs
// first in a transaction that is rolled back. An agent already linked to the
// proved user is not moved and keeps its names. The caller holds the agent's
// name. names are the names the hub answered as disabled, by team.
func (s *Store) disableForRebind(ctx context.Context, code Secret, challengeID string, id VerifiedIdentity) (names map[string]string, err error) {
	teams, err := s.rebindTeams(ctx, code, challengeID, id)
	if err != nil {
		return nil, err
	}
	names = map[string]string{}
	for _, t := range teams {
		if s.disableName == nil {
			return names, fmt.Errorf("team %s names a hub and the store has no way to disable a name there", t.TeamID)
		}
		name, err := s.disableName(ctx, t.Hub, t.TeamID, t.AgentID)
		if err != nil {
			return names, err
		}
		if name != "" {
			names[t.TeamID] = name
		}
	}
	return names, nil
}

// rebindTeams tries the rebind without keeping it, and lists the agent's
// memberships, removed ones included, of teams that name a hub; none when
// the agent would not move.
func (s *Store) rebindTeams(ctx context.Context, code Secret, challengeID string, id VerifiedIdentity) ([]LeavingMember, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // this transaction never commits
	now := s.now()
	_, sc, err := resolveForCompletion(ctx, tx, code, now)
	if err != nil {
		return nil, err
	}
	var teams []LeavingMember
	if err := eachRow(ctx, tx, func(rows *sql.Rows) error {
		m := LeavingMember{AgentID: sc.agentID}
		err := rows.Scan(&m.TeamID, &m.Hub)
		teams = append(teams, m)
		return err
	}, `SELECT t.id, t.hub FROM memberships m JOIN teams t ON t.id = m.team_id
		WHERE m.agent_id = ? AND t.hub != '' ORDER BY m.created_at, t.id`, sc.agentID); err != nil {
		return nil, fmt.Errorf("list the agent's teams: %w", err)
	}
	res, err := s.bindInvitation(ctx, tx, sc, challengeID, id, now)
	if err != nil || !res.Rebound {
		return nil, err
	}
	return teams, nil
}

// endNamedDirections turns off every direction of the team whose sender is,
// by name, the hub name of a membership that ends. Such a direction covers a
// name whoever has it (Covers), so the name's rights would outlast the
// membership. The name is the one the hub answered to the disable, and the
// one aicrewd recorded: either can be missing. As every change of a
// direction, it ends the waits of the team's rights.
func endNamedDirections(ctx context.Context, tx *sql.Tx, teamID, agentID, answered string, now time.Time) error {
	res, err := tx.ExecContext(ctx, `UPDATE team_directions SET enabled = 0, changed_at = ?
		WHERE team_id = ? AND from_kind = ? AND enabled = 1
		AND (from_ref = ? OR from_ref = (SELECT name FROM team_names WHERE team_id = ? AND agent_id = ?))`,
		formatTime(now), teamID, EndName, answered, teamID, agentID)
	var n int64
	if err == nil {
		n, err = res.RowsAffected()
	}
	if err == nil && n > 0 {
		_, err = tx.ExecContext(ctx, `UPDATE team_rights SET tries = 0, next_try = '' WHERE team_id = ?`, teamID)
	}
	if err != nil {
		return fmt.Errorf("end the directions that name the member: %w", err)
	}
	return nil
}

// forgetNames ends a rebound agent's hub names in the store: they stay the
// earlier user's. Forgotten, they are covered by no direction, and their
// rights are withdrawn (directions.go). answered is disableForRebind's.
func forgetNames(ctx context.Context, tx *sql.Tx, agentID string, answered map[string]string, now time.Time) error {
	var teams []string
	if err := eachRow(ctx, tx, func(rows *sql.Rows) error {
		var id string
		err := rows.Scan(&id)
		teams = append(teams, id)
		return err
	}, `SELECT team_id FROM memberships WHERE agent_id = ? ORDER BY team_id`, agentID); err != nil {
		return fmt.Errorf("list the agent's teams: %w", err)
	}
	for _, id := range teams {
		if err := endNamedDirections(ctx, tx, id, agentID, answered[id], now); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM team_names WHERE agent_id = ?`, agentID); err != nil {
		return fmt.Errorf("forget the agent's hub names: %w", err)
	}
	return nil
}
