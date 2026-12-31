package agent

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BlackVS/aicrew/internal/forge"
)

// `aicrew-agent serve` (docs/DESIGN-CONTROL-PLANE.md, sections 1.3 to 1.10;
// increment A3): the member's own turn loop. It holds the team session as
// `run` does and runs one headless turn of the client at a time, instead of
// one interactive client and its Stop hook:
//   - a turn starts when the member has unacknowledged messages, or when a
//     worker's attempt is still in work after its last turn (continuation);
//   - at most one turn start per turnGap, so a burst of messages coalesces;
//   - no turn while the team or the member is paused, a limit or a login
//     failure holds the member, or a budget is spent;
//   - three turns of an attempt with no step and no new commit stall it: the
//     loop blocks the attempt through the work step, which tells the
//     coordinator, and gives it no more continuation turns until a message;
//   - a wait on the pull request's gates (waitingOnGates) gets no
//     continuation turn and is no stall;
//   - each turn is a fresh conversation that starts from the brief the
//     launcher writes into its prompt (brief.go; docs/DESIGN-TURNS.md, T1),
//     and is recorded in logs/turns.jsonl.
// While idle it also watches the attempt's pull requests (forge events).

// sessionReadPath is aicrewd's session status, which names the pause and
// the member's open attempt.
const sessionReadPath = "/v1/crew/session"

// memberStatus is the part of the session status the loop reads.
type memberStatus struct {
	Session struct {
		AgentID string `json:"agent_id"`
		TeamID  string `json:"team_id"`
		Role    string `json:"role"`
	} `json:"session"`
	Paused  *PauseNote     `json:"paused"`
	Attempt *memberAttempt `json:"attempt"`
}

// memberAttempt is the member's open attempt as its worker.
type memberAttempt struct {
	ID     string  `json:"id"`
	State  string  `json:"state"`
	Phase  string  `json:"phase"`
	Task   TaskRef `json:"task"`
	Branch string  `json:"branch"`
	// BaseCommit is the commit the attempt's work started from.
	BaseCommit string `json:"base_commit"`
	// Process is the process pin the attempt was offered under, and
	// Repository the repository its work happens in: where its
	// automations are read from (automationsources.go).
	Process    *ProcessPin        `json:"process,omitempty"`
	Repository *attemptRepository `json:"repository,omitempty"`
}

// ProcessPin is an immutable process version: its repository, the commit
// and the manifest within it.
type ProcessPin struct {
	Repository string `json:"repository"`
	Commit     string `json:"commit"`
	Manifest   string `json:"manifest"`
}

// attemptRepository is an attempt's repository as the session status
// reports it.
type attemptRepository struct {
	URL           string `json:"url"`
	DefaultBranch string `json:"default_branch"`
}

// inWork reports whether the attempt is running and being worked on: not
// submitted, blocked, accepted or finalized.
func (a *memberAttempt) inWork() bool {
	return a != nil && a.State == "running" && (a.Phase == "working" || a.Phase == "rework")
}

// turnHost is what the loop asks of the launcher's session; the step
// server is the real one.
type turnHost interface {
	PendingNow(ctx context.Context) ([]PendingMessage, *PauseNote, error)
	Status(ctx context.Context) (memberStatus, error)
	StepsDone() int64
	Do(ctx context.Context, call StepCall) StepAnswer
	PollPulls(ctx context.Context)
	// Inbox reads the member's oldest unacknowledged messages, ReadTask a
	// task over its aimem connection, and Observed is what the forge watch
	// last observed of the watched pull requests: the brief's sources.
	Inbox(ctx context.Context, limit int) ([]inboxMessage, error)
	ReadTask(ctx context.Context, taskID string) (TaskDoc, error)
	Observed() []PullObservation
	// GatesGreenWait says whether the worker's attempt at head waits on
	// the launcher's own gates-green submit (dispatch.go).
	GatesGreenWait(attemptID, head string, now time.Time) bool
	// PushHandoff replaces the attempt's handoff on aicrewd with doc, and
	// ReadHandoff reads it, "" when it has none: the session doc's sync
	// (handoff.go).
	PushHandoff(ctx context.Context, attemptID, doc string) error
	ReadHandoff(ctx context.Context, attemptID string) (string, error)
	// ReportTurn reports a turn's cost to aicrewd, and TurnTotals reads the
	// member's totals there: the day's and the attempt's (turncosts.go).
	ReportTurn(ctx context.Context, r turnReport) error
	TurnTotals(ctx context.Context, attemptID string) (turnTotals, error)
	// ReportHold reports the member's hold to aicrewd, or clears it
	// (holds.go).
	ReportHold(ctx context.Context, r holdReport) error
	// ReportPauseObeyed tells aicrewd that the loop obeys the pause of
	// pausedAt, between turns (pauseobeyed.go).
	ReportPauseObeyed(ctx context.Context, pausedAt time.Time) error
	// OpenAttempts reads the team's open attempts, for a coordinator's
	// brief (turnkinds.go).
	OpenAttempts(ctx context.Context) (OpenAttempts, error)
}

