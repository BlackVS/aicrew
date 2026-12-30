package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The client step driver (crew-execution b2; docs/CREW-CONTRACT.md, "Attempt
// steps"). Under D4(a) the member's own aimem connection sends every
// reservation mutation, and aicrewd confirms it through its read scope. The
// driver runs one step with no model involved:
//
//  1. begin: the step's begin route, under an Idempotency-Key recorded first;
//  2. record: a durable pending-step record in the agent home, which holds
//     the step's nonsecret values and the proof's SHA-256, never the proof
//     or the token;
//  3. compose: the reservation body from the begin response and, for a step
//     that carries the task's complete content, the task as the member's
//     aimem connection reads it at the step's expected revision, with only
//     the fields aicrew owns changed;
//  4. send: `aimem reservation OP --task T --key K`, the body on stdin, under
//     the bound team session, its exit code mapped to a report;
//  5. settle: the report through the settle route. A settled step's record
//     is removed; a pending one stays for Recover.
//
// A restarted driver finishes every recorded step with the same keys: the
// begin's Idempotency-Key and aimem's request key never change.

// StepPhase is how far a recorded step has gone.
type StepPhase string

const (
	// PhaseBegin: the begin was about to be sent. Its reply may have been
	// lost; the same Idempotency-Key recovers it.
	PhaseBegin StepPhase = "begin"
	// PhaseBegun: the step's values are recorded; aimem may or may not have
	// been sent the step. aimem's request key makes a resend safe.
	PhaseBegun StepPhase = "begun"
	// PhaseSent: aimem answered, and the report is recorded; only the
	// settle remains.
	PhaseSent StepPhase = "sent"
)

// Step is a begin response: coordination.v1's begin_exchange body, with the
// values the member sends aimem (D-b1b-2).
type Step struct {
	Operation         string          `json:"operation"`
	RequestKey        string          `json:"request_key"`
	ExpectedRevision  int64           `json:"expected_revision"`
	ReservationID     string          `json:"reservation_id,omitempty"`
	Fence             string          `json:"fence,omitempty"`
	Holder            json.RawMessage `json:"holder,omitempty"`
	TargetState       string          `json:"target_state,omitempty"`
	Reason            string          `json:"reason,omitempty"`
	Blocker           string          `json:"blocker,omitempty"`
	TerminalEvidence  []string        `json:"terminal_evidence,omitempty"`
	Evidence          []StepEvidence  `json:"evidence,omitempty"`
	Intent            string          `json:"intent,omitempty"`
	ResultRef         string          `json:"result_ref,omitempty"`
	CoordinationProof string          `json:"coordination_proof,omitempty"`
}

// StepEvidence is one entry of a finalize's typed terminal evidence: the
// delivery kind verify-delivery named it with, and its reference.
type StepEvidence struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
}

// checkEvidence refuses a finalize whose typed evidence is not its terminal
// evidence: the same references in the same order. A response without it
// (an older aicrewd) passes.
func (st *Step) checkEvidence() error {
	if len(st.Evidence) == 0 {
		return nil
	}
	ok := len(st.Evidence) == len(st.TerminalEvidence)
	for i := 0; ok && i < len(st.Evidence); i++ {
		ok = st.Evidence[i].Ref == st.TerminalEvidence[i]
	}
	if !ok {
		return fmt.Errorf("the %s step's evidence does not match its terminal evidence", st.Operation)
	}
	return nil
}

// StepRequest is one step to drive: its begin route (relative to aicrewd's
// base URL), the begin's JSON body, and the aimem task the step acts on.
type StepRequest struct {
	Path   string          `json:"path"`
	Body   json.RawMessage `json:"body"`
	TaskID string          `json:"task_id"`
}

// StepReport is the member's report of what aimem did: a hint only.
type StepReport struct {
	Outcome string `json:"outcome"`
	Code    string `json:"code,omitempty"`
}

