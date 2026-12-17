package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// The hub's merge jobs (aicrew task 01a2607b-3504; docs/MERGE-RULE.md): one
// record per accepted attempt result, which aicrewd's merge job takes from
// its gate check to a merge, a person, or a close. Only aicrewd's own loop
// (the reconciler caller) reads or writes them. The record is the job's
// write-ahead: "requesting" is written before a merge call and "merged" only
// after a read-back from the forge, so an interrupted job never records a
// merged head as not merged, or a head that is not merged as merged.
//
// The step also records two facts before the act that rests on them, so
// that no read-back rebuilds them afterwards: the pull request an accept
// read (attempts.accepted_pull, beside accepted_head) and the account the
// hub merges under (merge_jobs.hub_account, written with the request).

var schemaV43 = []string{
	`ALTER TABLE attempts ADD COLUMN accepted_pull INTEGER NOT NULL DEFAULT 0`,
	`CREATE TABLE merge_jobs (
		attempt_id    TEXT NOT NULL REFERENCES attempts (id),
		result_seq    INTEGER NOT NULL,
		team_id       TEXT NOT NULL,
		repository    TEXT NOT NULL DEFAULT '',
		pull_number   INTEGER NOT NULL DEFAULT 0,
		head          TEXT NOT NULL DEFAULT '',
		state         TEXT NOT NULL,
		calls         INTEGER NOT NULL DEFAULT 0,
		moves         INTEGER NOT NULL DEFAULT 0,
		wait_since    TEXT NOT NULL DEFAULT '',
		check_head    TEXT NOT NULL DEFAULT '',
		check_state   TEXT NOT NULL DEFAULT '',
		code          TEXT NOT NULL DEFAULT '',
		reason        TEXT NOT NULL DEFAULT '',
		last_error    TEXT NOT NULL DEFAULT '',
		merge_commit  TEXT NOT NULL DEFAULT '',
		merged_by     TEXT NOT NULL DEFAULT '',
		merged_how    TEXT NOT NULL DEFAULT '',
		by_product    INTEGER NOT NULL DEFAULT 0,
		escalation_id TEXT NOT NULL DEFAULT '',
		hub_account   TEXT NOT NULL DEFAULT '',
		created_at    TEXT NOT NULL,
		updated_at    TEXT NOT NULL,
		PRIMARY KEY (attempt_id, result_seq)
	)`,
}

// The states of a merge job (the table of task 01a2607b-3504, S1 to S8).
const (
	MergeChecking   = "checking"
	MergeWaiting    = "waiting"
	MergeDecided    = "decided"
	MergeSignalled  = "signalled"
	MergeRequesting = "requesting"
	MergeMerged     = "merged"
	MergeLeft       = "left"
	MergeClosed     = "closed"
	// MergeDropped is a record whose attempt is no longer accepted, kept
	// only while the bound check still has to be withdrawn.
	MergeDropped = "dropped"
)

// The bound check's state at CheckHead.
const (
	CheckSet      = "set"
	CheckWithdraw = "withdraw"
)

// How a merge was found.
const (
	MergedThroughPull = "pull"
	MergedOutside     = "outside"
	// MergedOtherHead is a merge through the pull request at another head
	// than the record's: Head then names the merged one, never the decided.
	MergedOtherHead = "pull_other_head"
)

// ErrMergeNoLonger is a merge call the store refused at its last check: the
// attempt is no longer accepted with the job's result at the job's head, or
// a stop or a step is in flight. Nothing was written.
var ErrMergeNoLonger = errors.New("the attempt's accept no longer holds for this merge")

