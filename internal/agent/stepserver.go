package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BlackVS/aicrew/internal/bodykeys"
	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/privatefile"
)

// The step channel (crew-execution b2b, D-b2-1). The launcher holds the
// session token; the model's client asks it for steps through a local
// socket in the agent home's private state directory, with `aicrew-agent
// step …`. The token never crosses the socket: the launcher runs each step
// and answers with its outcome.
//
// The socket's privacy rests on its directory. On Unix the directory is mode
// 0700 and the socket 0600. On Windows the directory has a protected DACL for
// the agent home's owner (with SYSTEM and Administrators), which the socket
// inherits. The launcher refuses to serve from a directory it cannot make
// and verify private.

// HomeEnv names the agent home in the client's environment, so that `step`
// finds its launcher.
const HomeEnv = "AICREW_AGENT_HOME"

// maxStepRequest bounds one request on the socket.
const maxStepRequest = 256 << 10

// stepTimeout bounds one step's service: a begin, aimem's commands and a
// settle.
const stepTimeout = 10 * time.Minute

// closingWrite bounds the write of an answer once the launcher closes: a peer
// that reads its answer gets it, and one that does not cannot hold the exit.
const closingWrite = 5 * time.Second

// StepSocket is the step channel's socket in an agent home.
func StepSocket(home string) string { return filepath.Join(home, "state", "step.sock") }

// StepCall is one request on the step channel.
type StepCall struct {
	Version   int             `json:"version"`
	Op        string          `json:"op"`
	AttemptID string          `json:"attempt_id,omitempty"`
	TaskID    string          `json:"task_id,omitempty"`
	Body      json.RawMessage `json:"body,omitempty"`
	// Key is the request key of a call the launcher makes itself, which it
	// recorded to send again; it never crosses the step channel.
	Key string `json:"-"`
}

// Where an answered call stands.
const (
	StepDone    = "done"    // committed, or answered
	StepPending = "pending" // recorded, not settled: recover it later
	StepRefused = "refused" // refused, or settled as not committed
	StepFailed  = "failed"  // not answered: aicrewd, aimem or the channel failed
)

// StepAnswer is the channel's one answer: a result, or a refusal.
type StepAnswer struct {
	OK         bool            `json:"ok"`
	Status     string          `json:"status"`
	Result     json.RawMessage `json:"result,omitempty"`
	Error      *StepError      `json:"error,omitempty"`
	NextAction string          `json:"next_action,omitempty"`
}

// StepError is a refusal: aicrewd's, or the channel's own.
type StepError struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	Retryable  bool   `json:"retryable"`
	NextAction string `json:"next_action,omitempty"`
}

// LocalAPI is the part of aicrewd's session API for the local steps: no
// reservation, no proof.
type LocalAPI interface {
	LocalStep(ctx context.Context, key, token, path string, body []byte) (json.RawMessage, error)
	Inbox(ctx context.Context, token string, limit int) (json.RawMessage, error)
	Read(ctx context.Context, token, path string) (json.RawMessage, error)
}

// newAccessAPI is the forge a capability check reads; tests replace it.
var newAccessAPI = func() AccessAPI { return forge.NewClient() }

// stepOps are the reservation steps: the begin route and where the aimem
// task comes from.
var stepOps = map[string]struct {
	action   string // the route's action; "" for the attempts root
	root     string // for a step that creates its attempt: its path under attempts
	fromBody bool   // the task is the body's task.task_id
}{
	"offer":    {root: "", fromBody: true},
	"claim":    {root: "/claim", fromBody: true},
	"accept":   {action: "accept"},
	"withdraw": {action: "withdraw"},
	"work":     {action: "work"},
	"release":  {action: "release"},
	"finalize": {action: "finalize"},
}

// localOps are the local steps: no reservation.
var localOps = map[string]bool{"decline": true, "review": true, "stop": true, "confirm-stop": true, "confirm-delivery": true,
	"answer": true}

