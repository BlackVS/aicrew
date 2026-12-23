package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The team's directions of mail, "who may write to whom" (aimem
// docs/DESIGN-agent-messaging.md, section 10.2, answer 4; aicrew task R6;
// CREW-CONTRACT.md, "Who may write to whom"). The operator turns a direction
// on and off. The rights it stands for are computed, never stored: every
// pair of a recipient and a sender that a direction that is on covers, over
// the team's present members whose hub name is known. What is stored beside
// them is every right that may stand on the hub, written before the call
// that gives it, so that a lost answer or a stop leaves a row to withdraw.

// schemaV45 has no CHECK on an end's kind, so that a later kind of end needs
// no rebuild of the table. It is one-way: an older build refuses the store.
var schemaV45 = []string{
	`CREATE TABLE team_names (
		team_id    TEXT NOT NULL REFERENCES teams (id),
		agent_id   TEXT NOT NULL REFERENCES agents (id),
		name       TEXT NOT NULL,
		ensured_at TEXT NOT NULL,
		PRIMARY KEY (team_id, agent_id)
	)`,
	`CREATE TABLE team_directions (
		team_id    TEXT NOT NULL REFERENCES teams (id),
		from_kind  TEXT NOT NULL,
		from_ref   TEXT NOT NULL,
		to_kind    TEXT NOT NULL,
		to_ref     TEXT NOT NULL,
		enabled    INTEGER NOT NULL CHECK (enabled IN (0, 1)),
		changed_at TEXT NOT NULL,
		PRIMARY KEY (team_id, from_kind, from_ref, to_kind, to_ref)
	)`,
	// given: the hub accepted the last call that gave the right, and no
	// withdrawal was tried since. again: the right is to be given once more.
	`CREATE TABLE team_rights (
		team_id  TEXT NOT NULL REFERENCES teams (id),
		to_agent TEXT NOT NULL REFERENCES agents (id),
		to_name  TEXT NOT NULL,
		sender   TEXT NOT NULL,
		given    INTEGER NOT NULL DEFAULT 0 CHECK (given IN (0, 1)),
		again    INTEGER NOT NULL DEFAULT 0 CHECK (again IN (0, 1)),
		refusal  TEXT NOT NULL DEFAULT '',
		tries    INTEGER NOT NULL DEFAULT 0,
		next_try TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (team_id, to_agent, to_name, sender)
	)`,
	// The time before which a hub, by its Retry-After, takes no right's call.
	`CREATE TABLE right_hubs (
		hub        TEXT PRIMARY KEY,
		not_before TEXT NOT NULL
	)`,
}

const opSetDirection = "team.set_direction"

// EndKind is the kind of a direction's end.
type EndKind string

const (
	EndCoordinator EndKind = "coordinator" // the members in that role
	EndAll         EndKind = "all"         // every member
	EndMember      EndKind = "member"      // one member, by its agent ID
	EndName        EndKind = "name"        // one outside hub name, as a sender only
)

// DirectionEnd is one end of a direction.
type DirectionEnd struct {
	Kind EndKind `json:"kind"`
	Ref  string  `json:"ref,omitempty"`
}

// Direction says whether From may write to To.
type Direction struct {
	From DirectionEnd `json:"from"`
	To   DirectionEnd `json:"to"`
	On   bool         `json:"on"`
}

// Default says that d is the one direction that is on without a row.
func (d Direction) Default() bool {
	return d.From == DirectionEnd{Kind: EndCoordinator} && d.To == DirectionEnd{Kind: EndAll}
}

func (d Direction) ends() [2]DirectionEnd { return [2]DirectionEnd{d.From, d.To} }

// DirectionMember is a member as the directions see it. Name is "" until an
// ensure answered its hub name.
type DirectionMember struct {
	AgentID, Label, Name string
	Role                 Role
	Removed              bool
}

// RightKey names one right of the hub: Sender may write to ToName, the hub
// name of the membership of ToAgent. The hub's calls take the agent, so
// both are kept: a member's name can differ after an operator's act on the
// hub (CREW-CONTRACT.md).
type RightKey struct{ ToAgent, ToName, Sender string }

// Right is a right that may stand on the hub.
type Right struct {
	RightKey
	Given   bool
	Refusal string // the hub's last refusal of this right's call
	again   bool
	tries   int
	nextTry time.Time
}

// TeamDirections is a team's table as one read found it.
type TeamDirections struct {
	TeamID, TeamName, Hub string
	Members               []DirectionMember
	Directions            []Direction
	Rights                map[RightKey]Right
	// NotBefore is the time the hub gave for the next call, zero without one.
	NotBefore time.Time
}