// StepResult is where a driven step stands.
type StepResult struct {
	AttemptID  string        `json:"attempt_id"`
	RequestKey string        `json:"request_key"`
	Operation  string        `json:"operation"`
	Report     StepReport    `json:"report"`
	Settled    bool          `json:"settled"`
	Outcome    string        `json:"outcome,omitempty"`
	RetryAfter time.Duration `json:"retry_after,omitempty"`
	// WorkerPaused is Settlement's; TaskID is the step's task, for the
	// sentence that names it (pausedNote).
	WorkerPaused string `json:"worker_paused,omitempty"`
	TaskID       string `json:"-"`
	// op is the step that creates its attempt, offer or claim, or "":
	// Operation is aimem's, a claim for both.
	op string
	// note is what a recovery says of a step that aicrewd was asked about
	// (end), or "".
	note string
}

// pendingStep is the durable record of a step in flight. It never holds a
// secret: the proof is kept only as its SHA-256.
type pendingStep struct {
	Version     int         `json:"version"`
	BeginKey    string      `json:"begin_key"`
	Request     StepRequest `json:"request"`
	Phase       StepPhase   `json:"phase"`
	AttemptID   string      `json:"attempt_id,omitempty"`
	Step        *Step       `json:"step,omitempty"`
	ProofSHA256 string      `json:"proof_sha256,omitempty"`
	Report      *StepReport `json:"report,omitempty"`
	UpdatedAt   time.Time   `json:"updated_at"`
}

// StepAPI is the part of aicrewd's session API the driver uses.
type StepAPI interface {
	// BeginStep sends a begin route and returns the step and the attempt's
	// ID. A replay of a step that has settled is a *Refusal
	// (step_settled or attempt_state).
	BeginStep(ctx context.Context, key, token, path string, body []byte) (Step, string, error)
	// SettleStep reports a step and returns the settlement; a pending step
	// is not an error.
	SettleStep(ctx context.Context, token, attemptID string, requestKey string, report StepReport) (Settlement, error)
	// EndStep asks what became of the step begun under beginKey, and closes
	// the key when none was.
	EndStep(ctx context.Context, token, beginKey string) (StepEnd, error)
}

// StepEnd is aicrewd's answer about the step begun under a key. A step that
// was not begun has only its State; Outcome and WorkerPaused, Settlement's,
// belong to a settled one.
type StepEnd struct {
	State        string
	AttemptID    string
	RequestKey   string
	Operation    string
	Outcome      string
	WorkerPaused string
}

// The states of a StepEnd.
const (
	stepNotBegun     = "not_begun"
	stepStillPending = "pending"
	stepHasSettled   = "settled"
)

// Settlement is a settle's answer.
type Settlement struct {
	Settled    bool
	Outcome    string
	RetryAfter time.Duration
	// WorkerPaused is whose pause holds the worker of a committed offer,
	// pausedByTeam or pausedByMember, or "": none, or an aicrewd that does
	// not say.
	WorkerPaused string
}

// Whose pause aicrewd says holds an offer's worker.
const (
	pausedByTeam   = "team"
	pausedByMember = "member"
)

// TaskDoc is an aimem task as get_task reads it: its revision and its fields.
type TaskDoc struct {
	Revision int64
	Fields   map[string]json.RawMessage
}

// ReservationCLI is the member's aimem connection: the reservation CLI and a
// task read, under the bound team session.
type ReservationCLI interface {
	// Reservation runs `aimem reservation ARGS…` with stdin and returns
	// aimem's exit code and its one JSON document.
	Reservation(ctx context.Context, sessionFile string, stdin []byte, args ...string) (int, []byte, error)
	// GetTask reads a task over the same team session.
	GetTask(ctx context.Context, sessionFile, taskID string) (TaskDoc, error)
}

// stepSession is the launcher's live session: its token and aimem binding.
type stepSession interface {
	stepToken() string
	stepAimemFile() string
	stepAgent() string
	stepHubAlias() string
	stepMember() Session
}