// StepServer serves the step channel for one launcher.
type StepServer struct {
	home   string
	driver *Driver
	local  LocalAPI
	log    *slog.Logger
	ln     *net.UnixListener
	// sock is the socket file this server created. Close removes the path
	// only while it is still that file: a newer launcher of the same home
	// may have replaced it, and its socket must survive this one's exit.
	sock os.FileInfo
	mu   sync.Mutex // one step at a time
	wg   sync.WaitGroup
	// steps counts the attempt steps that ran (aicrewd recorded a local
	// step; a reservation step committed or is pending), for the turn
	// loop's progress rule. A refused request is not counted.
	steps atomic.Int64
	// ctx ends at Close: a step it interrupts stays recorded.
	ctx    context.Context
	cancel context.CancelFunc
	// conns are the accepted connections, and closing says that Close ends
	// them: from then on limit gives none more time to send its request, and
	// no reservation step begins. Only Close sets it, just before it ends ctx.
	connsMu sync.Mutex
	conns   map[net.Conn]bool
	closing bool
	// seen is what the forge poll last reported with its content, by pull
	// request, and last what it last observed of each watched pull request,
	// for the turn brief (forgewatch.go).
	seenMu sync.Mutex
	seen   map[string]pullSeen
	last   []PullObservation
	// runs are the live script runs by their token (automation.go), and
	// env the environment their run() commands get: the client's, with the
	// temporary-file variables temps gives as each command starts.
	runsMu sync.Mutex
	runs   map[string]*liveRun
	env    []string
	temps  *turnTemps
	// autos are the effective automation sets last read
	// (automationsources.go), and points the extension points' state
	// (dispatch.go).
	autos  automationCache
	points pointState
}

// ServeSteps makes the agent home's state directory private, verifies it,
// and serves the step channel on its socket until Close.
func ServeSteps(home string, d *Driver, local LocalAPI, log *slog.Logger) (*StepServer, error) {
	dir := filepath.Dir(StepSocket(home))
	if err := privatefile.MakeDir(dir); err != nil {
		return nil, fmt.Errorf("make the step channel's directory private: %w", err)
	}
	if err := privatefile.CheckDir(dir); err != nil {
		return nil, fmt.Errorf("the step channel's directory is not private: %w", err)
	}
	path := StepSocket(home)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("remove a stale step socket: %w", err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("serve the step channel: %w", err)
	}
	// The listener would unlink the path by name when it closes, whoever
	// owns it by then; Close removes it only while it is still ours.
	ln.SetUnlinkOnClose(false)
	sock, err := os.Lstat(path)
	if err == nil && runtime.GOOS != "windows" {
		err = os.Chmod(path, 0o600)
	}
	if err != nil {
		ln.Close()
		os.Remove(path)
		return nil, err
	}
	s := &StepServer{home: home, driver: d, local: local, log: log, ln: ln, sock: sock}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.wg.Add(1)
	go s.accept()
	return s, nil
}

// RecoverPending finishes, in the background, the steps a previous run left
// recorded; the channel's steps wait for it.
func (s *StepServer) RecoverPending() {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.mu.Lock()
		defer s.mu.Unlock()
		ctx, cancel := context.WithTimeout(s.ctx, stepTimeout)
		defer cancel()
		if _, err := s.driver.Recover(ctx); err != nil {
			s.log.Warn("a recorded step is not finished; `aicrew-agent step recover` retries it", "error", err.Error())
		}
	}()
}

// Close stops serving and removes its socket, unless a newer launcher of
// the same home has replaced it since. A step in progress is interrupted
// and stays recorded, and its caller is answered. A step of which nothing
// was sent is not begun and not recorded, and a request that has not arrived
// whole is not waited for.
func (s *StepServer) Close() error {
	s.connsMu.Lock()
	s.closing = true
	for conn := range s.conns {
		s.end(conn)
	}
	s.connsMu.Unlock()
	err := s.ln.Close()
	s.cancel()
	s.wg.Wait()
	s.points.wg.Wait()
	if cur, lerr := os.Lstat(StepSocket(s.home)); lerr == nil && os.SameFile(cur, s.sock) {
		os.Remove(StepSocket(s.home))
	}
	return err
}

