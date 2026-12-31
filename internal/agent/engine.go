package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"
)

// Timing (CC3 decisions D-3b and D-3c).
const (
	// A handle is refreshed when a third of its life remains, and never
	// later than refreshFloor before it expires.
	refreshFloor = 90 * time.Second
	// The session is resumed with a new proof this long before the session
	// token's ceiling, so a long session never stalls.
	resumeLead = 10 * time.Minute
	// Retries back off from retryBase to retryCap. At least 10 s between
	// refreshes keeps within aicrewd's 6 refreshes a minute.
	retryBase = 10 * time.Second
	retryCap  = 60 * time.Second
	// handleOverlap is how long aicrewd still accepts a handle after it
	// issued the next one: identity.v1's bound, store.HandleOverlap there.
	handleOverlap = 60 * time.Second
	// verifyPause is the time between two verifications of one new handle.
	// It does not grow: the old handle's overlap leaves time for few.
	verifyPause = 10 * time.Second
	// entryRounds bounds how many challenges one entry may use, and
	// proofRenewals how many fresh proofs one challenge may use after its
	// proof was refused.
	entryRounds   = 5
	proofRenewals = 3
	// leaveAttempts bounds the retries of a leave whose outcome is unknown.
	leaveAttempts = 6
	// confirmAttempts bounds the requests that confirm a session after its
	// entry; any later request with the token confirms it too.
	confirmAttempts = 3
)

var (
	// ErrSessionEnded reports that aicrew ended the session (left, stopped
	// or removed) while the engine held it.
	ErrSessionEnded = errors.New("the team session has ended")
)

// WorkOutstanding reports a leave that aicrew refused because the member
// still has open work. The session is kept, never forced (D-3g).
type WorkOutstanding struct{ NextAction string }

func (w *WorkOutstanding) Error() string {
	return "the session was kept: the member still has open work in the team. Next: " + w.NextAction
}

// Engine holds one agent's team session. Its secrets exist only in its
// memory. One goroutine drives it: Start, then Run until its context ends,
// or Leave.
type Engine struct {
	Cfg   Config
	Crew  CrewAPI
	Aimem Aimem
	// Reservations runs the member's reservation commands for the step
	// channel; nil when aimem cannot (a test's fake).
	Reservations ReservationCLI
	// NameClient is the client whose hub name the engine ensures after each
	// entry and resume: claude or opencode. Empty ensures none (session
	// start, join).
	NameClient string
	// Names makes the hub name's key and binding; nil when aimem cannot.
	Names HubNames
	Log   *slog.Logger
	// Now and Sleep are the clock; tests replace them.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
	// EntryLimit bounds an entry on the engine's clock (entryLimit); zero,
	// the launcher's, leaves it to ctx and the entry's rounds. join sets it
	// for its own entry (enterConversation).
	EntryLimit time.Duration

	session   Session
	serviceID string
	hubID     string
	token     string
	tokenEnds time.Time
	handleAt  time.Time // when the current handle was obtained
	handleEnd time.Time
	aimemFile string
	// recorded is the session the home's record named when this engine last
	// read or wrote it; empty for no record. Every change of the record
	// compares with it (changeRecord).
	recorded string
	// contacted is the time of the last contact this engine recorded.
	contacted time.Time
	// last is this engine's last contact, and lastUnrecorded why the home's
	// record does not have it; nil when it does.
	last           Contact
	lastUnrecorded error
	// pendingHandle is an entry's handle until bind gives it to aimem.
	pendingHandle string
	// asking is the entry or resume under way, as the contact's record
	// names it.
	asking Contact
	// said holds the notices logged once per run.
	said map[string]bool
	// live guards token and aimemFile, which the step server reads while
	// the engine's goroutine may resume or rebind the session. The engine's
	// own goroutine reads them without it.
	live sync.RWMutex
	// temps readies the folder of the clients' temporary files
	// (Engine.turnTemps).
	temps     *turnTemps
	tempsOnce sync.Once
}