// TurnLoop is one home's turn loop.
type TurnLoop struct {
	Home   string
	Client string // the client's executable
	Env    []string
	Host   turnHost
	Run    func(context.Context, TurnSpec) TurnResult
	Log    *slog.Logger
	Now    func() time.Time
	// Head reads the commit a worktree is at; "" when it cannot.
	Head func(ctx context.Context, worktree string) string
	// Interpreters are the names a coordinator's delivery check looks its
	// interpreter up by; nil means deliveryInterpreters (delivery.go).
	Interpreters []string
	// Clean reports whether a worktree has no uncommitted change to a
	// tracked file; false when it cannot tell, or when it is nil.
	// An untracked file is no change (worktreeClean).
	Clean     func(ctx context.Context, worktree string) bool
	lastStart time.Time
	nextPoll  time.Time
	// holdsUnsupported records that aicrewd answered the holds' route
	// not_found, so the launcher says it once.
	holdsUnsupported bool
	// obeyedSaid is the kind of failure of the pause report last logged,
	// so each kind is said once in a row (pauseobeyed.go).
	obeyedSaid string
	// limitsUnread records a stretch of ticks whose turn limits could not
	// be read, so the launcher says it once.
	limitsUnread bool
	// budgetAbove is the turn budget above the ceiling the launcher last
	// said, so each value is said once.
	budgetAbove float64
	// turnsUnread is the text of the unreadable turns object the launcher
	// last warned of, "" since one that was read.
	turnsUnread string
	// loadSaid is the note on the host's load limit last warned of, with
	// the object's text.
	loadSaid string
	// temps readies the folder of the turns' temporary files before each
	// turn: the launcher's (Engine.turnTemps), or the loop's own when nil.
	temps *turnTemps
	// settingsUnread records a stretch of turns whose toolchain settings
	// could not be written because agent.json could not be read.
	settingsUnread bool
	// briefWithheld records a stretch of ticks whose brief could not be
	// redacted, so the launcher says it once.
	briefWithheld bool
	// red is the redactor of the brief being written (brief).
	red redactor
}

// Loop runs ticks every wakePoll until ctx ends. A turn left running by an
// earlier loop is recorded and counted first (turnrestart.go).
func (l *TurnLoop) Loop(ctx context.Context) error {
	if limits, err := ReadTurnLimits(l.Home); err == nil {
		l.sayLimits(limits)
	}
	st := readTurnState(l.Home)
	if st.Running != nil {
		if err := l.recoverTurn(ctx, &st); err != nil {
			return err
		}
	}
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		l.Tick(ctx)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wakePoll):
		}
	}
}

// sayLimits warns of a turns object that could not be read, at the start and
// when its text changes, of a turn budget above the ceiling, at the start and
// when the value changes, and of a load limit that is not used, likewise.
func (l *TurnLoop) sayLimits(limits TurnLimits) {
	if s := limits.unreadNotice(); s != "" && limits.UnreadText != l.turnsUnread {
		l.Log.Warn(s)
	}
	l.turnsUnread = limits.UnreadText
	if s := limits.budgetNotice(); s != "" && limits.TurnBudgetAbove != l.budgetAbove {
		l.Log.Warn(s)
	}
	l.budgetAbove = limits.TurnBudgetAbove
	said := limits.Load.Note + limits.Load.noted
	if limits.Load.Note != "" && said != l.loadSaid {
		l.Log.Warn(limits.Load.Note)
	}
	l.loadSaid = said
}

// turnEnv is the environment of a turn that starts now: Env, which the loop
// has from its start, with the temporary-file variables as the folder is now.
func (l *TurnLoop) turnEnv() []string {
	if l.temps == nil {
		l.temps = &turnTemps{home: l.Home, log: l.Log}
	}
	return l.temps.environ(l.Env)
}