func (s *StepServer) accept() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.serve(conn)
		}()
	}
}

// track adds conn to the connections that Close ends.
func (s *StepServer) track(conn net.Conn) {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	if s.conns == nil {
		s.conns = map[net.Conn]bool{}
	}
	s.conns[conn] = true
}

func (s *StepServer) untrack(conn net.Conn) {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	delete(s.conns, conn)
}

// limit gives conn d for its request and its answer, or, once Close began,
// what end leaves it. It is the one place that sets a connection's deadline:
// Close holds the same lock, so no later deadline undoes its own.
func (s *StepServer) limit(conn net.Conn, d time.Duration) {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	if s.closing {
		s.end(conn)
		return
	}
	conn.SetDeadline(time.Now().Add(d))
}

// end ends conn's read, one that waits included, and leaves its answer
// closingWrite from now. s.connsMu is held.
func (s *StepServer) end(conn net.Conn) {
	conn.SetReadDeadline(time.Unix(1, 0))
	conn.SetWriteDeadline(time.Now().Add(closingWrite))
}

func (s *StepServer) isClosing() bool {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	return s.closing
}

// serve answers one request on one connection.
func (s *StepServer) serve(conn net.Conn) {
	defer conn.Close()
	s.track(conn)
	defer s.untrack(conn)
	s.limit(conn, stepTimeout)
	var call StepCall
	line, err := bufio.NewReaderSize(io.LimitReader(conn, maxStepRequest+1), 64<<10).ReadBytes('\n')
	var ans StepAnswer
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded) && s.isClosing():
		ans = notBegun()
	case (err != nil && !errors.Is(err, io.EOF)) || len(line) > maxStepRequest:
		ans = refuse("invalid_request", "The request could not be read.", "Send one JSON request line.")
	case json.Unmarshal(line, &call) != nil || call.Version != 1:
		ans = refuse("invalid_request", "The request is not a version 1 step call.", "Use aicrew-agent step.")
	case call.Op == "wait-inbox":
		// The wake-up's wait holds no step: it only reads the inbox, so it
		// runs beside the steps, with its own deadline.
		var in struct {
			Seconds int `json:"seconds"`
		}
		_ = json.Unmarshal(call.Body, &in)
		s.limit(conn, wakeWait(in.Seconds)+time.Minute)
		ans = s.waitInbox(s.ctx, call)
	case call.Op == automationOp:
		// A script's host call runs beside the steps: its run may have been
		// started from within one.
		ans = s.serveAutomation(call)
	default:
		s.mu.Lock()
		ctx, cancel := context.WithTimeout(s.ctx, stepTimeout)
		ans = s.handle(ctx, call)
		cancel()
		s.mu.Unlock()
	}
	b, _ := json.Marshal(ans)
	s.answering(conn)
	conn.Write(append(b, '\n'))
}

// answering starts closingWrite anew for an answer that is written after
// Close began: an interrupted step may take longer than that to return, and
// its caller is still answered.
func (s *StepServer) answering(conn net.Conn) {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	if s.closing {
		s.end(conn)
	}
}

// notBegun answers a request that Close came before: one that had not arrived
// whole, or a reservation step of which nothing was sent yet. The automations
// before a submit may have run in part; their point runs again.
func notBegun() StepAnswer {
	return StepAnswer{Status: StepFailed, Error: &StepError{Code: "unavailable", Retryable: true,
		Message:    "The launcher is stopping: it did not begin the request, and nothing of it was recorded or sent.",
		NextAction: "Send the request again once the launcher runs."}}
}

func refuse(code, message, next string) StepAnswer {
	return StepAnswer{Status: StepRefused, Error: &StepError{Code: code, Message: message, NextAction: next}}
}