// members are the present members at an end.
func (t TeamDirections) members(e DirectionEnd) []DirectionMember {
	var out []DirectionMember
	for _, m := range t.Members {
		if !m.Removed && (e.Kind == EndAll || (e.Kind == EndCoordinator && m.Role == RoleCoordinator) ||
			(e.Kind == EndMember && m.AgentID == e.Ref)) {
			out = append(out, m)
		}
	}
	return out
}

// Covers is what d stands for whether it is on or off: the rights, and the
// members without a hub name that keep it from more.
func (t TeamDirections) Covers(d Direction) (keys []RightKey, unnamed []DirectionMember) {
	senders := t.members(d.From)
	if d.From.Kind == EndName {
		senders = []DirectionMember{{Name: d.From.Ref}}
	}
	missing := map[string]bool{}
	for _, to := range t.members(d.To) {
		for _, from := range senders {
			if from.AgentID == to.AgentID || (from.Name != "" && from.Name == to.Name) {
				continue
			}
			for _, m := range []DirectionMember{from, to} {
				if m.Name == "" && !missing[m.AgentID] {
					missing[m.AgentID] = true
					unnamed = append(unnamed, m)
				}
			}
			if from.Name != "" && to.Name != "" {
				keys = append(keys, RightKey{to.AgentID, to.Name, from.Name})
			}
		}
	}
	return keys, unnamed
}

// Wanted is every right the directions that are on ask for, with those
// directions.
func (t TeamDirections) Wanted() map[RightKey][]Direction {
	out := map[RightKey][]Direction{}
	for _, d := range t.Directions {
		if !d.On {
			continue
		}
		keys, _ := t.Covers(d)
		for _, k := range keys {
			out[k] = append(out[k], d)
		}
	}
	return out
}

// hubNameShape is the hub's rule of a name; the two words it keeps for
// itself are refused beside it.
var (
	hubNameShape     = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`)
	conversationName = regexp.MustCompile(`^c[0-9]+$`)
)

func (e DirectionEnd) check(sender bool) (DirectionEnd, error) {
	bad := func(format string, args ...any) (DirectionEnd, error) {
		return e, fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
	}
	switch e.Kind {
	case EndCoordinator, EndAll:
		if e.Ref != "" {
			return bad("the end %s takes nothing after it", e.Kind)
		}
	case EndMember:
		if e.Ref == "" || len(e.Ref) > maxRefLen {
			return bad("the end member names one member, by its agent ID or label")
		}
	case EndName:
		if !sender {
			return bad("an outside name can only be the sender: the team's directions admit nobody to another name")
		}
		e.Ref = strings.TrimPrefix(e.Ref, "hub:")
		if !hubNameShape.MatchString(e.Ref) || e.Ref == "all" || conversationName.MatchString(e.Ref) {
			return bad("the outside name is a hub name: 1 to 64 lowercase letters, digits, '-' and '.', starting with a letter or a digit")
		}
	default:
		return bad("an end is coordinator, all, member or, for the sender, name")
	}
	return e, nil
}

// resolve turns a member's label into its agent ID. A removed member is
// found only when removed is set.
func (t TeamDirections) resolve(e DirectionEnd, removed bool) (DirectionEnd, error) {
	if e.Kind != EndMember {
		return e, nil
	}
	var byLabel []string
	for _, m := range t.Members {
		if m.Removed && !removed {
			continue
		}
		if m.AgentID == e.Ref {
			return e, nil
		}
		if m.Label == e.Ref {
			byLabel = append(byLabel, m.AgentID)
		}
	}
	switch len(byLabel) {
	case 0:
		return e, fmt.Errorf("%w: no member of the team has that agent ID or label", ErrInvalid)
	case 1:
		e.Ref = byLabel[0]
		return e, nil
	}
	return e, fmt.Errorf("%w: %d members of the team have that label; name one by its agent ID", ErrInvalid, len(byLabel))
}

// DirectionSet is a direction as recorded, with a member named by its agent
// ID. Changed is false for a repeat, and for the off of one that was not on.
type DirectionSet struct {
	Direction
	Changed bool `json:"changed"`
}

// SetDirection turns a direction on or off. A change makes every right of
// the team that waits for another try due at once. The operator only.
func (s *Store) SetDirection(ctx context.Context, c Caller, key, teamID string, d Direction) (DirectionSet, error) {
	var out DirectionSet
	from, ferr := d.From.check(true)
	to, terr := d.To.check(false)
	d.From, d.To = from, to
	err := s.run(ctx, c, command{
		op: opSetDirection, scope: teamID, key: key, input: d, authorize: requireOperator,
		validate: func() error { return cmp.Or(ferr, terr) },
		apply: func(ctx context.Context, tx *sql.Tx, now time.Time) (any, error) {
			t, err := teamDirections(ctx, tx, teamID)
			if err != nil {
				return nil, err
			}
			if t.Hub == "" {
				return nil, fmt.Errorf("%w: the team names no hub, so its members have no hub names; aicrew team register names one", ErrInvalid)
			}
			if d.From, err = t.resolve(d.From, !d.On); err != nil {
				return nil, err
			}
			if d.To, err = t.resolve(d.To, !d.On); err != nil {
				return nil, err
			}
			if d.From == d.To && d.From.Kind == EndMember {
				return nil, fmt.Errorf("%w: a member needs no direction to itself", ErrInvalid)
			}
			at := slices.IndexFunc(t.Directions, func(o Direction) bool { return o.ends() == d.ends() })
			wasOn := at >= 0 && t.Directions[at].On
			// A name that became a member's after its direction was recorded
			// can still be turned off, and stays on until then.
			if d.From.Kind == EndName && !wasOn && (d.On || at < 0) && slices.ContainsFunc(t.Members, func(m DirectionMember) bool {
				return !m.Removed && m.Name == d.From.Ref
			}) {
				return nil, fmt.Errorf("%w: that is the name of a member of this team; name the member instead (member:AGENT)", ErrInvalid)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO team_directions (team_id, from_kind, from_ref, to_kind, to_ref, enabled, changed_at)
				VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT DO UPDATE SET enabled = excluded.enabled, changed_at = excluded.changed_at WHERE enabled != excluded.enabled`,
				teamID, d.From.Kind, d.From.Ref, d.To.Kind, d.To.Ref, d.On, formatTime(now)); err != nil {
				return nil, fmt.Errorf("record the direction: %w", err)
			}
			if d.On != wasOn {
				if _, err := tx.ExecContext(ctx, `UPDATE team_rights SET tries = 0, next_try = '' WHERE team_id = ?`, teamID); err != nil {
					return nil, fmt.Errorf("record the direction: %w", err)
				}
			}
			return DirectionSet{Direction: d, Changed: d.On != wasOn}, nil
		},
	}, &out)
	return out, err
}