// Tick decides whether the member is due a turn now and runs it.
func (l *TurnLoop) Tick(ctx context.Context) {
	now := l.Now()
	if !now.Before(l.nextPoll) {
		l.Host.PollPulls(ctx)
		l.nextPoll = l.Now().Add(forgePoll)
	}
	st := readTurnState(l.Home)
	l.syncHold(ctx, &st)
	if now.Before(st.HoldUntil) {
		// A pause during a backoff still clears the count: a resume
		// leaves no trace to read later.
		// So does a read that no longer lists a message the count
		// began with. The backoff stands either way.
		// Every tick of a backoff reads the pause, so a held member reports
		// the pause it obeys as one between turns does.
		if pending, paused, err := l.Host.PendingNow(ctx); err == nil {
			if st.Unacked != nil || len(st.Stuck) > 0 {
				if paused != nil {
					l.clearUnacked(&st, "the member or its team was paused")
					l.clearStuck(&st)
				} else {
					l.noteGone(&st, pending)
				}
				l.syncHold(ctx, &st)
			}
			l.obeyPause(ctx, paused)
		}
		return
	}
	pending, paused, err := l.Host.PendingNow(ctx)
	if err != nil {
		return
	}
	if paused != nil {
		l.clearUnacked(&st, "the member or its team was paused")
		l.clearStuck(&st)
		l.syncHold(ctx, &st)
		l.obeyPause(ctx, paused)
		return
	}
	l.noteGone(&st, pending)
	status, err := l.Host.Status(ctx)
	if err != nil {
		return
	}
	if status.Paused != nil {
		l.clearUnacked(&st, "the member or its team was paused")
		l.clearStuck(&st)
		l.syncHold(ctx, &st)
		l.obeyPause(ctx, status.Paused)
		return
	}
	attempt := status.Attempt
	if attempt != nil && attempt.State == "closed" {
		attempt = nil
	}
	// A coordinator's delivery checks are the launcher's: the messages
	// that ask for one are kept from the turn gate, the count of
	// unacknowledged turns and the brief while it runs (delivery.go).
	var held heldMessages
	var deliveryLines, handed []string
	var escalations *escalationPage
	if status.Session.Role == "coordinator" {
		before := deliveryState(st)
		pending, held, deliveryLines, handed = l.deliveries(ctx, &st, pending)
		l.uncountHeld(&st, held)
		// A stuck set's messages wait for its raise and acknowledgement,
		// and start no turn (stuck.go).
		escalations = l.advanceStuck(ctx, &st, pending)
		if ids := stuckHeld(st); len(ids) > 0 {
			if held == nil {
				held = heldMessages{}
			}
			for _, id := range ids {
				held[id] = true
			}
			pending = slices.DeleteFunc(pending, func(m PendingMessage) bool { return held[m.ID] })
		}
		if !bytes.Equal(before, deliveryState(st)) {
			if err := writeTurnState(l.Home, st); err != nil {
				l.Log.Warn("record the turn state", "error", err.Error())
			}
		}
	}
	// Whether the state knew the attempt before this tick touched it.
	knownAttempt := attempt != nil && st.Attempts[attempt.ID] != nil
	limits, err := ReadTurnLimits(l.Home)
	if err != nil {
		// Defaults would run a turn with another model or budget, or
		// hold the member against a budget it does not have.
		if !l.limitsUnread {
			l.Log.Warn("the turn limits could not be read: no turn starts and no hold is set until they are", "error", err.Error())
			l.limitsUnread = true
		}
		return
	}
	if l.limitsUnread {
		l.Log.Info("the turn limits are read again")
		l.limitsUnread = false
	}
	l.sayLimits(limits)
	var trigger string
	continuation := false
	switch {
	case len(pending) > 0:
		trigger = pendingSummary(pending)
	case len(stuckDue(st)) > 0:
		due := stuckDue(st)
		trigger = fmt.Sprintf("the escalation(s) of %d stuck set(s) are answered (%s)", len(due), someIDs(due, "; "))
	case len(wakers(&st, handed)) > 0:
		trigger = "the launcher's delivery checks need you"
		if ids := slices.DeleteFunc(wakers(&st, handed), func(s string) bool { return s == "" }); len(ids) > 0 {
			trigger = "the launcher's delivery check of attempt(s) " + someIDs(ids, ", ") + " is not confirmed"
		}
	case attempt.inWork() && st.Continue == attempt.ID:
		a := st.attempt(attempt.ID)
		if a.Stalled || a.Continuations >= limits.MaxContinuations {
			return
		}
		// A wait on the pull request's gates costs no turn: the
		// continuation comes once they move, or a message comes first.
		if l.waitingOnGates(ctx, attempt) {
			return
		}
		trigger, continuation = "a continuation of attempt "+attempt.ID, true
	default:
		return
	}
	if now.Sub(l.lastStart) < turnGap {
		return
	}
	// A turn whose only cause is messages earlier turns left
	// unacknowledged waits, and a held member gets one a day or one per
	// new message (unacked.go).
	if unackedCountable(st, pending, continuation, attempt) && now.Before(unackedDue(st, pending, limits.UnackedWait)) {
		return
	}
	day := dayOf(now)
	l.reportTurns(ctx, &st)
	if !l.pullTotals(ctx, &st, day, attempt, knownAttempt) {
		l.hold(&st, now.Add(time.Minute), "the budgets' totals were not read from aicrewd")
		return
	}
	if st.Days[day] >= limits.DailyBudgetUSD {
		setHold(&st, &holdReport{Kind: holdDailyBudget, SpentUSD: st.Days[day], LimitUSD: limits.DailyBudgetUSD,
			NextCheck: nextDay(now)})
		l.hold(&st, nextDay(now), "the daily budget is spent")
		l.syncHold(ctx, &st)
		return
	}
	if attempt != nil && st.attempt(attempt.ID).CostUSD >= limits.AttemptBudgetUSD {
		setHold(&st, &holdReport{Kind: holdAttemptBudget, AttemptID: attempt.ID, SpentUSD: st.attempt(attempt.ID).CostUSD,
			LimitUSD: limits.AttemptBudgetUSD, NextCheck: now.Add(time.Hour)})
		l.hold(&st, now.Add(time.Hour), "attempt "+attempt.ID+"'s budget is spent")
		l.syncHold(ctx, &st)
		return
	}
	// The brief is redacted with the home's tokens read once, here, before
	// anything of the turn is set: a brief that cannot be redacted is not
	// written with the notice in it (its messages would count as carried),
	// so no turn starts and no hold changes.
	red, err := loadRedactor(l.Home)
	if err != nil {
		if !l.briefWithheld {
			l.Log.Warn("the brief could not be redacted: no turn starts until the home's settings and credentials are read",
				"error", err.Error())
			l.briefWithheld = true
		}
		return
	}
	if l.briefWithheld {
		l.Log.Info("the home's settings and credentials are read again")
		l.briefWithheld = false
	}
	// The admitted turn ends the hold aicrewd shows, but for the count's,
	// which only an acknowledgement or a pause ends.
	setHold(&st, unackedHold(st))
	l.syncHold(ctx, &st)
	l.lastStart = now
	l.turn(ctx, &st, status, attempt, trigger, pending, continuation, limits, held, deliveryLines, handed, escalations, red)
}

// settingsFile is the per-turn settings of a member in role. A coordinator's
// file that is missing, in a home not rejoined since an upgrade, falls back
// to the common one, which admits less, and says so: a missing --settings
// file would fail every turn. A worker whose team selects a toolchain gets
// WorkerToolchainSettingsFile, written now from the team record; a
// coordinator never does.
func (l *TurnLoop) settingsFile(role string) string {
	f := TurnSettingsFor(role)
	if f == TurnSettingsFile {
		if role == "worker" {
			return l.workerSettings()
		}
		return f
	}
	if _, err := os.Stat(filepath.Join(l.Home, filepath.FromSlash(f))); err != nil {
		l.Log.Warn("the role's per-turn settings are missing: the turn runs with the common ones; rerun "+
			"`aicrew-agent join --home HOME` to write them", "file", f)
		return TurnSettingsFile
	}
	return f
}