// RefuseBody refuses the body of the attempt step op, when it is a
// reservation step, that names a field twice or spells one in another way
// than aicrewd's routes do, at any depth: aicrewd's own rule and sentence
// (bodykeys), before the body is read, filled, recorded or sent. What
// aicrew-agent writes again to add to it would otherwise hide the repeat from
// aicrewd. A body that the walk did not read to its end is refused too, with
// aicrewd's plain sentence: only an absent body and one JSON value whose
// every key was seen go on.
func RefuseBody(op string, body []byte) (StepAnswer, bool) {
	if _, ok := stepOps[op]; !ok || len(body) == 0 {
		return StepAnswer{}, false
	}
	err := errors.New("not one JSON value")
	if json.Valid(body) { // it bounds the nesting for the walk
		err = bodykeys.Check(body)
	}
	switch {
	case err == nil:
		return StepAnswer{}, false
	case errors.Is(err, bodykeys.ErrKeys):
		return refuse("invalid_request", bodykeys.Message, "Correct the body: name each field once, spelled as the step's body has it."), true
	}
	return refuse("invalid_request", "The request is malformed.", "Pass one JSON object as the step's body."), true
}

func done(v any) StepAnswer {
	b, _ := json.Marshal(v)
	return StepAnswer{OK: true, Status: StepDone, Result: b}
}

// answerErr turns an error into the channel's answer: aicrewd's refusal as
// it is, anything else as unavailable.
func answerErr(err error) StepAnswer {
	var ref *Refusal
	if errors.As(err, &ref) {
		return StepAnswer{Status: StepRefused,
			Error: &StepError{Code: ref.Code, Message: ref.Message, Retryable: ref.Retryable, NextAction: ref.NextAction}}
	}
	return StepAnswer{Status: StepFailed, Error: &StepError{Code: "unavailable", Message: err.Error(), Retryable: true,
		NextAction: "Retry the step later; a recorded step is finished by `aicrew-agent step recover`."}}
}