// GetTeamDirections reads a team's table. The operator only.
func (s *Store) GetTeamDirections(ctx context.Context, c Caller, teamID string) (TeamDirections, error) {
	var t TeamDirections
	if err := requireOperator(c); err != nil {
		return t, err
	}
	err := s.snapshot(ctx, func(q querier) error {
		var err error
		t, err = teamDirections(ctx, q, teamID)
		return err
	})
	return t, err
}

func teamDirections(ctx context.Context, q querier, teamID string) (TeamDirections, error) {
	t := TeamDirections{TeamID: teamID, Rights: map[RightKey]Right{}}
	var notBefore string
	err := q.QueryRowContext(ctx, `SELECT name, hub, `+hubNotBefore+` FROM teams WHERE id = ?`, teamID).Scan(&t.TeamName, &t.Hub, &notBefore)
	if errors.Is(err, sql.ErrNoRows) {
		return t, fmt.Errorf("team %s: %w", teamID, ErrNotFound)
	} else if err == nil {
		t.NotBefore, err = parseOptionalTime(notBefore)
	}
	if err != nil {
		return t, fmt.Errorf("read the team: %w", err)
	}
	if err := eachRow(ctx, q, func(rows *sql.Rows) error {
		var m DirectionMember
		err := rows.Scan(&m.AgentID, &m.Label, &m.Role, &m.Removed, &m.Name)
		t.Members = append(t.Members, m)
		return err
	}, `SELECT m.agent_id, a.label, m.role, m.removed, COALESCE(n.name, '')
		FROM memberships m JOIN agents a ON a.id = m.agent_id
		LEFT JOIN team_names n ON n.team_id = m.team_id AND n.agent_id = m.agent_id
		WHERE m.team_id = ? ORDER BY a.label, m.agent_id`, teamID); err != nil {
		return t, fmt.Errorf("read the team's members: %w", err)
	}
	def := Direction{From: DirectionEnd{Kind: EndCoordinator}, To: DirectionEnd{Kind: EndAll}, On: true}
	t.Directions = []Direction{def}
	if err := eachRow(ctx, q, func(rows *sql.Rows) error {
		var d Direction
		if err := rows.Scan(&d.From.Kind, &d.From.Ref, &d.To.Kind, &d.To.Ref, &d.On); err != nil {
			return err
		}
		if d.Default() {
			t.Directions[0] = d
		} else {
			t.Directions = append(t.Directions, d)
		}
		return nil
	}, `SELECT from_kind, from_ref, to_kind, to_ref, enabled FROM team_directions WHERE team_id = ?
		ORDER BY from_kind, from_ref, to_kind, to_ref`, teamID); err != nil {
		return t, fmt.Errorf("read the team's directions: %w", err)
	}
	if err := eachRow(ctx, q, func(rows *sql.Rows) error {
		var r Right
		var next string
		if err := rows.Scan(&r.ToAgent, &r.ToName, &r.Sender, &r.Given, &r.again, &r.Refusal, &r.tries, &next); err != nil {
			return err
		}
		var err error
		r.nextTry, err = parseOptionalTime(next)
		t.Rights[r.RightKey] = r
		return err
	}, `SELECT to_agent, to_name, sender, given, again, refusal, tries, next_try FROM team_rights WHERE team_id = ?`, teamID); err != nil {
		return t, fmt.Errorf("read the team's rights: %w", err)
	}
	return t, nil
}