// NewEngine assembles an engine for cfg. Aimem's lifecycle commands are
// always serialized per session.
func NewEngine(cfg Config, crew CrewAPI, aimem Aimem, log *slog.Logger) *Engine {
	e := &Engine{Cfg: cfg, Crew: crew, Aimem: Serialize(aimem, LockDir(cfg.Home)), Log: log, Now: time.Now, Sleep: sleepCtx}
	if n, ok := aimem.(HubNames); ok {
		e.Names = n
	}
	e.Reservations, _ = aimem.(ReservationCLI)
	return e
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// LockDir is where an agent home keeps its per-session aimem locks.
func LockDir(home string) string { return filepath.Join(home, "state", "locks") }

func newKey(purpose string) string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "aicrew-agent-" + purpose + "-" + hex.EncodeToString(b[:])
}

func backoff(attempt int, hint time.Duration) time.Duration {
	d := retryBase << min(attempt, 3)
	if d > retryCap {
		d = retryCap
	}
	return max(d, hint)
}

func retryAfter(err error) time.Duration {
	var r *Refusal
	if errors.As(err, &r) {
		return r.RetryAfter
	}
	return 0
}

// SessionID is the held session's ID, and AimemFile the path of aimem's
// session file for it (the value of AIMEM_TEAM_SESSION).
func (e *Engine) SessionID() string { return e.session.ID }
func (e *Engine) AimemFile() string { return e.aimemFile }

// RecordOpenAttempts records the team's open attempts in the home's
// OpenAttemptsFile when the held session is the team's coordinator's; ok is
// false for any other role, which records nothing.
func (e *Engine) RecordOpenAttempts(ctx context.Context) (o OpenAttempts, ok bool, err error) {
	if e.session.Role != "coordinator" {
		return OpenAttempts{}, false, nil
	}
	r, isReader := e.Crew.(attemptsReader)
	if !isReader {
		return OpenAttempts{}, false, nil
	}
	o, err = RecordOpenAttempts(ctx, e.Cfg.Home, r, e.stepToken(), e.Now())
	return o, true, err
}

// Start enters the agent's team, or resumes the session a restarted client
// recorded, and binds aimem to it.
func (e *Engine) Start(ctx context.Context) error {
	if err := e.takeSession(ctx); err != nil {
		return err
	}
	return e.bindAndName(ctx)
}

// takeSession is the entry step of a start: it ends when aicrewd took the
// resume of the recorded session or a new entry. A recorded session that has
// ended is forgotten and the team entered anew.
func (e *Engine) takeSession(ctx context.Context) error {
	st, ok, err := LoadState(e.Cfg.Home)
	if err != nil {
		return err
	}
	e.recorded = st.SessionID
	if ok && st.AgentID == e.Cfg.AgentID && st.TeamID == e.Cfg.TeamID {
		err := e.enter(ctx, st.SessionID)
		switch code := codeOf(err); {
		case err == nil:
			e.setAimemFile(st.AimemFile)
			return nil
		case code == "context_stale" || code == "role_forbidden":
			e.Log.Info("the recorded session has ended; entering the team anew", "session", st.SessionID)
			if err := e.forget(); err != nil {
				return err
			}
		default:
			return err
		}
	}
	return e.enter(ctx, "")
}

// StartRefused is the refusal of the held token by any request so far: the
// session was replaced or resumed elsewhere, so a start that got one must
// report no success and start no client. A start asks it once, after its
// last request (startSteps, and `session start` after the open attempts).
// The requests themselves only log their failures, as every other one is no
// reason to end a start.
func (e *Engine) StartRefused() error {
	c, ok := e.Crew.(interface{ TokenRefused(token string) error })
	if !ok {
		return nil
	}
	if err := c.TokenRefused(e.stepToken()); err != nil {
		return fmt.Errorf("the session was entered, but its token is refused: %w", err)
	}
	return nil
}

// bindAndName binds aimem to the entered or resumed session, then ensures
// the member's hub name, whose outcome is only logged.
func (e *Engine) bindAndName(ctx context.Context) error {
	if err := e.bind(ctx); err != nil {
		return err
	}
	e.ensureName(ctx)
	return nil
}