// workerSettings writes a worker's settings with its team's toolchains and
// names the file, or names the common one when the team selects none or the
// file cannot be written.
func (l *TurnLoop) workerSettings() string {
	names, unknown, err := teamToolchains(l.Home)
	if err != nil {
		l.Log.Warn("the team record was not read: the turn runs with the common settings", "error", err.Error())
		return TurnSettingsFile
	}
	if len(unknown) > 0 {
		l.Log.Warn("the team selects a toolchain this aicrew-agent does not know; upgrade it", "toolchains",
			strings.Join(unknown, ","))
	}
	path := filepath.Join(l.Home, filepath.FromSlash(WorkerToolchainSettingsFile))
	if len(names) == 0 {
		// A selection cleared since the last turn leaves no file behind.
		_ = os.Remove(path)
		return TurnSettingsFile
	}
	content, err := workerToolchainSettings(l.Home, names)
	if err != nil {
		if !l.settingsUnread {
			l.Log.Warn("agent.json was not read: turns run with the common settings until it is", "error", err.Error())
			l.settingsUnread = true
		}
		return TurnSettingsFile
	}
	l.settingsUnread = false
	if err := writeAtomic(path, []byte(content)); err != nil {
		l.Log.Warn("the worker's toolchain settings were not written: the turn runs with the common ones",
			"error", err.Error())
		return TurnSettingsFile
	}
	return WorkerToolchainSettingsFile
}

// hold gives the member no turn before until, and says why once.
func (l *TurnLoop) hold(st *turnState, until time.Time, why string) {
	if st.Hold != why {
		l.Log.Warn("no turn: "+why, "until", until.Format(time.RFC3339))
	}
	st.HoldUntil, st.Hold = until, why
	if err := writeTurnState(l.Home, *st); err != nil {
		l.Log.Warn("record the turn state", "error", err.Error())
	}
}