// stepHubAlias is the home's name for its team's hub; the configuration
// never changes while the engine runs.
func (e *Engine) stepHubAlias() string { return e.Cfg.AimemHub }

// stepMember is the session the engine holds: its team and the member's
// role. The launcher reads it on the engine's goroutine, as
// RecordOpenAttempts reads the role.
func (e *Engine) stepMember() Session { return e.session }

func (e *Engine) stepToken() string {
	e.live.RLock()
	defer e.live.RUnlock()
	return e.token
}

func (e *Engine) stepAimemFile() string {
	e.live.RLock()
	defer e.live.RUnlock()
	return e.aimemFile
}

// stepAgent is the member's agent ID, which a submitted result names.
func (e *Engine) stepAgent() string { return e.Cfg.AgentID }

func (e *Engine) setAimemFile(path string) {
	e.live.Lock()
	e.aimemFile = path
	e.live.Unlock()
}

// Driver drives steps for one agent home.
type Driver struct {
	Home    string
	Crew    StepAPI
	Aimem   ReservationCLI
	Session stepSession
	Log     *slog.Logger
	Now     func() time.Time
	Sleep   func(ctx context.Context, d time.Duration) error
	// Retries bounds the resends of a step aimem refused as retryable.
	Retries int
	// composed, when set by tests, sees and may change each composed body
	// before it is sent: a seeded fault.
	composed func(op string, body map[string]any)
	// crash, when set by tests, ends a drive at a named point, as a killed
	// driver would: "begun" (recorded, not sent), "answered" (aimem
	// answered, the answer not recorded) or "sent" (recorded, not settled).
	crash func(point string) bool
}

// errCrashed ends a drive at a test's crash point.
var errCrashed = errors.New("the driver stopped (test crash point)")

func (d *Driver) crashed(point string) bool { return d.crash != nil && d.crash(point) }

// NewDriver assembles a driver over an engine's session.
func NewDriver(home string, crew StepAPI, aimem ReservationCLI, e *Engine, log *slog.Logger) *Driver {
	return &Driver{Home: home, Crew: crew, Aimem: aimem, Session: e, Log: log, Now: time.Now, Sleep: sleepCtx, Retries: 3}
}

func stepsDir(home string) string { return filepath.Join(home, "state", "steps") }

var beginKeyShape = regexp.MustCompile(`^step-[0-9a-f]{32}$`)

func (d *Driver) recordPath(beginKey string) string {
	return filepath.Join(stepsDir(d.Home), beginKey+".json")
}

// recordErr says which operation on the step records failed and the system's
// reason, without a path: a record's file is named by its begin key, which no
// log line and no answer shows. Every error of save, drop and Pending goes
// through it.
func recordErr(op string, err error) error {
	var path *fs.PathError
	var link *os.LinkError
	switch {
	case errors.As(err, &path):
		err = path.Err
	case errors.As(err, &link):
		err = link.Err
	}
	return fmt.Errorf("%s: %w", op, err)
}

// save replaces a step's record atomically, readable by its owner only.
func (d *Driver) save(p *pendingStep) error {
	p.Version, p.UpdatedAt = 1, d.Now().UTC()
	dir := stepsDir(d.Home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return recordErr("make the home's state/steps", err)
	}
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return recordErr("encode the record", err)
	}
	tmp, err := os.CreateTemp(dir, ".step-*.json")
	if err != nil {
		return recordErr("write the record", err)
	}
	_, werr := tmp.Write(append(raw, '\n'))
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		os.Remove(tmp.Name())
		return recordErr("write the record", errors.Join(werr, cerr))
	}
	if err := os.Rename(tmp.Name(), d.recordPath(p.BeginKey)); err != nil {
		os.Remove(tmp.Name())
		return recordErr("replace the record", err)
	}
	return nil
}

func (d *Driver) drop(p *pendingStep) error {
	err := os.Remove(d.recordPath(p.BeginKey))
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return recordErr("remove the record", err)
}