// enter proves the agent's identity and enters its team, or resumes
// sessionID. It follows the client rule of the session API: a retry reuses
// the key only after the earlier attempt was abandoned, the secrets kept are
// those of the latest request sent, and a challenge that has expired is
// replaced by a new one with a new proof.
func (e *Engine) enter(ctx context.Context, sessionID string) error {
	limit := e.newEntryLimit()
	e.asking = Contact{Request: askEntry}
	if sessionID != "" {
		e.asking = Contact{Request: askResume, Session: sessionID}
	}
	for round := 0; round < entryRounds; round++ {
		ch, err := e.challenge(ctx, limit)
		if err != nil {
			return err
		}
		if err := limit.due(time.Time{}); err != nil {
			return err
		}
		receipt, err := e.prove(ctx, ch)
		if err != nil {
			return err
		}
		key := newKey("enter")
		limit.newKey()
		team := ""
		if sessionID == "" {
			team = e.Cfg.TeamID
		}
		renewals := 0
		for attempt := 0; ; attempt++ {
			if err := limit.due(ch.ExpiresAt); err != nil {
				return err
			}
			entry, err := e.Crew.Enter(ctx, key, receipt, ch.ServiceID, ch.ID, team, sessionID)
			if err == nil {
				e.adopt(entry, ch)
				return nil
			}
			limit.answered(err)
			if codeOf(err) == "challenge_invalid" || !e.Now().Before(ch.ExpiresAt) {
				e.contactFailed(ctx, e.asking, err, true)
				break // a new challenge and a new proof
			}
			// A refused proof is a known outcome: aicrewd refused before
			// committing anything. The receipt may have outlived its 60 s
			// while the challenge is still valid, so a fresh proof for the
			// same challenge is tried, a bounded number of times. It is new
			// input, so it goes under a new key; a key whose request did
			// commit is answered by aicrewd's reissue, never by this refusal.
			if codeOf(err) == "proof_invalid" && renewals < proofRenewals {
				renewals++
				e.contactFailed(ctx, e.asking, err, true)
				e.Log.Info("the proof was refused; obtaining a fresh one for the same challenge")
				if err := limit.due(time.Time{}); err != nil {
					return err
				}
				if receipt, err = e.prove(ctx, ch); err != nil {
					return err
				}
				key = newKey("enter")
				limit.newKey()
				continue
			}
			e.contactFailed(ctx, e.asking, err, false)
			if !Retryable(err) {
				return err
			}
			e.Log.Info("entry not answered; retrying with the same key", "reason", reason(err))
			wait, lerr := limit.wait(backoff(attempt, retryAfter(err)), retryAfter(err), ch.ExpiresAt)
			if lerr != nil {
				return lerr
			}
			if err := e.Sleep(ctx, wait); err != nil {
				return err
			}
		}
	}
	return errChallengesUsed
}

// prove gets aimem's proof of the agent's identity for the challenge.
func (e *Engine) prove(ctx context.Context, ch Challenge) (string, error) {
	receipt, err := e.Aimem.Proof(ctx, ch.ServiceID, ch.HubID, ch.ID)
	if err != nil {
		e.contactLocalCause(ctx, e.asking, causeProof)
		return "", &noProof{err}
	}
	return receipt, nil
}

func (e *Engine) challenge(ctx context.Context, limit *entryLimit) (Challenge, error) {
	key := newKey("challenge")
	for attempt := 0; ; attempt++ {
		if err := limit.due(time.Time{}); err != nil {
			return Challenge{}, err
		}
		ch, err := e.Crew.Challenge(ctx, key, e.Cfg.AgentID)
		if err == nil {
			return ch, nil
		}
		e.contactFailed(ctx, e.asking, err, false)
		if !Retryable(err) {
			return ch, err
		}
		limit.last = err // a challenge commits nothing: nothing is lost with it
		wait, lerr := limit.wait(backoff(attempt, retryAfter(err)), retryAfter(err), time.Time{})
		if lerr != nil {
			return Challenge{}, lerr
		}
		if err := e.Sleep(ctx, wait); err != nil {
			return Challenge{}, err
		}
	}
}

// adopt takes an entry's secrets and times; they replace any earlier ones.
func (e *Engine) adopt(entry Entry, ch Challenge) {
	e.session, e.serviceID, e.hubID = entry.Session, ch.ServiceID, ch.HubID
	e.live.Lock()
	e.token, e.tokenEnds = entry.Token, entry.TokenExpires
	e.live.Unlock()
	e.handleAt, e.handleEnd = e.Now(), entry.HandleExpires
	e.pendingHandle = entry.Handle
}