// turn runs one turn and records it. Every turn is a fresh conversation
// (docs/DESIGN-TURNS.md, T1) whose prompt is the brief written now.
func (l *TurnLoop) turn(ctx context.Context, st *turnState, status memberStatus, attempt *memberAttempt, trigger string,
	pending []PendingMessage, continuation bool, limits TurnLimits, held heldMessages, deliveryLines, handed []string,
	escalations *escalationPage, red redactor) {
	now := l.Now()
	var a *attemptTurns
	if attempt != nil {
		a = st.attempt(attempt.ID)
	}
	rec := TurnRecord{ID: newUUID(), AgentID: status.Session.AgentID, TeamID: status.Session.TeamID, Trigger: trigger,
		Role: status.Session.Role, Client: "claude", Model: limits.Model, Conversation: newUUID(),
		StartedAt: now, Denials: []string{}}
	if attempt != nil {
		task := attempt.Task
		rec.AttemptID, rec.Task = attempt.ID, &task
	}
	st.Running, st.RunningBudgetUSD, st.RunningNoStream = &rec, limits.TurnBudgetUSD, false
	if err := writeTurnState(l.Home, *st); err != nil {
		l.Log.Warn("record the turn state", "error", err.Error())
	}
	head := ""
	if attempt != nil {
		head = l.head(ctx, attempt.ID)
	}
	before := l.Host.StepsDone()
	// A worker's session doc: readied before the brief, which carries its
	// CURRENT ATTEMPT section, and compared after the turn.
	worker, opened := status.Session.Role == "worker", attempt != nil
	var doc *handoffDoc
	if worker {
		if d, ok := l.prepareHandoff(ctx, st, attempt); ok {
			doc = &d
		}
		// The section's attempt is saved with the doc it describes, so a
		// launcher stopped during the turn does not archive the open
		// attempt's section on its next start.
		if err := writeTurnState(l.Home, *st); err != nil {
			l.Log.Warn("record the turn state", "error", err.Error())
		}
	}
	sectionBefore := ""
	if doc != nil {
		sectionBefore = sectionHash(*doc)
	}
	countable := unackedCountable(*st, pending, continuation, attempt)
	var unacked *unackedState
	if countable {
		unacked = st.Unacked
	}
	var stuck []*stuckSet
	if status.Session.Role == "coordinator" {
		stuck = st.Stuck
	}
	out := l.brief(ctx, briefInput{red: red, status: status, attempt: attempt, trigger: trigger,
		pending: pending, continuation: continuation, handoff: doc, unacked: unacked, held: held, deliveries: deliveryLines,
		stuck: stuck, escalations: escalations, load: limits.Load})
	brief, carried, whole, delivered, stuckShown := out.text, out.ids, out.whole, out.delivered, out.stuckCarried
	coordinator := status.Session.Role == "coordinator"
	if coordinator {
		// The causes as the launcher read them before the turn.
		rec.Causes = l.causesOf(ctx, pending, out.msgs, out.open, st.Deliveries)
	}
	// The running turn names the brief's messages and its causes before
	// the brief is handed over, so a turn found running at a restart names
	// them too.
	if rec.BriefMessages = carried; len(carried) > 0 || len(rec.Causes) > 0 {
		if err := writeTurnState(l.Home, *st); err != nil {
			l.Log.Warn("record the turn state", "error", err.Error())
		}
	}
	l.Log.Info("turn started", "turn", rec.ID, "trigger", trigger, "conversation", rec.Conversation,
		"brief_bytes", len(brief))
	transcript, closeTranscript := openTranscript(l.Home, rec.ID)
	if transcript == nil {
		// Without this a restart would take the missing file for a client
		// that never started.
		st.RunningNoStream = true
		if err := writeTurnState(l.Home, *st); err != nil {
			l.Log.Warn("record the turn state", "error", err.Error())
		}
	}
	res := l.Run(ctx, TurnSpec{Client: l.Client, Home: l.Home, Env: l.turnEnv(), Prompt: TurnPrompt(brief),
		Settings: l.settingsFile(status.Session.Role), Conversation: rec.Conversation, Model: limits.Model,
		BudgetUSD: limits.TurnBudgetUSD, Timeout: limits.TurnTimeout, Transcript: transcript})
	closeTranscript()
	// A turn that ran with the delivery lines whole in its brief got them.
	// One that ran on the launcher's own wake (nothing pending) without
	// them used the wake: the lines wait for a turn a message starts.
	if turnRan(res.Outcome, res.LimitKind, res.LoopStopping) {
		// A turn that ran with an answered stuck set's section whole had
		// its messages and where its answer is (stuck.go).
		for _, s := range st.Stuck {
			if slices.Contains(stuckShown, s.ID) {
				s.Carried = true
			}
		}
		switch {
		case delivered:
			toldDeliveries(st, handed, l.Now())
		case len(pending) == 0 && !continuation:
			wokeDeliveries(st, handed, l.Now())
		}
	}
	rec.EndedAt = l.Now()
	rec.DurationMS = rec.EndedAt.Sub(rec.StartedAt).Milliseconds()
	rec.Error, rec.LimitKind, rec.ResetAt = res.Error, res.LimitKind, res.ResetAt
	rec.end(res.Outcome)
	rec.Summary = res.Summary
	l.priceRecord(&rec, res)
	if res.Denials != nil {
		rec.Denials = res.Denials
	}
	rec.Steps = int(l.Host.StepsDone() - before)
	after, afterErr := l.Host.Status(ctx)
	if afterErr == nil && attempt == nil && after.Attempt != nil && after.Attempt.State != "closed" {
		// The turn opened an attempt (an accepted offer, a claim): the
		// turn is the attempt's first, with its cost charged to it.
		attempt = after.Attempt
		task := attempt.Task
		rec.AttemptID, rec.Task = attempt.ID, &task
		a = st.attempt(attempt.ID)
	}
	// A turn that left its member an attempt in work was not one on the
	// messages alone. The pending read after the turn comes before its
	// record, which a coordinator's turn takes what it acknowledged and
	// section 5.1's result from.
	readAfter := countable && (afterErr != nil || !boundedAttempt(*st, after.Attempt))
	var again []PendingMessage
	var paused *PauseNote
	var againErr error
	if readAfter {
		again, paused, againErr = l.Host.PendingNow(ctx)
		again = slices.DeleteFunc(again, func(m PendingMessage) bool { return held[m.ID] })
	}
	if coordinator {
		read := readAfter && againErr == nil && paused == nil
		if read {
			acked := acknowledgedOf(rec.Causes, again)
			rec.Acknowledged = &acked
		}
		nc := noChange(st.Unacked, rec, pending, again, countable, read, res.LoopStopping)
		if readAfter && againErr == nil && paused != nil {
			nc.Why = whyPaused
		}
		rec.ChangedNothing = &nc
	}
	if err := appendTurnRecord(l.Home, rec); err != nil {
		l.Log.Warn("record the turn", "error", err.Error())
	}
	l.Log.Info("turn ended", "turn", rec.ID, "outcome", rec.Outcome, "cost_usd", rec.CostUSD,
		"cost_source", rec.CostSource, "cost_note", rec.CostNote, "steps", rec.Steps,
		"denials", len(rec.Denials))

	st.Running, st.RunningBudgetUSD, st.RunningNoStream = nil, 0, false
	attemptID := ""
	if attempt != nil {
		attemptID = attempt.ID
	}
	st.spend(dayOf(now), attemptID, rec.CostUSD)
	l.queueReport(st, rec)
	l.reportTurns(ctx, st)
	l.afterOutcome(st, res)
	// A pending read that fails counts the turn as one that acknowledged
	// nothing; the next read that succeeds clears the count if a stuck
	// message is gone.
	if readAfter {
		switch {
		case againErr != nil:
			l.countUnacked(st, rec, pending, nil, false, res.LoopStopping)
		case paused != nil:
			l.clearUnacked(st, "the member or its team was paused")
			l.clearStuck(st)
		default:
			l.countUnacked(st, rec, pending, again, true, res.LoopStopping)
			if coordinator && rec.ChangedNothing.Result {
				l.stopRepeated(ctx, st, rec, again, whole)
			}
		}
	}
	setHold(st, firstHold(outcomeHold(*st, res, attemptID), unackedHold(*st)))
	l.syncHold(ctx, st)
	if a != nil {
		if !continuation {
			a.Stalled = false
		} else {
			a.Continuations++
		}
		newHead := l.head(ctx, attempt.ID)
		if rec.Steps > 0 || (newHead != "" && newHead != head) {
			a.NoProgress = 0
		} else if res.Outcome == TurnFinished {
			a.NoProgress++
		}
		if worker {
			// A turn that started without its doc is only recorded.
			l.handoffAfterTurn(ctx, attempt.ID, a, rec, sectionBefore, head, newHead, opened && doc != nil)
		}
		a.Head = newHead
		// A turn that leaves the attempt waiting on its pull request's
		// gates has done its part: the wait is not a stall.
		if worker && l.waitingOnGates(ctx, attempt) {
			a.NoProgress, a.Unchanged = 0, 0
		}
	}
	st.Continue = ""
	polled := false
	if afterErr == nil && after.Attempt.inWork() {
		st.Continue = after.Attempt.ID
		if a != nil && after.Attempt.ID == attemptID && !a.Stalled {
			// Before a worker's attempt is stalled, the watched pull
			// requests are read once: the turn may have posted the review
			// that makes it wait on the launcher's submit (01a206f8-24d0).
			if worker && (a.NoProgress >= stallTurns || a.Unchanged >= handoffStallTurns) {
				l.Host.PollPulls(ctx)
				l.nextPoll, polled = l.Now().Add(forgePoll), true
				if l.waitingOnGates(ctx, attempt) {
					a.NoProgress, a.Unchanged = 0, 0
				}
			}
			switch {
			case a.NoProgress >= stallTurns:
				l.stall(ctx, after.Attempt, a, fmt.Sprintf(
					"The turn loop stalled this attempt: %d turns in a row made no step and no new commit.", stallTurns))
				st.Continue = ""
			case a.Unchanged >= handoffStallTurns:
				l.stall(ctx, after.Attempt, a, fmt.Sprintf("The turn loop stalled this attempt: %d turns in a row made "+
					"no step and left the CURRENT ATTEMPT section of docs/HANDOFF.md unchanged.", handoffStallTurns))
				st.Continue = ""
			}
		}
	}
	// A worker's turn may have moved its pull request, its review posted:
	// the next Tick reads the watched pull requests before it decides on a
	// continuation, so the wait on the gates sees what the turn did, unless
	// the read before a stall just did.
	if worker && st.Continue != "" && !polled {
		l.nextPoll = time.Time{}
	}
	if err := writeTurnState(l.Home, *st); err != nil {
		l.Log.Warn("record the turn state", "error", err.Error())
	}
}

