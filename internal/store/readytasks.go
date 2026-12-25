package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// READY tasks at a coordinator's start (pilot finding #17, 2026-10-14). A
// board.changed announcement is written once; a coordinator that
// acknowledged it in a turn that could not act, and then restarted, had
// nothing in its inbox to start a turn. So when a coordinator session
// starts or resumes, aicrewd writes one lifecycle message for each granted
// project that has READY tasks without an open attempt of the team, listing
// them. aicrewd knows each task's state from the board feed it reads
// (board.go): every page records its tasks' latest states, history too.

// maxReadyListed bounds the tasks one message names; the rest are counted.
const maxReadyListed = 50

// sessionStartLead opens the message a coordinator session's start writes.
const sessionStartLead = "At this coordinator session's start"

// sessionStart is the lead of every project's message at a session's start.
func startLead(ProjectRef) string { return sessionStartLead }

// readyTasksText is the message's text, built from the tasks' IDs alone,
// after lead, which says why it was written.
func readyTasksText(lead, projectID string, tasks []string) string {
	listed := tasks
	more := ""
	if len(listed) > maxReadyListed {
		listed, more = listed[:maxReadyListed], fmt.Sprintf(" and %d more", len(tasks)-maxReadyListed)
	}
	noun := "tasks are"
	if len(tasks) == 1 {
		noun = "task is"
	}
	return fmt.Sprintf("%s, %d %s READY on the board in project %s with no open attempt of the team: %s%s.",
		lead, len(tasks), noun, projectID, strings.Join(listed, ", "), more)
}

// recordBoardTask keeps ch as its task's latest state, unless a later
// revision of the task is already recorded.
func recordBoardTask(ctx context.Context, tx *sql.Tx, hubID string, ch BoardChange) error {
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO board_tasks (hub_id, project_id, task_id, revision, state, at) VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT (hub_id, project_id, task_id) DO UPDATE SET revision = excluded.revision, state = excluded.state, at = excluded.at
		 WHERE excluded.revision > board_tasks.revision`,
		hubID, ch.ProjectID, ch.TaskID, ch.Revision, ch.To, formatTime(ch.At)); err != nil {
		return fmt.Errorf("record the task's board state: %w", err)
	}
	return nil
}

// noticeReadyTasks runs in the transaction that starts or resumes a
// coordinator session of the team, and in the one that closes an attempt
// that held a worker (noticeFreedWorker): for each project the team is
// granted with READY tasks that have no open attempt of the team, it
// writes one message to the team's coordinators listing them after
// lead(project). A message is visible while the team's grants hold its
// project, so its lead names nothing of another project. The task skip is
// never listed (the zero TaskRef skips none).
func noticeReadyTasks(ctx context.Context, tx *sql.Tx, teamID string, lead func(ProjectRef) string, skip TaskRef, now time.Time) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT b.hub_id, b.project_id, b.task_id FROM board_tasks b
		 JOIN team_grants g ON g.team_id = ? AND g.hub_id = b.hub_id AND g.project_id = b.project_id
		 WHERE b.state = ? AND NOT EXISTS (SELECT 1 FROM attempts a WHERE a.team_id = g.team_id AND a.task_hub_id = b.hub_id
		       AND a.task_project_id = b.project_id AND a.task_id = b.task_id AND a.state != 'closed')
		   AND NOT (b.hub_id = ? AND b.project_id = ? AND b.task_id = ?)
		 ORDER BY b.hub_id, b.project_id, b.task_id`, teamID, boardReady, skip.HubID, skip.ProjectID, skip.TaskID)
	if err != nil {
		return fmt.Errorf("list the READY tasks: %w", err)
	}
	var projects []ProjectRef
	tasks := map[ProjectRef][]string{}
	for rows.Next() {
		var p ProjectRef
		var task string
		if err := rows.Scan(&p.HubID, &p.ProjectID, &task); err != nil {
			rows.Close()
			return err
		}
		if tasks[p] == nil {
			projects = append(projects, p)
		}
		tasks[p] = append(tasks[p], task)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(projects) == 0 {
		return nil
	}
	recipients, err := activeCoordinators(ctx, tx, teamID)
	if err != nil || len(recipients) == 0 {
		return err
	}
	for _, p := range projects {
		project := p
		if _, err := insertMessage(ctx, tx, Message{TeamID: teamID, Kind: KindLifecycle, Project: &project,
			Text: readyTasksText(lead(p), p.ProjectID, tasks[p])}, recipients, now); err != nil {
			return err
		}
	}
	return nil
}

// noticeFreedWorker runs in the transaction that closes attempt a, whose
// worker it held: an offer released (withdrawn, declined or after its
// expiry), a stop's release, a finalize, or a recovered close. The worker
// is free, so the coordinators get the READY tasks that wait, as a
// session's start gives them (task 01a23fdc-02b1): without it a task that
// was READY while the worker was busy is named again only at the next
// session start. The closed attempt's own task is never listed: after a
// decline or a withdraw it can still be READY, and naming it would offer
// it to the worker that just let it go, round after round. A claim aimem
// refused closes an attempt that never held the worker; its caller does
// not call this. Only the message of the attempt's own project names the
// attempt, its task and its close reason; another project's says that a
// worker of the team is free, and names the worker, a member of the team.
// A worker held by a pause, its own or the team's, is not called free: the
// lead says that it was paused, in the past tense, since a coordinator held
// by the same pause reads it after the resume.
func noticeFreedWorker(ctx context.Context, tx *sql.Tx, a Attempt, now time.Time) error {
	worker, err := getAgent(ctx, tx, a.WorkerAgentID)
	if err != nil {
		return err
	}
	paused, err := pauseOf(ctx, tx, a.TeamID, a.WorkerAgentID)
	if err != nil {
		return err
	}
	own := ProjectRef{HubID: a.Task.HubID, ProjectID: a.Task.ProjectID}
	lead := func(p ProjectRef) string {
		switch {
		case paused != nil && p == own:
			return fmt.Sprintf("Attempt %s of task %s closed (%s), and its worker %s was paused at that moment",
				a.ID, taskName(a.Task), a.CloseReason, worker.Label)
		case paused != nil:
			return fmt.Sprintf("A worker of the team, %s, has no open attempt and was paused at that moment", worker.Label)
		case p == own:
			return fmt.Sprintf("Attempt %s of task %s closed (%s), so its worker %s is free", a.ID, taskName(a.Task), a.CloseReason, worker.Label)
		}
		return fmt.Sprintf("A worker of the team, %s, is free", worker.Label)
	}
	return noticeReadyTasks(ctx, tx, a.TeamID, lead, a.Task, now)
}