// bind gives aimem the current handle: a new session file, or a refresh of
// the file aimem already holds for the session, then records the session.
func (e *Engine) bind(ctx context.Context) error {
	handle := e.pendingHandle
	e.pendingHandle = ""
	// The session is recorded before aimem is asked: if the binding fails,
	// a restarted client still resumes this session instead of trying to
	// enter the team beside it.
	if err := e.record(e.aimemFile); err != nil {
		return e.unrecorded(err)
	}
	// Until its token is used, aicrewd lets the agent's next entry replace
	// the session. The token is used once the home knows the session and
	// before anything else, so that a confirmed session always has a home
	// that records it, and the time in which it can be replaced is short.
	if err := e.confirm(ctx); err != nil {
		return err
	}
	// The contact is recorded once, when aimem has the session or has
	// refused it, and after the confirmation: a token refused there leaves
	// the line of the launcher that holds the session.
	contact := Contact{Request: e.asking.Request, Session: e.session.ID}
	path, open, err := e.Aimem.Status(ctx, e.session.ID)
	switch {
	case err != nil:
	case open:
		err = e.Aimem.Refresh(ctx, e.session.ID, handle)
	default:
		path, err = e.Aimem.Open(ctx, e.serviceID, e.session.TeamID, e.session.ID, handle)
	}
	if err != nil {
		e.contactLocalCause(ctx, contact, causeBinding)
		return err
	}
	e.setAimemFile(path)
	e.Log.Info("in session", "session", e.session.ID, "team", e.session.TeamID, "generation", e.session.Generation)
	if err := e.record(path); err != nil {
		return e.unrecorded(err)
	}
	contact.Outcome = contactEntered
	e.contact(contact)
	return nil
}

// unrecorded drops the session and its token when the home's record does not
// name the session, so that nothing, a cleanup included, uses the token: a
// used token confirms a session that no home could resume. Left unconfirmed,
// the session is replaced by the agent's next entry. A session that the
// record names is kept: the next start resumes it.
func (e *Engine) unrecorded(err error) error {
	var taken *RecordTaken
	if errors.As(err, &taken) || e.recorded != e.session.ID {
		e.session, e.pendingHandle, e.tokenEnds = Session{}, "", time.Time{}
		e.live.Lock()
		e.token = ""
		e.live.Unlock()
	}
	return err
}

// confirm confirms the held session with aicrewd. A refused token means that
// the session is no longer this launcher's: another entry of the agent
// replaced it, or another client resumed it. Whatever else keeps aicrewd from
// answering, the launcher goes on, and its next request with the token
// confirms: this request alone never keeps a member out.
func (e *Engine) confirm(ctx context.Context) error {
	for attempt := 0; ; attempt++ {
		err := e.Crew.Confirm(ctx, e.token)
		switch {
		case err == nil:
			return nil
		case codeOf(err) == "invalid_token":
			return fmt.Errorf("the session was entered, but its token is refused: %w", err)
		case !Retryable(err) || attempt+1 >= confirmAttempts:
			e.Log.Warn("aicrewd did not confirm the session; the next request does", "session", e.session.ID, "reason", reason(err))
			return nil
		}
		if err := e.Sleep(ctx, backoff(attempt, retryAfter(err))); err != nil {
			return err
		}
	}
}

// record saves the nonsecret recovery record of the held session.
func (e *Engine) record(aimemFile string) error {
	err := changeRecord(e.Cfg.Home, e.recorded, &State{AgentID: e.Cfg.AgentID, TeamID: e.session.TeamID, ServiceID: e.serviceID,
		HubID: e.hubID, SessionID: e.session.ID, Role: e.session.Role, AimemFile: aimemFile, UpdatedAt: e.Now().UTC()})
	if err == nil {
		e.recorded = e.session.ID
	}
	return err
}

// forget removes the record of a session that has ended.
func (e *Engine) forget() error {
	err := changeRecord(e.Cfg.Home, e.recorded, nil)
	if err == nil {
		e.recorded = ""
	}
	return err
}

// forgetLeft is forget for a launcher that has left its session and ends:
// a record that another launcher wrote meanwhile stays, and is no failure.
func (e *Engine) forgetLeft() error {
	err := e.forget()
	var taken *RecordTaken
	if errors.As(err, &taken) {
		return nil
	}
	return err
}