// Pending lists the recorded steps, oldest first.
func (d *Driver) Pending() ([]*pendingStep, error) {
	entries, err := os.ReadDir(stepsDir(d.Home))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, recordErr("read the home's state/steps", err)
	}
	var out []*pendingStep
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !beginKeyShape.MatchString(name) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(stepsDir(d.Home), e.Name()))
		if err != nil {
			return nil, recordErr("read a step record in the home's state/steps", err)
		}
		var p pendingStep
		if err := json.Unmarshal(raw, &p); err != nil || p.Version != 1 || p.BeginKey != name {
			return nil, errors.New("a file in the home's state/steps is not a step record")
		}
		out = append(out, &p)
	}
	return out, nil
}

// Run drives a new step to its settle.
func (d *Driver) Run(ctx context.Context, req StepRequest) (StepResult, error) {
	var b [16]byte
	_, _ = rand.Read(b[:])
	p := &pendingStep{BeginKey: "step-" + hex.EncodeToString(b[:]), Request: req, Phase: PhaseBegin}
	if err := d.save(p); err != nil {
		return StepResult{}, fmt.Errorf("record the step: %w", err)
	}
	return d.drive(ctx, p, true)
}

// Recover finishes every recorded step with its recorded keys. A step that
// fails does not hold up the others; the first failure is returned.
func (d *Driver) Recover(ctx context.Context) ([]StepResult, error) {
	pending, err := d.Pending()
	if err != nil {
		return nil, err
	}
	var out []StepResult
	var first error
	for _, p := range pending {
		r, err := d.drive(ctx, p, false)
		d.logRecovered(p, r, err)
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		out = append(out, r)
	}
	return out, first
}

// logRecovered says what a recovery did with a record, whatever that was:
// a launcher's own recovery leaves no other trace. It names the step by its
// route and task, never by its begin's key.
func (d *Driver) logRecovered(p *pendingStep, r StepResult, err error) {
	step := []any{"route", p.Request.Path, "task", p.Request.TaskID}
	var ref *Refusal
	switch {
	case errors.As(err, &ref):
		d.Log.Warn("a recorded step is kept", append(step, "code", ref.Code)...)
	case err != nil:
		d.Log.Warn("a recorded step is kept", append(step, "error", err.Error())...)
	case r.Settled:
		d.Log.Info("a recorded step ended", append(step, "outcome", r.Outcome)...)
	default:
		d.Log.Info("a recorded step is kept", append(step, "state", stepStillPending)...)
	}
}

// finalRefusal is aicrewd's refusal that a repeat would meet again, or nil.
// A dead token is none: it refuses the session, not the step.
func finalRefusal(err error) *Refusal {
	var ref *Refusal
	if errors.As(err, &ref) && !ref.Retryable && ref.Code != "invalid_token" {
		return ref
	}
	return nil
}

// firstBeginRefused is aicrewd's refusal of a step's first begin, as
// drive returns it: nothing of the step began. It is the only error a
// submit that met another one can carry (submitmeet.go); a refusal after
// the step's own begin, by its send or settle, never is one.
type firstBeginRefused struct{ err error }

func (e *firstBeginRefused) Error() string { return e.err.Error() }
func (e *firstBeginRefused) Unwrap() error { return e.err }