func (s *StepServer) handle(ctx context.Context, call StepCall) StepAnswer {
	switch {
	case call.Op == "recover":
		results, err := s.driver.Recover(ctx)
		return recovered(results, err)
	case call.Op == "pending":
		pending, err := s.driver.Pending()
		if err != nil {
			return answerErr(err)
		}
		return done(pending)
	case call.Op == "inbox":
		// The member's inbox (pilot G1): {"limit": N}, or no body.
		var in struct {
			Limit int `json:"limit"`
		}
		if len(call.Body) > 0 && json.Unmarshal(call.Body, &in) != nil {
			return refuse("invalid_request", "The inbox body is not {\"limit\": N}.", "Pass -limit.")
		}
		if in.Limit == 0 {
			in.Limit = 20
		}
		out, err := s.local.Inbox(ctx, s.driver.Session.stepToken(), in.Limit)
		if err != nil {
			return answerErr(err)
		}
		return StepAnswer{OK: true, Status: StepDone, Result: out}
	case call.Op == "escalations":
		// A page of the open escalations the member sees, before it raises
		// another: {"after": ID} continues after the escalation ID.
		var in struct {
			After string `json:"after"`
		}
		if len(call.Body) > 0 && json.Unmarshal(call.Body, &in) != nil {
			return refuse("invalid_request", "The body is not {\"after\": ID}.", "Pass the previous page's next.")
		}
		path := escalationsPath
		if in.After != "" {
			path += "?after=" + url.QueryEscape(in.After)
		}
		out, err := s.local.Read(ctx, s.driver.Session.stepToken(), path)
		if err != nil {
			return answerErr(err)
		}
		return StepAnswer{OK: true, Status: StepDone, Result: out}
	case call.Op == "attempts":
		// The team's open attempts, for its coordinator to reconcile.
		out, err := s.local.Read(ctx, s.driver.Session.stepToken(), openAttemptsPath)
		if err != nil {
			return answerErr(err)
		}
		return StepAnswer{OK: true, Status: StepDone, Result: out}
	case call.Op == "members":
		// The team's members with their last capability reports: the
		// worker agent IDs an offer names.
		out, err := s.local.Read(ctx, s.driver.Session.stepToken(), capabilitiesPath)
		if err != nil {
			return answerErr(err)
		}
		return StepAnswer{OK: true, Status: StepDone, Result: out}
	case call.Op == "capabilities":
		// Verify the team's requirements with this home's credentials and
		// report them (aicrew-agent check): answers the check's rows.
		rows, err := s.ReportCapabilities(ctx)
		if err != nil {
			return answerErr(err)
		}
		return done(rows)
	case call.Op == "automations":
		// The effective automations of the member's open attempt
		// (aicrew-agent check): each entry with its name, point, source
		// and commit.
		id, set, err := s.AttemptAutomations(ctx)
		if err != nil {
			return answerErr(err)
		}
		return done(AutomationsReport{Attempt: id, AutomationSet: set})
	case call.Op == "ack":
		// Acknowledge delivered messages: {"ids": [...]}.
		var in struct {
			IDs []string `json:"ids"`
		}
		if json.Unmarshal(call.Body, &in) != nil || len(in.IDs) == 0 {
			return refuse("invalid_request", "An acknowledgement names the messages' IDs.", "Pass -ack ID,ID.")
		}
		out, err := s.local.LocalStep(ctx, newKey("ack"), s.driver.Session.stepToken(), inboxPath+"/ack", call.Body)
		if err != nil {
			return answerErr(err)
		}
		return StepAnswer{OK: true, Status: StepDone, Result: out}
	case call.Op == "watch-pull":
		// A forge pr command's observation of the pull request it acted on:
		// the baseline of its forge events (forgewatch.go).
		out, err := s.observePull(ctx, call.Body, pullFacts{})
		if err != nil {
			return answerErr(err)
		}
		s.noteObserved(call.Body)
		return StepAnswer{OK: true, Status: StepDone, Result: out}
	case call.Op == "escalate":
		// Raise an escalation as the team's coordinator (docs/DESIGN-CONTROL-PLANE.md,
		// section 7.5): the request's JSON object, passed through.
		var obj map[string]json.RawMessage
		if json.Unmarshal(call.Body, &obj) != nil || obj == nil {
			return refuse("invalid_request", "An escalation's body is a JSON object.", "Pass the escalation's body with --body.")
		}
		// The launcher's own raise of a stuck set sends its recorded key
		// (stuck.go); a turn's raise has a fresh one.
		key := call.Key
		if key == "" {
			key = newKey("escalate")
		}
		out, err := s.local.LocalStep(ctx, key, s.driver.Session.stepToken(), escalationsPath, call.Body)
		if err != nil {
			return answerErr(err)
		}
		return StepAnswer{OK: true, Status: StepDone, Result: out}
	case localOps[call.Op]:
		if !attemptIDShape(call.AttemptID) {
			return refuse("invalid_request", "A local step needs the attempt's ID.", "Pass -attempt.")
		}
		key := call.Key
		if key == "" {
			key = newKey(call.Op)
		}
		out, err := s.local.LocalStep(ctx, key, s.driver.Session.stepToken(),
			attemptsPath+"/"+url.PathEscape(call.AttemptID)+"/"+call.Op, bodyOrEmpty(call.Body))
		if err != nil {
			return answerErr(err)
		}
		s.steps.Add(1) // aicrewd recorded it: progress, for the turn loop
		return StepAnswer{OK: true, Status: StepDone, Result: out}
	}
	op, ok := stepOps[call.Op]
	if !ok {
		return refuse("invalid_request", "Unknown step "+call.Op+".", "Use offer, accept, withdraw, claim, work, release, finalize, "+
			"decline, review, answer, stop, confirm-stop, confirm-delivery, recover, pending, inbox, ack, capabilities, escalate or watch-pull.")
	}
	if ans, refused := RefuseBody(call.Op, call.Body); refused {
		return ans
	}
	req := StepRequest{Body: bodyOrEmpty(call.Body), TaskID: call.TaskID}
	if op.fromBody {
		req.Path = attemptsPath + op.root
		var b struct {
			Task struct {
				TaskID string `json:"task_id"`
			} `json:"task"`
		}
		if json.Unmarshal(req.Body, &b) != nil || b.Task.TaskID == "" {
			return refuse("invalid_request", "The body names no task.", "Pass the step's body with its task.")
		}
		req.TaskID = b.Task.TaskID
		if call.Op == "offer" {
			// Before anything is recorded or begun (1aad G1).
			evidence, err := s.driver.Dependencies(ctx, req.TaskID)
			if err != nil && s.isClosing() {
				// The read was cut, which says nothing of the dependencies.
				return notBegun()
			}
			var open *DependenciesOpen
			var unready *TaskNotReady
			if errors.As(err, &unready) {
				return refuse(taskNotReady, "The task is "+unready.State+", not READY.", notReadyNext["offer"])
			}
			if errors.As(err, &open) {
				return refuse("dependencies_open", "The task has dependencies that are not DONE: "+strings.Join(open.Open, ", ")+".",
					"Offer the task once its dependencies are DONE.")
			}
			if err != nil {
				return answerErr(err)
			}
			if req.Body, err = withDependencies(req.Body, evidence); err != nil {
				return refuse("invalid_request", "The offer's body is not a JSON object.", "Pass the offer's body.")
			}
		}
	} else {
		if !attemptIDShape(call.AttemptID) || call.TaskID == "" {
			return refuse("invalid_request", "This step needs the attempt's ID and the aimem task's ID.", "Pass -attempt and -task.")
		}
		req.Path = attemptsPath + "/" + url.PathEscape(call.AttemptID) + "/" + op.action
	}
	if call.Op == "work" && workIntent(req.Body) == "submit" {
		// The last point before the submit (dispatch.go): its automations
		// run in this step, before the submit is sent.
		s.beforeSubmit(ctx, call.AttemptID)
	}
	if s.isClosing() {
		// The step waited for the one before it, or its automations were
		// cut. Recorded now, it would be done at the next start, after its
		// caller was told that it failed.
		return notBegun()
	}
	res, err := s.driver.Run(ctx, req)
	if err != nil {
		if call.Op == "work" && workIntent(req.Body) == "submit" {
			// Another submit of the attempt in this home, its launcher's or
			// an earlier turn's, met this one (submitmeet.go).
			if m, ok := s.meetSubmitFor(ctx, err, call.AttemptID); ok {
				return submitMeetAnswer(err, m, call.AttemptID, workDetail(req.Body))
			}
		}
		return answerErr(err)
	}
	if !res.Settled || res.Outcome == "committed" {
		// The step committed, or was sent and waits to settle: progress,
		// for the turn loop. A refused or uncommitted one is not.
		s.steps.Add(1)
	}
	ans := done(res)
	switch {
	case res.Settled && res.Outcome == "committed":
		ans.NextAction = pausedNote(res)
	case res.Settled:
		ans.OK, ans.Status = false, StepRefused
		ans.NextAction = "The step did not commit. Begin it again, or reconcile the attempt."
	default:
		ans.Status = StepPending
		ans.NextAction = "The step is pending: run `aicrew-agent step recover` after " + res.RetryAfter.String() + "."
	}
	if note := notReadyNote(res); note != "" {
		if ans.Status == StepPending {
			note += " " + ans.NextAction
		}
		ans.NextAction = note
	}
	return ans
}