// hubNotBefore is the hub's time of a row of teams, "" without one.
const hubNotBefore = `COALESCE((SELECT not_before FROM right_hubs WHERE right_hubs.hub = teams.hub), '')`

// parseOptionalTime reads a time that may be "", the zero time.
func parseOptionalTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return parseTime(s)
}

func eachRow(ctx context.Context, q querier, scan func(*sql.Rows) error, query string, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// RecordTeamName records the hub name an ensure answered for a membership.
// Every right to it, and every right it is the sender of, is given again.
// When the name is another than the recorded one, the rows of rights to the
// old name go: the hub's calls name the recipient by its agent, so a
// withdrawal would act on the new name. The old name is returned then.
func (s *Store) RecordTeamName(ctx context.Context, c Caller, teamID, agentID, name string) (old string, err error) {
	if err := requireReconciler(c); err != nil {
		return "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	err = tx.QueryRowContext(ctx, `SELECT name FROM team_names WHERE team_id = ? AND agent_id = ?`, teamID, agentID).Scan(&old)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("read the member's hub name: %w", err)
	}
	for _, st := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO team_names (team_id, agent_id, name, ensured_at) VALUES (?, ?, ?, ?)
			ON CONFLICT DO UPDATE SET name = excluded.name, ensured_at = excluded.ensured_at`,
			[]any{teamID, agentID, name, formatTime(s.now())}},
		{`DELETE FROM team_rights WHERE team_id = ? AND to_agent = ? AND to_name != ?`, []any{teamID, agentID, name}},
		{`UPDATE team_rights SET again = 1, tries = 0, next_try = '' WHERE team_id = ? AND (to_agent = ? OR sender = ?)`,
			[]any{teamID, agentID, name}},
	} {
		if _, err := tx.ExecContext(ctx, st.query, st.args...); err != nil {
			return "", fmt.Errorf("record the member's hub name: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("record the member's hub name: %w", err)
	}
	if old == name {
		old = ""
	}
	return old, nil
}

// RightTeam is a team whose rights the worker keeps. NotBefore is the time
// its hub gave for the next call, zero without one.
type RightTeam struct {
	TeamID, Hub string
	NotBefore   time.Time
}

// RightTeams lists every team that names a hub.
func (s *Store) RightTeams(ctx context.Context, c Caller) ([]RightTeam, error) {
	if err := requireReconciler(c); err != nil {
		return nil, err
	}
	var out []RightTeam
	err := s.snapshot(ctx, func(q querier) error {
		return eachRow(ctx, q, func(rows *sql.Rows) error {
			var t RightTeam
			var notBefore string
			err := rows.Scan(&t.TeamID, &t.Hub, &notBefore)
			if err == nil {
				t.NotBefore, err = parseOptionalTime(notBefore)
			}
			out = append(out, t)
			return err
		}, `SELECT id, hub, `+hubNotBefore+` FROM teams WHERE hub != '' ORDER BY id`)
	})
	return out, err
}

// HoldRights records the time before which the hub takes no right's call.
// It outlasts a stop of aicrewd, and an earlier time never shortens it.
func (s *Store) HoldRights(ctx context.Context, c Caller, hub string, until time.Time) error {
	if err := requireReconciler(c); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO right_hubs (hub, not_before) VALUES (?, ?)
		ON CONFLICT DO UPDATE SET not_before = max(not_before, excluded.not_before)`, hub, formatTime(until)); err != nil {
		return fmt.Errorf("record the hub's wait: %w", err)
	}
	return nil
}