// afterOutcome holds the member after a turn that hit a limit, a login
// failure, a model its provider does not serve or a failure (1.6, 3.4):
// until the provider's reset time, or for a backoff that doubles from an
// hour (a minute after a failure) up to 8 hours (30 minutes after a
// failure). A finished turn clears the backoff.
func (l *TurnLoop) afterOutcome(st *turnState, res TurnResult) {
	now := l.Now()
	switch {
	case res.Outcome == TurnFinished || res.Outcome == TurnStopped || (res.Outcome == TurnLimitReached && res.LimitKind == "budget"):
		st.Backoff, st.Hold, st.HoldUntil = 0, "", time.Time{}
	case res.Outcome == TurnLimitReached && res.ResetAt.After(now):
		st.HoldUntil, st.Hold, st.Backoff = res.ResetAt, "the provider's limit", 0
	case res.Outcome == TurnLimitReached || res.Outcome == TurnNeedsLogin || res.Outcome == TurnModelUnavailable:
		st.Backoff = nextBackoff(st.Backoff, time.Hour, 8*time.Hour)
		st.HoldUntil, st.Hold = now.Add(st.Backoff), res.Outcome
	default:
		st.Backoff = nextBackoff(st.Backoff, time.Minute, 30*time.Minute)
		st.HoldUntil, st.Hold = now.Add(st.Backoff), res.Outcome
	}
	if st.Hold != "" {
		l.Log.Warn("no turn before "+st.HoldUntil.Format(time.RFC3339), "reason", st.Hold, "error", res.Error)
	}
}

func nextBackoff(cur, base, ceiling time.Duration) time.Duration {
	if cur < base {
		return base
	}
	return min(cur*2, ceiling)
}

// stall blocks the attempt through the work step, with detail as the
// blocker: three turns made no step and no commit, or two made no step and
// left the handoff unchanged. The block's lifecycle message tells the
// coordinator, which decides what the stall means, as it decides any block.
func (l *TurnLoop) stall(ctx context.Context, attempt *memberAttempt, a *attemptTurns, detail string) {
	a.Stalled = true
	body, _ := json.Marshal(map[string]string{"intent": "block", "detail": detail})
	ans := l.Host.Do(ctx, StepCall{Op: "work", AttemptID: attempt.ID, TaskID: attempt.Task.TaskID, Body: body})
	if !ans.OK {
		msg := ""
		if ans.Error != nil {
			msg = ans.Error.Message
		}
		l.Log.Warn("the stalled attempt was not blocked; it gets no continuation turns until a message",
			"attempt", attempt.ID, "error", msg)
		return
	}
	l.Log.Warn("the attempt stalled and was blocked", "attempt", attempt.ID)
}

// TurnTranscriptDir holds each turn's raw stream, relative to the home:
// logs/turns/<turn id>.jsonl, owner-only. It is the home's own log and is
// never sent anywhere (4.3, D7).
const TurnTranscriptDir = "logs/turns"

// openTranscript opens the turn's transcript file, or nil when it cannot.
func openTranscript(home, turnID string) (io.Writer, func()) {
	dir := filepath.Join(home, filepath.FromSlash(TurnTranscriptDir))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, func() {}
	}
	f, err := os.OpenFile(filepath.Join(dir, turnID+".jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, func() {}
	}
	return f, func() { f.Close() }
}

// head is the commit the attempt's worktree is at, or "".
// waitingOnGates reports whether the attempt waits on its pull request's
// gates, the harness's states of docs/DESIGN-TURNS.md 4.2 (checking,
// external-review, gates), where a turn has nothing to do. The worktree is
// clean (no change to a tracked file), and a watched pull request, as last
// observed, is open at its head (all the work is committed and pushed); no
// external review at the head blocks it and no check failed; and the
// external review is requested or in progress, or the checks are pending.
// It also waits while both reviews are READY at the head with CI green and
// the launcher's gates-green is to submit, within that wait's bound
// (GatesGreenWait).
func (l *TurnLoop) waitingOnGates(ctx context.Context, attempt *memberAttempt) bool {
	observed := l.Host.Observed()
	if len(observed) == 0 {
		return false
	}
	head := l.head(ctx, attempt.ID)
	if head == "" || l.Clean == nil || !l.Clean(ctx, filepath.Join(l.Home, "worktrees", attempt.ID)) {
		return false
	}
	// Both reviews READY at the head and CI green, with gates-green in
	// the set: the launcher submits, within its bound (01a206f8-24d0).
	if l.Host.GatesGreenWait(attempt.ID, head, l.Now()) {
		return true
	}
	for _, o := range observed {
		if o.State != forge.PullOpen || o.HeadCommit != head || o.Checks == forge.ChecksFailure ||
			(o.Review != nil && o.Review.AtHead && o.Review.Blocker) {
			continue
		}
		if slices.Contains(o.Labels, labelReviewRequest) || slices.Contains(o.Labels, labelReviewing) ||
			o.Checks == forge.ChecksPending {
			return true
		}
	}
	return false
}

// labelReviewRequest is the label that asks for the external review.
const labelReviewRequest = "review-this"

func (l *TurnLoop) head(ctx context.Context, attemptID string) string {
	if l.Head == nil {
		return ""
	}
	return l.Head(ctx, filepath.Join(l.Home, "worktrees", attemptID))
}