// drive takes a recorded step from its phase to its settle. fresh is true
// for a step's first begin, whose answer is known to be the answer to the
// only begin sent under its key.
func (d *Driver) drive(ctx context.Context, p *pendingStep, fresh bool) (StepResult, error) {
	var proof string
	if p.Phase == PhaseBegin || p.Phase == PhaseBegun {
		// The proof is never recorded: a step not yet answered by aimem
		// begins again under its key, which returns the same step with a
		// replacement proof (D-b1a-1), or the same update.
		st, attemptID, err := d.Crew.BeginStep(ctx, p.BeginKey, d.Session.stepToken(), p.Request.Path, p.Request.Body)
		var ref *Refusal
		switch {
		case errors.As(err, &ref) && !ref.Retryable && fresh:
			// aicrewd refused the step's first begin: nothing began, so
			// there is nothing to finish. A recovery's refusal proves nothing
			// about an earlier begin whose reply was lost (it may have
			// committed), so a recovery asks aicrewd (end).
			if derr := d.drop(p); derr != nil {
				return StepResult{}, errors.Join(err, derr)
			}
			return StepResult{}, &firstBeginRefused{err}
		case finalRefusal(err) != nil && p.Step == nil:
			return d.end(ctx, p, finalRefusal(err))
		case finalRefusal(err) != nil:
			// The step is known, and may have settled meanwhile: its settle
			// says where it stands.
			p.Phase, p.Report = PhaseSent, &StepReport{Outcome: "unknown"}
		case err != nil:
			return StepResult{}, err
		default:
			if p.Step != nil && st.RequestKey != p.Step.RequestKey {
				return StepResult{}, fmt.Errorf("the step's begin answered request key %s, recorded %s", st.RequestKey, p.Step.RequestKey)
			}
			proof = st.CoordinationProof
			st.CoordinationProof = ""
			p.AttemptID, p.Step, p.Phase = attemptID, &st, PhaseBegun
			if proof != "" {
				sum := sha256.Sum256([]byte(proof))
				p.ProofSHA256 = hex.EncodeToString(sum[:])
			}
			if err := d.save(p); err != nil {
				return StepResult{}, fmt.Errorf("record the step: %w", err)
			}
			if d.crashed("begun") {
				return StepResult{}, errCrashed
			}
		}
	}
	if p.Phase == PhaseBegun {
		rep, err := d.send(ctx, p, proof)
		if err != nil {
			return StepResult{}, err
		}
		if d.crashed("answered") {
			return StepResult{}, errCrashed
		}
		p.Report, p.Phase = &rep, PhaseSent
		if err := d.save(p); err != nil {
			return StepResult{}, fmt.Errorf("record the step: %w", err)
		}
		if d.crashed("sent") {
			return StepResult{}, errCrashed
		}
	}
	set, err := d.Crew.SettleStep(ctx, d.Session.stepToken(), p.AttemptID, p.Step.RequestKey, *p.Report)
	if ref := finalRefusal(err); ref != nil && !fresh {
		return d.end(ctx, p, ref)
	}
	if err != nil {
		return p.result(), err
	}
	return d.settled(p, set)
}

// result names the recorded step, which must have its attempt's step and
// report.
func (p *pendingStep) result() StepResult {
	return StepResult{AttemptID: p.AttemptID, RequestKey: p.Step.RequestKey, Operation: p.Step.Operation, Report: *p.Report,
		TaskID: p.Request.TaskID, op: creatingOp(p.Request.Path)}
}

// settled ends the record of a step that aicrewd says has settled. The
// record of a pending one is kept for Recover, never waited on here.
func (d *Driver) settled(p *pendingStep, set Settlement) (StepResult, error) {
	res := p.result()
	res.Settled, res.Outcome, res.RetryAfter, res.WorkerPaused = set.Settled, set.Outcome, set.RetryAfter, set.WorkerPaused
	if set.Settled && set.Outcome == "committed" {
		// What a later submit that meets this one compares its link with
		// (submitmeet.go): written before the step's record is dropped.
		d.noteSubmit(p)
	}
	if set.Settled {
		if err := d.drop(p); err != nil {
			return res, fmt.Errorf("drop the settled step's record: %w", err)
		}
	}
	return res, nil
}