// next is when the engine acts again, and whether that is a resume (before
// the token's ceiling) rather than a handle refresh.
func (e *Engine) next() (time.Time, bool) {
	life := e.handleEnd.Sub(e.handleAt)
	lead := max(life/3, refreshFloor)
	refreshAt := e.handleEnd.Add(-lead)
	resumeAt := e.tokenEnds.Add(-resumeLead)
	if !resumeAt.After(refreshAt) {
		return resumeAt, true
	}
	return refreshAt, false
}

// Run keeps the session alive until ctx ends, then leaves it. It returns
// ErrSessionEnded if aicrew ended the session meanwhile.
func (e *Engine) Run(ctx context.Context) error {
	for {
		at, resume := e.next()
		if err := e.Sleep(ctx, at.Sub(e.Now())); err != nil {
			if ctx.Err() != nil {
				return e.leave(context.WithoutCancel(ctx))
			}
			return err
		}
		var err error
		if resume {
			err = e.resume(ctx)
		} else {
			err = e.refresh(ctx)
		}
		if ctx.Err() != nil {
			return e.leave(context.WithoutCancel(ctx))
		}
		if err != nil {
			return err
		}
	}
}

// resume proves afresh and resumes the held session under a new generation.
func (e *Engine) resume(ctx context.Context) error {
	if err := e.enter(ctx, e.session.ID); err != nil {
		if code := codeOf(err); code == "context_stale" || code == "role_forbidden" {
			_ = e.forget()
			return ErrSessionEnded
		}
		return err
	}
	return e.bindAndName(ctx)
}

// refresh obtains a new handle and gives it to aimem. Each attempt uses a
// new key: a replayed refresh returns no handle, and the previous handle
// stays valid for a short overlap. A token that stopped working (a resume
// by another client, a rotation) is replaced by a resume.
func (e *Engine) refresh(ctx context.Context) error {
	// aicrewd does not say when it issued the new handle, and a lost reply
	// leaves one issued unseen. Counted from before the first request, the
	// old handle's end is never taken for later than it is.
	oldEnds := e.Now().Add(handleOverlap)
	if e.handleEnd.Before(oldEnds) {
		oldEnds = e.handleEnd
	}
	contact := Contact{Request: askRefresh, Session: e.session.ID}
	for attempt := 0; ; attempt++ {
		h, err := e.Crew.Refresh(ctx, newKey("refresh"), e.token, e.hubID)
		if err == nil {
			if err := e.giveHandle(ctx, h.Value, oldEnds); err != nil {
				e.contactLocalCause(ctx, contact, causeHandle)
				return err
			}
			e.handleAt, e.handleEnd = e.Now(), h.Expires
			contact.Outcome = contactRefreshed
			e.contact(contact)
			return nil
		}
		switch code := codeOf(err); {
		case code == "invalid_token" || code == "context_stale":
			return e.resume(ctx)
		case !Retryable(err):
			e.contactFailed(ctx, contact, err, false)
			return err
		}
		if !e.Now().Before(e.handleEnd) {
			e.Log.Warn("the handle expired before a refresh succeeded; resuming", "reason", reason(err))
			return e.resume(ctx)
		}
		e.contactFailed(ctx, contact, err, false)
		e.Log.Info("refresh not answered; retrying with a new key", "reason", reason(err))
		if err := e.Sleep(ctx, backoff(attempt, retryAfter(err))); err != nil {
			return err
		}
	}
}

// giveHandle gives aimem the new handle, which aimem verifies with the hub.
// While the hub cannot be asked, the same handle is tried again until the
// old one, which the session file holds meanwhile, ends at oldEnds: another
// handle from aicrewd would not extend it. A refusal is final, and so is a
// failure aimem does not name as the hub's absence.
func (e *Engine) giveHandle(ctx context.Context, handle string, oldEnds time.Time) error {
	for try := 1; ; try++ {
		err := e.Aimem.Refresh(ctx, e.session.ID, handle)
		var away *HubAwayError
		switch {
		case err == nil:
			if try > 1 {
				e.Log.Info("the hub verified the new handle", "try", try)
			}
			return nil
		case ctx.Err() != nil || !errors.As(err, &away):
			return err
		}
		e.Log.Info("the hub could not verify the new handle", "try", try, "reason", err.Error())
		if e.Now().Add(verifyPause).Before(oldEnds) {
			if err := e.Sleep(ctx, verifyPause); err != nil {
				return err
			}
			// The sleep can last longer than asked.
			if e.Now().Before(oldEnds) {
				continue
			}
		}
		return fmt.Errorf("the hub could not verify the new handle before the old one ended (tries: %d): %w", try, err)
	}
}