// worktreeHead reads a worktree's HEAD with git.
func worktreeHead(ctx context.Context, worktree string) string {
	if _, err := os.Stat(worktree); err != nil {
		return ""
	}
	out, err := execGit(ctx, worktree, gitEnv, "rev-parse", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// worktreeClean reports whether a worktree has no uncommitted change to a
// tracked file (modified, staged, deleted or renamed); false when git
// cannot tell. An untracked file is no change: the guidance has a worker
// write its pull request's text and its review into files it posts from
// the worktree (commands.go, crew-submit), the only place a turn may write
// them, and the launcher's gates-green submits on the forge's head without
// reading the worktree (01a20b66-0f78).
func worktreeClean(ctx context.Context, worktree string) bool {
	if _, err := os.Stat(worktree); err != nil {
		return false
	}
	out, err := execGit(ctx, worktree, gitEnv, "status", "--porcelain", "--untracked-files=no")
	return err == nil && strings.TrimSpace(out) == ""
}

// pendingSummary names what started a turn: the messages' kinds and ids,
// never their text.
func pendingSummary(pending []PendingMessage) string {
	kinds := map[string]int{}
	var ids []string
	for _, p := range pending {
		kinds[p.Kind]++
		if len(ids) < 10 {
			ids = append(ids, p.ID)
		}
	}
	var parts []string
	for _, k := range []string{"action.needed", "lifecycle", "message"} {
		if n := kinds[k]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, k))
		}
	}
	return fmt.Sprintf("%d new message(s) in your inbox (%s; ids %s)", len(pending), strings.Join(parts, ", "),
		strings.Join(ids, ", "))
}

// maxTriggerIDs is how many ids a turn's trigger names; the line comes
// before the brief's uncut sections, so it must not grow with their count.
const maxTriggerIDs = 3

// someIDs names at most maxTriggerIDs of ids, and how many more there are.
func someIDs(ids []string, sep string) string {
	if len(ids) <= maxTriggerIDs {
		return strings.Join(ids, sep)
	}
	return fmt.Sprintf("%s%sand %d more", strings.Join(ids[:maxTriggerIDs], sep), sep, len(ids)-maxTriggerIDs)
}

func nextDay(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC)
}

// newUUID is a random version 4 UUID, the form Claude Code takes for a
// conversation's ID.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// The step server is the loop's host.

// PendingNow reads the member's pending messages once, with the pause.
func (s *StepServer) PendingNow(ctx context.Context) ([]PendingMessage, *PauseNote, error) {
	raw, err := s.local.Read(ctx, s.driver.Session.stepToken(), inboxPendingPath)
	if err != nil {
		return nil, nil, err
	}
	var out struct {
		Pending []PendingMessage `json:"pending"`
		Paused  *PauseNote       `json:"paused"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, nil, err
	}
	return out.Pending, out.Paused, nil
}

// Status reads the session status: the pause and the open attempt.
func (s *StepServer) Status(ctx context.Context) (memberStatus, error) {
	raw, err := s.local.Read(ctx, s.driver.Session.stepToken(), sessionReadPath)
	if err != nil {
		return memberStatus{}, err
	}
	var st memberStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return memberStatus{}, err
	}
	return st, nil
}

// StepsDone is how many attempt steps the channel has run.
func (s *StepServer) StepsDone() int64 { return s.steps.Load() }

// Do runs one step call as the channel does, one step at a time.
func (s *StepServer) Do(ctx context.Context, call StepCall) StepAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	call.Version = 1
	return s.handle(cctx, call)
}

// PollPulls reads and reports the watched pull requests (forgewatch.go).
func (s *StepServer) PollPulls(ctx context.Context) { s.pollPulls(ctx) }

// Inbox reads the member's oldest unacknowledged messages for the brief;
// aicrewd records them as delivered, as it does for the inbox command.
func (s *StepServer) Inbox(ctx context.Context, limit int) ([]inboxMessage, error) {
	raw, err := s.local.Inbox(ctx, s.driver.Session.stepToken(), limit)
	if err != nil {
		return nil, err
	}
	var out struct {
		Messages []inboxMessage `json:"messages"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("the inbox is not the expected JSON: %w", err)
	}
	return out.Messages, nil
}

// ReadTask reads a task over the member's aimem connection, for the
// attempt's task snapshot.
func (s *StepServer) ReadTask(ctx context.Context, taskID string) (TaskDoc, error) {
	return s.driver.Aimem.GetTask(ctx, s.driver.Session.stepAimemFile(), taskID)
}

// handoffRoute is the attempt's handoff on aicrewd (CREW-CONTRACT.md, "The
// attempt's handoff").
func handoffRoute(attemptID string) string {
	return attemptsPath + "/" + url.PathEscape(attemptID) + "/handoff"
}

// PushHandoff replaces the attempt's handoff on aicrewd, as the launcher's
// session.
func (s *StepServer) PushHandoff(ctx context.Context, attemptID, doc string) error {
	body, err := json.Marshal(map[string]string{"handoff": doc})
	if err != nil {
		return err
	}
	_, err = s.local.LocalStep(ctx, newKey("handoff"), s.driver.Session.stepToken(), handoffRoute(attemptID), body)
	return err
}