// end asks aicrewd what became of a recorded step whose begin (the record
// has no step) or settle (it has one) it refused for good with ref, and ends
// the record where the answer allows it. Otherwise the record is kept: the
// error is then ref, with what to do about the record. aicrewd is asked once
// in a recovery.
func (d *Driver) end(ctx context.Context, p *pendingStep, ref *Refusal) (StepResult, error) {
	step := "The recorded step " + p.Request.Path + " of task " + p.Request.TaskID
	kept := func(why string) (StepResult, error) {
		r := *ref
		r.NextAction = step + " is kept: " + why
		return StepResult{}, &r
	}
	end, err := d.Crew.EndStep(ctx, d.Session.stepToken(), p.BeginKey)
	var no *Refusal
	switch {
	case errors.As(err, &no) && no.Code == "not_found":
		return kept("this aicrewd cannot say whether it began. Upgrade aicrewd, then run `aicrew-agent step recover`.")
	case errors.As(err, &no) && no.Code == "step_unknown":
		return kept("aicrewd has its begin and no outcome of it, and asking again will not change that. Tell the operator.")
	case err != nil:
		return kept("aicrewd could not be asked now whether it began. `aicrew-agent step recover` asks again.")
	case p.Step != nil && (end.AttemptID != p.AttemptID || end.RequestKey != p.Step.RequestKey):
		return kept("aicrewd's answer about it is not about the attempt and the request that this home recorded. Tell the operator.")
	case end.State == stepNotBegun:
		if err := d.drop(p); err != nil {
			return StepResult{}, fmt.Errorf("drop the record of a step that never began: %w", err)
		}
		return StepResult{Settled: true, Outcome: stepNotBegun, TaskID: p.Request.TaskID,
			note: step + " never began, and nothing of it is recorded. aicrewd refuses it now (" + ref.Code + "): " + ref.Message +
				" Begin it again only if it is still wanted."}, nil
	}
	pending := func() (StepResult, error) {
		res := p.result()
		res.note = step + " began and is pending, and aicrewd takes no settle of it from this session. aicrewd settles it by itself " +
			"once it sees in aimem how it ended; `aicrew-agent step recover` then ends the record."
		return res, nil
	}
	if p.Step != nil && end.State == stepStillPending {
		return pending()
	}
	if p.Step == nil {
		p.AttemptID, p.Step = end.AttemptID, &Step{Operation: end.Operation, RequestKey: end.RequestKey}
		p.Phase, p.Report = PhaseSent, &StepReport{Outcome: "unknown"}
	}
	if end.State == stepHasSettled {
		return d.settled(p, Settlement{Settled: true, Outcome: end.Outcome, WorkerPaused: end.WorkerPaused})
	}
	if err := d.save(p); err != nil {
		return StepResult{}, fmt.Errorf("record the step: %w", err)
	}
	set, err := d.Crew.SettleStep(ctx, d.Session.stepToken(), p.AttemptID, p.Step.RequestKey, *p.Report)
	if finalRefusal(err) != nil {
		return pending()
	}
	if err != nil {
		return p.result(), err
	}
	return d.settled(p, set)
}

// creatingOp is the step that creates its attempt with the begin route path,
// offer or claim, or "" for any other route.
func creatingOp(path string) string {
	for name, op := range stepOps {
		if op.fromBody && path == attemptsPath+op.root {
			return name
		}
	}
	return ""
}

// contentOps are the operations whose body carries the task's complete
// content.
var contentOps = map[string]bool{"update": true, "release": true, "finalize": true}