// LeaveRecorded leaves the session this agent home recorded, from a client
// that does not hold it (aicrew-agent session leave). It proves afresh and
// resumes that session, which fences any client still holding it, then
// leaves. It never enters the team: if the recorded session has already
// ended, it only closes aimem's binding of it and clears the record.
func (e *Engine) LeaveRecorded(ctx context.Context) error {
	st, ok, err := LoadState(e.Cfg.Home)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("no team session is recorded in this agent home")
	}
	e.recorded = st.SessionID
	err = e.enter(ctx, st.SessionID)
	switch code := codeOf(err); {
	case err == nil:
		// The resume moved the session to a new generation. aimem is given
		// its handle before the leave, so that a leave refused for open work
		// keeps the session with a binding that still works.
		e.setAimemFile(st.AimemFile)
		if err := e.bind(ctx); err != nil {
			return err
		}
		return e.leave(ctx)
	case code == "context_stale" || code == "role_forbidden":
		e.session = Session{ID: st.SessionID, TeamID: st.TeamID}
		if err := e.Aimem.Close(ctx, st.SessionID); err != nil {
			return fmt.Errorf("the session has ended, but aimem kept its binding: %w", err)
		}
		e.Log.Info("the recorded session had already ended; its binding is closed", "session", st.SessionID)
		return e.forgetLeft()
	}
	return err
}

// Leave ends the held session: aicrew first, then aimem's binding, which
// aimem drops only once its hub confirms the end. Outstanding work keeps the
// session and is reported (D-3g). A leave whose outcome is unknown is
// retried with the same key; aicrew replays a committed leave.
func (e *Engine) Leave(ctx context.Context) error { return e.leave(ctx) }

func (e *Engine) leave(ctx context.Context) error {
	key := newKey("leave")
	resumed := false
leaving:
	for attempt := 0; ; attempt++ {
		_, err := e.Crew.Leave(ctx, key, e.token)
		if err == nil {
			e.contact(Contact{Outcome: contactLeft, Request: askLeave, Session: e.session.ID})
			break
		}
		var r *Refusal
		switch code := codeOf(err); {
		case code == "work_outstanding" && errors.As(err, &r):
			e.contactFailed(ctx, Contact{Request: askLeave, Session: e.session.ID}, err, false)
			return &WorkOutstanding{NextAction: r.NextAction}
		case code == "invalid_token" && !resumed:
			// The token ended (its ceiling, or a resume elsewhere): prove
			// afresh, then leave with the new one. The resume ends the
			// earlier handle, so aimem gets the new one first: a leave
			// refused for open work keeps a binding that still works.
			resumed = true
			if err := e.enter(ctx, e.session.ID); err != nil {
				if c := codeOf(err); c == "context_stale" || c == "role_forbidden" {
					break leaving // the session has already ended, as the resume's contact says
				}
				return err
			}
			if err := e.bind(ctx); err != nil {
				// Only a refused leave needs the new binding; the leave
				// itself does not wait for aimem.
				e.Log.Warn("aimem's binding was not refreshed after the resume", "error", err.Error())
			}
			key = newKey("leave")
			continue
		case !Retryable(err) || attempt+1 >= leaveAttempts:
			e.contactFailed(ctx, Contact{Request: askLeave, Session: e.session.ID}, err, false)
			return err
		}
		if err := e.Sleep(ctx, backoff(attempt, retryAfter(err))); err != nil {
			return err
		}
	}
	if err := e.Aimem.Close(ctx, e.session.ID); err != nil {
		return fmt.Errorf("left the session, but aimem kept its binding: %w", err)
	}
	e.live.Lock()
	e.token = ""
	e.live.Unlock()
	e.Log.Info("left the session", "session", e.session.ID)
	return e.forgetLeft()
}

// reason names an error for a log line: a refusal code, or "unreachable".
func reason(err error) string {
	if c := codeOf(err); c != "" {
		return c
	}
	return "unreachable"
}