// pausedNote is what a committed offer's answer says when the operator's
// pause holds its worker, or "". Only a turn that still runs can accept
// the offer before the resume. The coordinator's turn reads this answer alone.
func pausedNote(r StepResult) string {
	withdraw := "`aicrew-agent step withdraw --attempt " + r.AttemptID + " --task " + r.TaskID + "`"
	switch r.WorkerPaused {
	case pausedByMember:
		return "The worker is paused by the operator: it starts no new turn until the resume, so this offer waits unless a " +
			"turn that still runs accepts it. " +
			"To give the task to another worker, withdraw it with " + withdraw + ", then offer the task again."
	case pausedByTeam:
		return "The team is paused by the operator: no member starts a new turn until the resume, so this offer waits " +
			"unless a turn that still runs accepts it, and so would an offer to any other worker. To take it back, use " + withdraw + "."
	}
	return ""
}

// taskNotReady is aimem's refusal of a claim on a task that is not READY.
const taskNotReady = "task_not_ready"

// notReadyNext is the next action after task_not_ready, by the step that
// claims: only the coordinator may triage (PILOT-1 §5).
var notReadyNext = map[string]string{
	"offer": "Triage it to READY with aimem's triage_task, then offer it again.",
	"claim": "Only the coordinator may triage it; aicrewd tells the coordinator. Claim it again once it is READY.",
}