// send composes the step's body and runs it through aimem, and maps aimem's
// answer to a report.
func (d *Driver) send(ctx context.Context, p *pendingStep, proof string) (StepReport, error) {
	st, file := p.Step, d.Session.stepAimemFile()
	if err := st.checkEvidence(); err != nil {
		return StepReport{}, err
	}
	var task *TaskDoc
	if contentOps[st.Operation] {
		t, err := d.Aimem.GetTask(ctx, file, p.Request.TaskID)
		if err != nil {
			return StepReport{}, fmt.Errorf("read the task: %w", err)
		}
		if t.Revision != st.ExpectedRevision {
			// Never write content read at another revision: send nothing,
			// and let the step be begun again.
			d.Log.Info("step not sent: the task moved", "operation", st.Operation, "key", st.RequestKey)
			return StepReport{Outcome: "refused", Code: "stale_revision"}, nil
		}
		task = &t
	}
	body, err := composeBody(st, proof, task, resultNote(p.AttemptID, d.Session.stepAgent()))
	if err != nil {
		return StepReport{}, err
	}
	if d.composed != nil {
		d.composed(st.Operation, body)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return StepReport{}, err
	}
	args := []string{st.Operation, "--task", p.Request.TaskID, "--key", st.RequestKey}
	for attempt := 0; ; attempt++ {
		code, out, err := d.Aimem.Reservation(ctx, file, raw, args...)
		if err != nil {
			return StepReport{}, err
		}
		switch code {
		case 0:
			return StepReport{Outcome: "committed"}, nil
		case 3:
			return StepReport{Outcome: "refused", Code: refusalOf(out)}, nil
		case 4:
			if attempt < d.Retries {
				if err := d.Sleep(ctx, backoff(attempt, 0)); err != nil {
					return StepReport{}, err
				}
				continue
			}
			return StepReport{Outcome: "unknown"}, nil
		case 5:
			return d.reconcile(ctx, file, p), nil
		case 2:
			d.Log.Error("aimem refused the driver's command as usage", "operation", st.Operation)
			return StepReport{Outcome: "unknown"}, nil
		default:
			return StepReport{Outcome: "unknown"}, nil
		}
	}
}

// reconcile reads aimem's receipt for a step whose reply was lost (exit 5).
func (d *Driver) reconcile(ctx context.Context, file string, p *pendingStep) StepReport {
	code, out, err := d.Aimem.Reservation(ctx, file, nil, "receipt", p.Step.Operation, "--task", p.Request.TaskID,
		"--key", p.Step.RequestKey)
	if err != nil || code != 0 {
		return StepReport{Outcome: "unknown"}
	}
	var r struct {
		State string `json:"state"`
	}
	if json.Unmarshal(out, &r) != nil {
		return StepReport{Outcome: "unknown"}
	}
	switch r.State {
	case "committed":
		return StepReport{Outcome: "committed"}
	case "not_committed":
		return StepReport{Outcome: "refused", Code: "not_committed"}
	}
	return StepReport{Outcome: "unknown"}
}

var reportCodeShape = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// refusalOf is the code of aimem's refusal envelope, or a generic one.
func refusalOf(out []byte) string {
	var env struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(out, &env) == nil && reportCodeShape.MatchString(env.Code) {
		return env.Code
	}
	return "refused"
}

// contentFields are the fields of aimem's task content (aimem's TaskContent
// at 8ffea1a): a write replaces all of them, so the body carries every one
// as read, except those aicrew owns.
var contentFields = []string{"title", "objective", "acceptance_criteria", "non_goals", "state", "assignee", "blocker",
	"dependencies", "candidate_refs", "evidence_refs", "next_action", "archived", "epic"}

// resultNote names the attempt and the member on a submitted result's
// reference (1aad G2): the same words as the identity reference a finalize
// carries in its terminal evidence.
func resultNote(attemptID, agentID string) string {
	return "aicrew attempt " + attemptID + " by member " + agentID
}