// RightCall is the one call to the hub that is due next.
type RightCall struct {
	TeamID string
	RightKey
	Give bool // give the right, or withdraw it
}

// NextRight reads the team's table and answers the call that is due now, a
// withdrawal before a giving. The row of a right to be given is written
// before the answer, so a right never stands on the hub without one.
func (s *Store) NextRight(ctx context.Context, c Caller, teamID string) (RightCall, bool, error) {
	if err := requireReconciler(c); err != nil {
		return RightCall{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RightCall{}, false, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	t, err := teamDirections(ctx, tx, teamID)
	if err != nil {
		return RightCall{}, false, err
	}
	call, ok := t.next(s.now())
	if !ok {
		return RightCall{}, false, nil
	}
	if call.Give {
		if _, err := tx.ExecContext(ctx, `INSERT INTO team_rights (team_id, to_agent, to_name, sender) VALUES (?, ?, ?, ?)
			ON CONFLICT DO NOTHING`, teamID, call.ToAgent, call.ToName, call.Sender); err != nil {
			return RightCall{}, false, fmt.Errorf("record the right: %w", err)
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE team_rights SET given = 0`+rightWhere, call.args()...); err != nil {
		return RightCall{}, false, fmt.Errorf("record the withdrawal: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return RightCall{}, false, fmt.Errorf("record the right: %w", err)
	}
	return call, true, nil
}

func (t TeamDirections) next(now time.Time) (RightCall, bool) {
	wanted := t.Wanted()
	var due []RightCall
	for k, r := range t.Rights {
		if _, ok := wanted[k]; !ok && !r.nextTry.After(now) {
			due = append(due, RightCall{TeamID: t.TeamID, RightKey: k})
		}
	}
	if len(due) == 0 {
		for k := range wanted {
			if r := t.Rights[k]; (!r.Given || r.again) && !r.nextTry.After(now) {
				due = append(due, RightCall{TeamID: t.TeamID, RightKey: k, Give: true})
			}
		}
	}
	if len(due) == 0 {
		return RightCall{}, false
	}
	return slices.MinFunc(due, func(a, b RightCall) int {
		return cmp.Or(cmp.Compare(a.ToName, b.ToName), cmp.Compare(a.Sender, b.Sender), cmp.Compare(a.ToAgent, b.ToAgent))
	}), true
}

const rightWhere = ` WHERE team_id = ? AND to_agent = ? AND to_name = ? AND sender = ?`

func (c RightCall) args() []any { return []any{c.TeamID, c.ToAgent, c.ToName, c.Sender} }

// RightDone records that the hub took the call.
func (s *Store) RightDone(ctx context.Context, c Caller, call RightCall) error {
	if err := requireReconciler(c); err != nil {
		return err
	}
	query := `DELETE FROM team_rights` + rightWhere
	if call.Give {
		query = `UPDATE team_rights SET given = 1, again = 0, refusal = '', tries = 0, next_try = ''` + rightWhere
	}
	if _, err := s.db.ExecContext(ctx, query, call.args()...); err != nil {
		return fmt.Errorf("record the hub's answer for a right: %w", err)
	}
	return nil
}

// The wait after a right's refusal: the first, doubled up to the last.
const (
	rightRetryFirst = time.Minute
	rightRetryLast  = 30 * time.Minute
)

// RightRefused records that the hub refused the call with code; the call is
// due again after a wait that grows.
func (s *Store) RightRefused(ctx context.Context, c Caller, call RightCall, code string) error {
	if err := requireReconciler(c); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	var tries int
	err = tx.QueryRowContext(ctx, `SELECT tries FROM team_rights`+rightWhere, call.args()...).Scan(&tries)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // the member's name changed while the hub was asked
	} else if err != nil {
		return fmt.Errorf("read the right: %w", err)
	}
	next := s.now().Add(RetryWait(tries))
	if _, err := tx.ExecContext(ctx, `UPDATE team_rights SET given = 0, refusal = ?, tries = tries + 1, next_try = ?`+rightWhere,
		append([]any{code, formatTime(next)}, call.args()...)...); err != nil {
		return fmt.Errorf("record the hub's refusal of a right: %w", err)
	}
	return tx.Commit()
}

// RetryWait is the wait after the refusal that follows tries earlier ones.
func RetryWait(tries int) time.Duration {
	return min(rightRetryFirst<<min(tries, 10), rightRetryLast)
}