// ReadHandoff reads the attempt's handoff from aicrewd, "" when it has none.
func (s *StepServer) ReadHandoff(ctx context.Context, attemptID string) (string, error) {
	raw, err := s.local.Read(ctx, s.driver.Session.stepToken(), handoffRoute(attemptID))
	if err != nil {
		return "", err
	}
	var out struct {
		Handoff string `json:"handoff"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("the handoff is not the expected JSON: %w", err)
	}
	return out.Handoff, nil
}

// ErrNotTurnsHome refuses serve on a home whose wake mode is not turns.
var ErrNotTurnsHome = errors.New("this home is not in turns mode")

// ServeHome runs the home's turn loop under its team session until a stop
// (an interrupt or SIGTERM) or the session's end, then leaves the session
// as `run` does when its client exits. While aicrewd refuses the member's
// entry it waits and asks again (startWaiting); a stop then ends it as one
// does later. A turn running at the stop is ended and recorded as stopped.
// client is the Claude Code executable.
func ServeHome(ctx context.Context, e *Engine, client string, signals <-chan os.Signal) error {
	ws, err := ReadJoinedWakeSettings(e.Cfg.Home)
	if err != nil {
		return err
	}
	if ws.Mode != WakeTurns {
		// Named apart: the error reaches the terminal through the logger's
		// text handler, which escapes a quoted home's backslashes.
		return fmt.Errorf("%w: run `aicrew-agent join --wake turns` for the home first, so that its managed settings "+
			"have no Stop hook; an interactive member keeps `aicrew-agent run`", ErrNotTurnsHome)
	}
	warnUserScope(e.Log)
	home, err := filepath.Abs(e.Cfg.Home)
	if err != nil {
		home = e.Cfg.Home
	}
	limits, err := ReadTurnLimits(home)
	if err != nil {
		return err
	}
	if err := serveModel(ctx, client, home, e.turnTemps().environ(clientEnviron(e, home)), limits.Model, ModelProbeCeiling,
		e.Log); err != nil {
		return err
	}
	if stopped, err := start(ctx, e.Log, e.startWaiting, signals); stopped {
		return leaveEntered(ctx, e)
	} else if err != nil {
		return err
	}
	steps, err := startSteps(e)
	if err != nil {
		return err
	}
	if steps == nil {
		return errors.Join(errors.New("the step channel is not served, so no turn can act"),
			e.Leave(context.WithoutCancel(ctx)))
	}
	defer steps.Close()
	runCtx, stopRun := context.WithCancel(context.WithoutCancel(ctx))
	defer stopRun()
	ran := make(chan error, 1)
	go func() { ran <- e.Run(runCtx) }()
	loopCtx, stopLoop := context.WithCancel(ctx)
	defer stopLoop()
	loop := &TurnLoop{Home: home, Client: client, Host: steps, Run: RunClaudeTurn, Log: e.Log, Now: time.Now,
		Head: worktreeHead, Clean: worktreeClean, Env: clientEnviron(e, home), temps: e.turnTemps()}
	// The home's aimem service runs beside the turns. It ends after the
	// turn loop, so that no turn loses it early, and while the session is
	// left, so that its stop adds nothing to the leave's time.
	local := newHomeService(home, e.Cfg.AimemCommand, e.Log)
	local.Start()
	defer local.Wait()
	defer local.Stop()
	looped := make(chan error, 1)
	go func() {
		local.waitFirst(loopCtx)
		looped <- loop.Loop(loopCtx)
	}()
	e.Log.Info("the turn loop runs", "home", home)
	select {
	case <-signals:
		local.Close()
		e.Log.Info("stop requested; ending the turn loop")
		stopLoop()
		<-looped
		local.Stop()
		stopRun()
		return <-ran
	case err := <-ran:
		// The session ended (an operator stop, a removal): no turn can act.
		local.Close()
		stopLoop()
		<-looped
		if err != nil {
			e.Log.Warn("the team session is no longer held", "error", err.Error())
		}
		return err
	}
}

// serveModel probes the turn model before serve takes its session, in the
// turns' own environment: a model the provider does not serve refuses the
// start, and a probe that shows neither is logged and the loop starts, its
// first turn reporting what the probe could not tell.
func serveModel(ctx context.Context, client, home string, env []string, model string, ceiling time.Duration,
	log *slog.Logger) error {
	rep := ProbeTurnModel(ctx, client, home, env, model, ceiling)
	switch rep.State {
	case ModelUnavailable:
		return fmt.Errorf("%w: %s", ErrModelUnavailable, rep.Detail)
	case ModelAvailable:
		log.Info("the turn model is available", "model", cmp.Or(model, "(the client's default)"), "resolved", rep.Resolved)
	default:
		log.Warn("the turn model could not be verified; the loop starts", "model", model, "detail", rep.Detail)
	}
	return nil
}

// priceRecord sets rec's tokens, models and cost to what res says.
func (l *TurnLoop) priceRecord(rec *TurnRecord, res TurnResult) {
	rec.Usage, rec.CostBasis, rec.ClientTotalUSD = res.Usage, res.CostBasis, res.ClientTotalUSD
	if len(res.Models) > 0 {
		rec.Model = strings.Join(res.Models, ",")
	}
	rec.CostUSD, rec.CostSource = l.turnCost(res)
	rec.CostNote = res.CostNote
	if rec.CostSource == CostPriceList || (rec.CostSource == CostLowerBound && len(res.Models) > 0) {
		rec.PriceList = PriceListVersion
	}
}

// turnCost is a turn's own cost and its source (pricing.go). Every turn is
// a fresh conversation, so the client's total for it is the turn's own: a
// turn the price list priced keeps that cost, checked against the total,
// and a turn it did not price costs the total. Another client's adapter
// reports its turn's own cost.
func (l *TurnLoop) turnCost(res TurnResult) (float64, string) {
	total := math.Round(res.ClientTotalUSD*1e6) / 1e6
	switch res.CostSource {
	case CostPriceList:
		if math.Abs(total-res.CostUSD) > 0.01 {
			l.Log.Warn("the price list and the client's total disagree on a turn's cost",
				"price_list_usd", res.CostUSD, "client_total_usd", total, "price_list", PriceListVersion)
		}
		return res.CostUSD, CostPriceList
	case CostClientTotal:
		return total, CostClientTotal
	}
	return res.CostUSD, res.CostSource
}