// MergeJob is one record.
type MergeJob struct {
	AttemptID    string    `json:"attempt_id"`
	ResultSeq    int64     `json:"result_seq"`
	TeamID       string    `json:"team_id"`
	Repository   string    `json:"repository,omitempty"`
	PullNumber   int64     `json:"pull_number,omitempty"`
	Head         string    `json:"head,omitempty"`
	State        string    `json:"state"`
	Calls        int       `json:"calls,omitempty"`
	Moves        int       `json:"moves,omitempty"`
	WaitSince    time.Time `json:"wait_since,omitzero"`
	CheckHead    string    `json:"check_head,omitempty"`
	CheckState   string    `json:"check_state,omitempty"`
	Code         string    `json:"code,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	LastError    string    `json:"last_error,omitempty"`
	MergeCommit  string    `json:"merge_commit,omitempty"`
	MergedBy     string    `json:"merged_by,omitempty"`
	MergedHow    string    `json:"merged_how,omitempty"`
	ByProduct    bool      `json:"by_product,omitempty"`
	EscalationID string    `json:"escalation_id,omitempty"`
	// HubAccount is the account the hub merges under, read before the
	// first call and written with it: a merge read back is the product's
	// only when that account merged it.
	HubAccount string    `json:"hub_account,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Final says the job does nothing more for its record.
func (j MergeJob) Final() bool {
	return (j.State == MergeMerged || j.State == MergeClosed) && j.CheckState != CheckWithdraw
}

// MergeCandidate is an accepted attempt whose accepted result is its latest
// one and that has a pull request: the job's work.
type MergeCandidate struct {
	Attempt   Attempt
	ResultSeq int64
	// PullNumber is the pull request the accept read, or, for an accept
	// that read none, the one the attempt reported last; 0 when none.
	PullNumber int64
}

// MergeWork is what one tick of the job reads: the accepted attempts and
// every record that is not final.
type MergeWork struct {
	Accepted []MergeCandidate
	Jobs     []MergeJob
	// Attempts are the attempts the records name, by ID, read in the same
	// snapshot, for a record whose attempt is no longer accepted.
	Attempts map[string]Attempt
}

// Now is the store's clock, which the merge job's day of waiting reads.
func (s *Store) Now() time.Time { return s.now() }

func requireMergeJob(c Caller) error {
	if c.kind != callerReconciler {
		return fmt.Errorf("%w: only aicrewd's merge job reads and writes merge jobs", ErrForbidden)
	}
	return nil
}

// MergeWork reads the job's work in one snapshot.
func (s *Store) MergeWork(ctx context.Context, c Caller) (MergeWork, error) {
	if err := requireMergeJob(c); err != nil {
		return MergeWork{}, err
	}
	var out MergeWork
	err := s.snapshot(ctx, func(q querier) error {
		rows, err := q.QueryContext(ctx, `SELECT id FROM attempts WHERE state = ? AND phase = ? AND accepted_result > 0 ORDER BY id`,
			AttemptRunning, PhaseAccepted)
		if err != nil {
			return fmt.Errorf("list accepted attempts: %w", err)
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range ids {
			a, err := getAttempt(ctx, q, id)
			if err != nil {
				return err
			}
			latest, err := latestResult(ctx, q, id)
			if err != nil {
				return err
			}
			// An attempt accepted before its pull request was reported (an
			// accept with no forge identity reads no head) is taken too: the
			// job leaves it for a person rather than never seeing it.
			if latest != a.AcceptedResult {
				continue
			}
			// A result whose record is final needs no look: a look would
			// write a fresh record over it.
			var final int
			if err := q.QueryRowContext(ctx, `SELECT count(*) FROM merge_jobs WHERE attempt_id = ? AND result_seq = ?
				AND state IN ('merged', 'closed') AND check_state != 'withdraw'`, id, a.AcceptedResult).Scan(&final); err != nil {
				return fmt.Errorf("read the merge job of attempt %s: %w", id, err)
			}
			if final > 0 {
				continue
			}
			cand := MergeCandidate{Attempt: a, ResultSeq: a.AcceptedResult}
			p, err := pullSeen(ctx, q, id)
			if err != nil {
				return err
			}
			switch {
			case a.AcceptedPull > 0:
				cand.PullNumber = a.AcceptedPull
			case p != nil:
				cand.PullNumber = p.Number
			}
			out.Accepted = append(out.Accepted, cand)
		}
		out.Jobs, err = mergeJobs(ctx, q, `WHERE NOT (state IN ('merged', 'closed') AND check_state != 'withdraw')`)
		if err != nil {
			return err
		}
		out.Attempts = map[string]Attempt{}
		for _, j := range out.Jobs {
			if _, ok := out.Attempts[j.AttemptID]; ok {
				continue
			}
			a, err := getAttempt(ctx, q, j.AttemptID)
			if err != nil {
				return err
			}
			out.Attempts[j.AttemptID] = a
		}
		return nil
	})
	return out, err
}

// MergeJobs lists every record of attempt id, for a test or a reader.
func (s *Store) MergeJobs(ctx context.Context, c Caller, attemptID string) ([]MergeJob, error) {
	if err := requireMergeJob(c); err != nil {
		return nil, err
	}
	var out []MergeJob
	err := s.snapshot(ctx, func(q querier) (err error) {
		out, err = mergeJobs(ctx, q, `WHERE attempt_id = ?`, attemptID)
		return err
	})
	return out, err
}

const mergeJobColumns = `attempt_id, result_seq, team_id, repository, pull_number, head, state, calls, moves, wait_since,
	check_head, check_state, code, reason, last_error, merge_commit, merged_by, merged_how, by_product, escalation_id,
	hub_account, created_at, updated_at`

func mergeJobs(ctx context.Context, q querier, where string, args ...any) ([]MergeJob, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+mergeJobColumns+` FROM merge_jobs `+where+` ORDER BY attempt_id, result_seq`, args...)
	if err != nil {
		return nil, fmt.Errorf("list merge jobs: %w", err)
	}
	defer rows.Close()
	var out []MergeJob
	for rows.Next() {
		var (
			j                  MergeJob
			wait, created, upd string
			byProduct          int
		)
		if err := rows.Scan(&j.AttemptID, &j.ResultSeq, &j.TeamID, &j.Repository, &j.PullNumber, &j.Head, &j.State,
			&j.Calls, &j.Moves, &wait, &j.CheckHead, &j.CheckState, &j.Code, &j.Reason, &j.LastError, &j.MergeCommit,
			&j.MergedBy, &j.MergedHow, &byProduct, &j.EscalationID, &j.HubAccount, &created, &upd); err != nil {
			return nil, err
		}
		j.ByProduct = byProduct != 0
		for _, f := range []struct {
			s string
			t *time.Time
		}{{wait, &j.WaitSince}, {created, &j.CreatedAt}, {upd, &j.UpdatedAt}} {
			if f.s == "" {
				continue
			}
			if *f.t, err = parseTime(f.s); err != nil {
				return nil, err
			}
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// PutMergeJob writes j as the record of its attempt and result.
func (s *Store) PutMergeJob(ctx context.Context, c Caller, j MergeJob) (MergeJob, error) {
	if err := requireMergeJob(c); err != nil {
		return MergeJob{}, err
	}
	return s.mergeTx(ctx, func(tx *sql.Tx, now time.Time) (MergeJob, error) {
		return putMergeJob(ctx, tx, j, now)
	})
}

// DeleteMergeJob removes a record whose attempt is no longer accepted and
// whose bound check needs nothing more.
func (s *Store) DeleteMergeJob(ctx context.Context, c Caller, attemptID string, resultSeq int64) error {
	if err := requireMergeJob(c); err != nil {
		return err
	}
	_, err := s.mergeTx(ctx, func(tx *sql.Tx, _ time.Time) (MergeJob, error) {
		_, err := tx.ExecContext(ctx, `DELETE FROM merge_jobs WHERE attempt_id = ? AND result_seq = ?`, attemptID, resultSeq)
		return MergeJob{}, err
	})
	return err
}

// BeginMergeCall writes j as requesting, with one more call, only while the
// store's own rows still hold what the decision rested on: the attempt is
// running and accepted, its accepted result is j's and is its latest one,
// its accepted head is j's head, the pull request the accept read (when it
// recorded one: an accept from before schema v43 did not) is j's, and no
// stop or step is in flight. Anything
// else is ErrMergeNoLonger and nothing is written.
func (s *Store) BeginMergeCall(ctx context.Context, c Caller, j MergeJob) (MergeJob, error) {
	if err := requireMergeJob(c); err != nil {
		return MergeJob{}, err
	}
	return s.mergeTx(ctx, func(tx *sql.Tx, now time.Time) (MergeJob, error) {
		a, err := getAttempt(ctx, tx, j.AttemptID)
		if err != nil {
			return MergeJob{}, err
		}
		latest, err := latestResult(ctx, tx, j.AttemptID)
		if err != nil {
			return MergeJob{}, err
		}
		if a.State != AttemptRunning || a.Phase != PhaseAccepted || a.AcceptedResult != j.ResultSeq ||
			latest != j.ResultSeq || a.AcceptedHead == "" || a.AcceptedHead != j.Head || a.Stop != StopNone || a.StepPending() ||
			(a.AcceptedPull > 0 && a.AcceptedPull != j.PullNumber) {
			return MergeJob{}, ErrMergeNoLonger
		}
		j.State, j.Calls = MergeRequesting, j.Calls+1
		return putMergeJob(ctx, tx, j, now)
	})
}

// LeaveMergeJob writes j as left for a person and, when it names no
// escalation yet, raises one for the team in the same transaction: by
// aicrewd itself, with the team's coordinator as its coordinator, so that
// the answer reaches it. A team with no coordinator gets the record without
// an escalation, which a later call raises.
func (s *Store) LeaveMergeJob(ctx context.Context, c Caller, j MergeJob, in EscalationRequest) (MergeJob, error) {
	if err := requireMergeJob(c); err != nil {
		return MergeJob{}, err
	}
	if err := in.validate(); err != nil {
		return MergeJob{}, err
	}
	return s.mergeTx(ctx, func(tx *sql.Tx, now time.Time) (MergeJob, error) {
		j.State = MergeLeft
		if j.EscalationID == "" {
			coords, err := activeCoordinators(ctx, tx, j.TeamID)
			if err != nil {
				return MergeJob{}, err
			}
			if len(coords) > 0 {
				id, err := newID(now)
				if err != nil {
					return MergeJob{}, err
				}
				req, _ := json.Marshal(in)
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO escalations (id, team_id, coordinator_agent_id, session_id, task_hub_id, task_project_id,
					        task_id, attempt_id, blocked_agent_id, request, created_at)
					 VALUES (?, ?, ?, '', ?, ?, ?, ?, '', ?, ?)`,
					id, j.TeamID, coords[0], in.Task.HubID, in.Task.ProjectID, in.Task.TaskID, in.AttemptID,
					string(req), formatTime(now)); err != nil {
					return MergeJob{}, fmt.Errorf("insert escalation: %w", err)
				}
				j.EscalationID = id
			}
		}
		return putMergeJob(ctx, tx, j, now)
	})
}

func (s *Store) mergeTx(ctx context.Context, fn func(tx *sql.Tx, now time.Time) (MergeJob, error)) (MergeJob, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MergeJob{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	j, err := fn(tx, s.now())
	if err != nil {
		return MergeJob{}, err
	}
	if err := tx.Commit(); err != nil {
		return MergeJob{}, fmt.Errorf("commit: %w", err)
	}
	return j, nil
}

func putMergeJob(ctx context.Context, tx *sql.Tx, j MergeJob, now time.Time) (MergeJob, error) {
	if j.AttemptID == "" || j.ResultSeq < 1 || j.TeamID == "" || j.State == "" {
		return MergeJob{}, fmt.Errorf("%w: a merge job names its attempt, result, team and state", ErrInvalid)
	}
	if j.CreatedAt.IsZero() {
		j.CreatedAt = now
	}
	j.UpdatedAt = now
	wait := ""
	if !j.WaitSince.IsZero() {
		wait = formatTime(j.WaitSince)
	}
	byProduct := 0
	if j.ByProduct {
		byProduct = 1
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO merge_jobs (`+mergeJobColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (attempt_id, result_seq) DO UPDATE SET team_id = excluded.team_id, repository = excluded.repository,
			pull_number = excluded.pull_number, head = excluded.head, state = excluded.state, calls = excluded.calls,
			moves = excluded.moves, wait_since = excluded.wait_since, check_head = excluded.check_head,
			check_state = excluded.check_state, code = excluded.code, reason = excluded.reason,
			last_error = excluded.last_error, merge_commit = excluded.merge_commit, merged_by = excluded.merged_by,
			merged_how = excluded.merged_how, by_product = excluded.by_product, escalation_id = excluded.escalation_id,
			hub_account = excluded.hub_account, updated_at = excluded.updated_at`,
		j.AttemptID, j.ResultSeq, j.TeamID, j.Repository, j.PullNumber, j.Head, j.State, j.Calls, j.Moves, wait,
		j.CheckHead, j.CheckState, truncateText(j.Code, 64), truncateText(j.Reason, maxEscalationReason),
		truncateText(j.LastError, 1024), j.MergeCommit, j.MergedBy, j.MergedHow, byProduct, j.EscalationID,
		j.HubAccount, formatTime(j.CreatedAt), formatTime(j.UpdatedAt))
	if err != nil {
		return MergeJob{}, fmt.Errorf("write merge job: %w", err)
	}
	return j, nil
}