// notReadyNote is what the answer of an offer or a claim says when aimem
// refused it as task_not_ready, or "": the task moved out of READY after the
// launcher read it, or the claimer never read it. It names the task, since a
// recovery answers for several steps at once.
func notReadyNote(r StepResult) string {
	next, ok := notReadyNext[r.op]
	if !ok || r.Report.Outcome != "refused" || r.Report.Code != taskNotReady || (r.Settled && r.Outcome == "committed") {
		return ""
	}
	return "aimem refused the step: the task " + r.TaskID + " is not READY. " + next
}

func bodyOrEmpty(b json.RawMessage) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage("{}")
	}
	return b
}

func attemptIDShape(id string) bool {
	return id != "" && len(id) <= 128 && !strings.ContainsAny(id, "/\\ ?#%")
}

// ErrNoLauncher reports that no launcher serves the agent home's step
// channel.
var ErrNoLauncher = errors.New("no aicrew-agent launcher serves this agent home; start the client with `aicrew-agent run`")

// RecordTeam reads the team's projects as the launcher's session and
// records them in the home (team.go).
func (s *StepServer) RecordTeam(ctx context.Context) error {
	return RecordTeam(ctx, s.home, s.driver.Session.stepHubAlias(), s.driver.Session.stepMember(), s.local,
		s.driver.Session.stepToken())
}

// ReportCapabilities verifies the team's requirements with the home's
// credentials and reports them to aicrewd as the launcher's session.
func (s *StepServer) ReportCapabilities(ctx context.Context) ([]CapabilityRow, error) {
	return ReportCapabilities(ctx, s.home, s.local, newAccessAPI(), s.driver.Session.stepToken())
}

// CallStep sends one call to the launcher of home and returns its answer.
func CallStep(ctx context.Context, home string, call StepCall) (StepAnswer, error) {
	call.Version = 1
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", StepSocket(home))
	if err != nil {
		return StepAnswer{}, ErrNoLauncher
	}
	defer conn.Close()
	b, _ := json.Marshal(call)
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return StepAnswer{}, fmt.Errorf("the step channel: %w", err)
	}
	var ans StepAnswer
	if err := json.NewDecoder(io.LimitReader(conn, maxStepRequest)).Decode(&ans); err != nil {
		return StepAnswer{}, fmt.Errorf("the step channel's answer: %w", err)
	}
	return ans, nil
}

// recovered answers a recovery by its worst step: failed if one failed,
// refused if one never began or settled as not committed, pending if one is still pending,
// and done only when every step committed. Its next action says what each of
// them needs, as the step's own answer would have.
func recovered(results []StepResult, err error) StepAnswer {
	ans := done(results)
	var next, pauses []string
	refused, pending := false, false
	for _, r := range results {
		note := r.note
		if note == "" {
			note = notReadyNote(r)
		}
		switch {
		case r.Settled && r.Outcome != "committed":
			ans.OK, ans.Status = false, StepRefused
			refused = refused || note == ""
		case !r.Settled:
			pending = true
		}
		if note != "" {
			next = append(next, note)
		}
		if pause := pausedNote(r); pause != "" {
			pauses = append(pauses, pause)
		}
	}
	if refused {
		next = append(next, "A recovered step did not commit. Begin it again, or reconcile the attempt.")
	}
	if pending {
		next = append(next, "A recovered step is still pending: run `aicrew-agent step recover` later.")
		if ans.Status == StepDone {
			ans.Status = StepPending
		}
	}
	if err != nil {
		ans.OK, ans.Status, ans.Error = false, StepFailed, answerErr(err).Error
	}
	ans.NextAction = strings.Join(append(next, pauses...), " ")
	return ans
}