// composeBody builds the reservation body for st: the begin response's
// values, the proof, and for update, release and finalize the complete
// content, with only the state, the blocker and a submitted result's
// reference, noted with note, set by aicrew.
func composeBody(st *Step, proof string, task *TaskDoc, note string) (map[string]any, error) {
	body := map[string]any{"expected_revision": st.ExpectedRevision}
	if st.ReservationID != "" {
		body["reservation_id"], body["fence"] = st.ReservationID, st.Fence
	}
	if len(st.Holder) > 0 {
		body["holder"] = st.Holder
	}
	if proof != "" {
		body["coordination_proof"] = proof
	}
	switch st.Operation {
	case "claim", "transfer":
		return body, nil
	case "update":
		body["intent"] = st.Intent
	case "release":
		body["reason"] = st.Reason
		if st.Reason == "" {
			body["reason"] = "offer released"
		}
	case "finalize":
		body["reason"], body["terminal_evidence"] = st.Reason, st.TerminalEvidence
	default:
		return nil, fmt.Errorf("unknown step operation %q", st.Operation)
	}
	if task == nil {
		return nil, fmt.Errorf("a %s carries the task's content", st.Operation)
	}
	content := map[string]json.RawMessage{}
	for _, f := range contentFields {
		if v, ok := task.Fields[f]; ok {
			content[f] = v
		}
	}
	target := st.TargetState
	if target == "" && st.Operation == "release" {
		target = "READY" // an offer never accepted returns the task
	}
	content["state"], _ = json.Marshal(target)
	content["blocker"], _ = json.Marshal(st.Blocker)
	if st.ResultRef != "" {
		refs, err := withRef(content["candidate_refs"], st.ResultRef, note)
		if err != nil {
			return nil, err
		}
		content["candidate_refs"] = refs
	}
	if st.Operation == "finalize" && noRefs(content["evidence_refs"]) {
		refs, err := deliveryRefs(st, note)
		if err != nil {
			return nil, err
		}
		if refs != nil {
			content["evidence_refs"] = refs
		}
	}
	body["content"] = content
	return body, nil
}

// noRefs reports whether a task's evidence_refs name none.
func noRefs(raw json.RawMessage) bool {
	var refs []json.RawMessage
	return len(raw) == 0 || string(raw) == "null" || (json.Unmarshal(raw, &refs) == nil && len(refs) == 0)
}

// deliveryRefs are a finalize's terminal evidence as the task's
// evidence_refs: the confirmed delivery's references in their order, without
// the attempt's identity reference that ends them (docs/CREW-CONTRACT.md,
// "Confirmed delivery"), which note already names. With typed evidence, a
// reviewed head, merge and CI run that are URLs keep their kind as commit,
// pr and ci, and each note names the delivery kind; without it, every
// reference is a url or text. nil for none.
func deliveryRefs(st *Step, note string) (json.RawMessage, error) {
	evidence := st.Evidence
	if len(evidence) == 0 {
		for _, ref := range st.TerminalEvidence {
			evidence = append(evidence, StepEvidence{Ref: ref})
		}
	}
	if n := len(evidence); n > 0 && strings.HasPrefix(evidence[n-1].Ref, "aicrew attempt ") {
		evidence = evidence[:n-1]
	}
	if len(evidence) == 0 {
		return nil, nil
	}
	refs := make([]map[string]any, 0, len(evidence))
	for _, e := range evidence {
		kind, why := refKind(e.Ref), "delivery evidence of "+note
		if e.Kind != "" {
			why = e.Kind + ": " + why
			if k, ok := deliveryKinds[e.Kind]; ok && kind == "url" {
				kind = k
			}
		}
		refs = append(refs, map[string]any{"kind": kind, "ref": e.Ref, "note": why})
	}
	return json.Marshal(refs)
}

// deliveryKinds are aimem's reference kinds for verify-delivery's evidence
// kinds; aimem takes them for an http(s) URL only.
var deliveryKinds = map[string]string{"reviewed_head": "commit", "human_merge": "pr", "post_merge_ci": "ci"}

// refKind is aimem's kind for a reference: url for an http(s) link, text
// otherwise.
func refKind(ref string) string {
	if strings.HasPrefix(ref, "https://") || strings.HasPrefix(ref, "http://") {
		return "url"
	}
	return "text"
}

// withRef appends a result reference with its note to candidate_refs
// unless that reference is there with that note.
func withRef(raw json.RawMessage, ref, note string) (json.RawMessage, error) {
	var refs []map[string]any
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &refs); err != nil {
			return nil, fmt.Errorf("the task's candidate_refs: %w", err)
		}
	}
	for _, r := range refs {
		if r["ref"] == ref && r["note"] == note {
			return json.Marshal(refs)
		}
	}
	refs = append(refs, map[string]any{"kind": refKind(ref), "ref": ref, "note": note})
	return json.Marshal(refs)
}
