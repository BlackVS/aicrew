package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/BlackVS/aicrew/internal/store"
)

// The offer family's member-driven steps (docs/CREW-CONTRACT.md, "Attempt
// steps"). Under D4(a) the acting member's own aimem connection sends each
// reservation mutation, so a step is two calls: begin records the intent and
// returns coordination.v1's begin response, with the coordination proof, to
// the member; settle then confirms the outcome through aimem's read scope,
// with the member's report as a hint only. Every route authenticates by the
// session token, which alone names the agent, session and generation.

const (
	AttemptsPath = "/v1/crew/attempts"
	ClaimPath    = AttemptsPath + "/claim"
	// EndStepPath asks for the end of a step by its begin's key.
	EndStepPath = "/v1/crew/steps/end"

	maxStepBody = 4 << 10
	// maxReportBody is an automation run's report (forgeevents.go): up to
	// 20 steps of a kibibyte, 4 KiB of turn content, 2 KiB of error and a
	// command of 32 arguments, as the launcher bounds them.
	maxReportBody = 48 << 10
	// maxAnswerBody is an answer's body: its text, at most
	// store.MaxAnswerText as JSON encodes it, in {"text": ...}.
	maxAnswerBody = store.MaxAnswerText + 256
)

// The actions on one attempt, at AttemptsPath/{id}/{action}. Every one is a
// POST, except the handoff, which its worker also reads (handoff.go).
var attemptActions = []string{"accept", "decline", "withdraw", "settle", "stop", "confirm-stop", "release", "review",
	"confirm-delivery", "finalize", "work", "handoff", "answer"}

var attemptIDShape = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

func attemptRoute(action string) string { return AttemptsPath + "/{id}/" + action }

func (s *Server) registerAttempts() {
	s.handle(http.MethodPost, AttemptsPath, s.offer)
	s.handle(http.MethodGet, AttemptsPath, s.openAttempts)
	s.handle(http.MethodPost, ClaimPath, s.claim)
	s.handle(http.MethodPost, EndStepPath, s.endStep)
	handlers := map[string]http.HandlerFunc{"accept": s.accept, "decline": s.decline, "withdraw": s.withdraw,
		"settle": s.settle, "stop": s.requestStop, "confirm-stop": s.confirmStop, "release": s.releaseStopped,
		"review": s.review, "confirm-delivery": s.confirmDelivery, "finalize": s.finalize, "work": s.work,
		"handoff": s.putHandoff, "answer": s.answer}
	for _, action := range attemptActions {
		s.handle(http.MethodPost, attemptRoute(action), handlers[action])
	}
	s.handle(http.MethodGet, attemptRoute("handoff"), s.getHandoff)
}

// openAttempts is GET /v1/crew/attempts: the team's open attempts, for its
// coordinator to reconcile at the start of its session. It takes no query.
func (s *Server) openAttempts(w http.ResponseWriter, r *http.Request) {
	token := sessionToken(r)
	if _, err := s.store.AuthenticateSessionToken(r.Context(), token); err != nil {
		s.refuseSession(w, r, refusalCode(err), false, 0)
		return
	}
	if len(r.URL.Query()) > 0 {
		s.refuseSession(w, r, "invalid_request", false, 0)
		return
	}
	open, err := s.store.OpenAttemptsWithToken(r.Context(), token)
	if err != nil {
		s.refuseSession(w, r, refusalCode(err), false, 0)
		return
	}
	writeJSON(w, http.StatusOK, open)
}

// attemptPath splits an attempt action path into the attempt ID and the
// action's route. The ID must have the attempt ID shape exactly: nothing is
// decoded or cleaned.
func attemptPath(path string) (id, route string, ok bool) {
	rest, found := strings.CutPrefix(path, AttemptsPath+"/")
	if !found {
		return "", "", false
	}
	id, action, found := strings.Cut(rest, "/")
	if !found || !attemptIDShape.MatchString(id) {
		return "", "", false
	}
	for _, a := range attemptActions {
		if action == a {
			return id, attemptRoute(a), true
		}
	}
	return "", "", false
}

// attemptRefusals are the step routes' own refusal codes, in the session
// API's envelope.
var attemptRefusals = []struct {
	err  error
	code string
}{
	{store.ErrTaskBusy, "task_busy"},
	{store.ErrAgentBusy, "agent_busy"},
	{store.ErrAttemptState, "attempt_state"},
	{store.ErrOfferExpired, "offer_expired"},
	{store.ErrOfferDeclined, "offer_declined"},
	{store.ErrOfferStale, "offer_stale"},
	{store.ErrInstructionMismatch, "instruction_mismatch"},
	{store.ErrProcessChanged, "process_changed"},
	{store.ErrStepUnknown, "step_unknown"},
	{store.ErrDeliveryUnconfirmed, "delivery_unconfirmed"},
	{store.ErrSupersedeLimit, "supersede_limit"},
	{store.ErrOutcomeUnknown, "outcome_unknown"},
	{store.ErrProjectNotGranted, "project_not_granted"},
	{store.ErrKeyClosed, "key_closed"},
}

func attemptRefusal(err error) string {
	for _, r := range attemptRefusals {
		if errors.Is(err, r.err) {
			return r.code
		}
	}
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrForbidden) {
		return "attempt_forbidden"
	}
	return refusalCode(err)
}

// stepRequest checks what every step route needs: first a valid session
// token, so nothing about the request is judged for an unauthenticated
// caller; then an Idempotency-Key when key is wanted, and a JSON body within
// the bound, decoded strictly into v. An empty body stands for an empty
// object. The store operation authenticates the token again inside its
// transaction.
func (s *Server) stepRequest(w http.ResponseWriter, r *http.Request, wantKey bool, v any) (token, key string, ok bool) {
	return s.stepRequestMax(w, r, wantKey, v, maxStepBody)
}

// stepRequestMax is stepRequest with the body bound to max bytes.
func (s *Server) stepRequestMax(w http.ResponseWriter, r *http.Request, wantKey bool, v any, max int64) (token, key string, ok bool) {
	token = sessionToken(r)
	b, err := s.store.AuthenticateSessionToken(r.Context(), token)
	if err != nil {
		s.refuseSession(w, r, refusalCode(err), false, 0)
		return "", "", false
	}
	s.live.saw(b.SessionID, false, time.Now())
	if wantKey {
		if key, ok = idempotencyKey(r); !ok {
			s.refuseSession(w, r, "invalid_request", false, 0)
			return "", "", false
		}
	}
	body, bodyOK := readBody(r, max)
	switch {
	case !bodyOK:
		s.refuseSession(w, r, "invalid_request", false, 0)
		return "", "", false
	case len(body) == 0 && v == nil:
		return token, key, true
	case !mediaType(r, "application/json"):
		s.refuseSession(w, r, "invalid_request", false, 0)
		return "", "", false
	case v == nil:
		if !emptyObject(body) {
			s.refuseSession(w, r, "invalid_request", false, 0)
			return "", "", false
		}
	default:
		if err := decodeStrict(body, v); err != nil {
			message := "" // the code's own
			if errors.Is(err, errKeys) {
				message = keysMessage
			}
			s.refuseSessionSaying(w, r, "invalid_request", false, 0, message)
			return "", "", false
		}
	}
	return token, key, true
}

// writeStep answers a begin with coordination.v1's begin response. A replay
// of a step that has already settled has no step to send: no request key.
// (A work update's step has no proof at all, so a missing proof says
// nothing.)
func (s *Server) writeStep(w http.ResponseWriter, r *http.Request, a store.Attempt, step store.Step, err error) {
	switch {
	case err != nil:
		s.refuseSession(w, r, attemptRefusal(err), false, 0)
	case step.RequestKey == "":
		s.refuseSession(w, r, "step_settled", false, 0)
	default:
		w.Header().Set("Location", AttemptsPath+"/"+a.ID)
		writeJSON(w, http.StatusOK, step)
	}
}

// repositoryBody is an offer's or a claim's repository: kind, url and
// access as the hub binds them to the project, and the default branch, base
// commit and branch the offering member resolved.
type repositoryBody struct {
	Kind          string `json:"kind"`
	URL           string `json:"url"`
	Access        string `json:"access"`
	DefaultBranch string `json:"default_branch"`
	BaseCommit    string `json:"base_commit"`
	Branch        string `json:"branch"`
}

func (b repositoryBody) attempt() store.AttemptRepository {
	return store.AttemptRepository{Kind: b.Kind, URL: b.URL, Access: b.Access, DefaultBranch: b.DefaultBranch}
}

type offerBody struct {
	WorkerAgentID     string         `json:"worker_agent_id"`
	Task              store.TaskRef  `json:"task"`
	ExpectedRevision  int64          `json:"expected_revision"`
	Repository        repositoryBody `json:"repository"`
	Process           processPin     `json:"process"`
	InstructionDigest string         `json:"instruction_digest"`
	ExpiresAt         time.Time      `json:"expires_at"`
	// DependencyEvidence is the client's read of the task's dependencies,
	// recorded in the offer's audit (1aad G1).
	DependencyEvidence []store.DependencyEvidence `json:"dependency_evidence"`
}

// offer begins the coordinator's offer of a task to a named worker. The
// reply's Location names the new attempt.
func (s *Server) offer(w http.ResponseWriter, r *http.Request) {
	var in offerBody
	token, key, ok := s.stepRequest(w, r, true, &in)
	if !ok || !s.granted(w, r, token, store.RoleCoordinator, in.Task, in.Repository, in.WorkerAgentID) {
		return
	}
	a, step, err := s.store.BeginOfferWithToken(r.Context(), key, token, store.OfferInput{
		WorkerAgentID: in.WorkerAgentID, Task: in.Task, ExpectedRevision: in.ExpectedRevision,
		BaseCommit: in.Repository.BaseCommit, Branch: in.Repository.Branch, Repository: in.Repository.attempt(),
		ExpiresAt: in.ExpiresAt,
		Process: store.TrustedProcess{InstructionDigest: in.InstructionDigest, Identity: store.ProcessIdentity{
			Repository: in.Process.Repo, Commit: in.Process.Commit, Manifest: in.Process.Manifest}},
		Dependencies: in.DependencyEvidence,
	})
	s.writeStep(w, r, a, step, err)
}

// granted checks, for an offer or a claim, that the team's hub grants the
// task's project and binds it the repository the step names (kind, URL and
// access), by one live team.read (liveGrant), and refuses the step
// otherwise; it reports whether the step may go on. For an offer, worker
// names the worker, whose last capability report must verify the
// repository at the offer's access (capability_missing). A session in
// another role reads nothing: the store refuses its step.
func (s *Server) granted(w http.ResponseWriter, r *http.Request, token string, role store.Role, task store.TaskRef,
	repo repositoryBody, worker string) bool {
	b, err := s.store.AuthenticateSessionToken(r.Context(), token)
	if err != nil {
		s.refuseSession(w, r, refusalCode(err), false, 0)
		return false
	}
	if b.Role != role {
		return true
	}
	g, code := s.liveGrant(r.Context(), b.TeamID, task)
	if code == "" && !sameBinding(g.Repository, repo.Kind, repo.URL, repo.Access) {
		code = "repository_mismatch"
	}
	if code == "" && worker != "" {
		caps, _, err := s.store.AgentCapabilities(r.Context(), worker)
		switch {
		case err != nil:
			code = refusalCode(err)
		case store.CapabilityGap(caps, repo.attempt()) != "":
			host := repo.URL
			if u, err := url.Parse(repo.URL); err == nil {
				host = u.Host
			}
			s.refuseSessionSaying(w, r, "capability_missing", false, 0, fmt.Sprintf(
				"The worker has not verified %s access to the offer's repository on %s; nothing was sent.", repo.Access, host))
			return false
		}
	}
	if code != "" {
		var after time.Duration
		if code == "hub_unavailable" {
			after = hubRetryAfter
		}
		s.refuseSession(w, r, code, false, after)
		return false
	}
	return true
}

// hubRetryAfter is the Retry-After of a step refused because the team's hub
// did not answer its team read.
const hubRetryAfter = 30 * time.Second

// accept begins the worker's acceptance of its offer.
func (s *Server) accept(w http.ResponseWriter, r *http.Request) {
	id, _, _ := attemptPath(requestPath(r))
	var in acceptBody
	token, key, ok := s.stepRequest(w, r, true, &in)
	if !ok {
		return
	}
	a, step, err := s.store.BeginAcceptWithToken(r.Context(), key, token, id, in.InstructionDigest)
	s.writeStep(w, r, a, step, err)
}

// withdraw begins the release of an offer never accepted, by the team's
// current coordinator.
func (s *Server) withdraw(w http.ResponseWriter, r *http.Request) {
	id, _, _ := attemptPath(requestPath(r))
	token, key, ok := s.stepRequest(w, r, true, nil)
	if !ok {
		return
	}
	a, step, err := s.store.BeginWithdrawWithToken(r.Context(), key, token, id)
	s.writeStep(w, r, a, step, err)
}

type attemptView struct {
	ID          string `json:"id"`
	State       string `json:"state"`
	Declined    bool   `json:"declined"`
	Stop        string `json:"stop,omitempty"`
	Phase       string `json:"phase,omitempty"`
	CloseReason string `json:"close_reason,omitempty"`
	// AcceptedResult is the result the current coordinator accepted, and
	// DeliveryResult the one whose delivery a team member confirmed.
	AcceptedResult int64 `json:"accepted_result,omitempty"`
	DeliveryResult int64 `json:"delivery_result,omitempty"`
	// AcceptedHead is the head the accept named and the hub read on the
	// forge; absent when none was checked. Note says, on an accept's
	// answer, why its head was not checked.
	AcceptedHead string `json:"accepted_head,omitempty"`
	Note         string `json:"note,omitempty"`
	// ProcessVerifiedReceipt names the committed claim receipt under which
	// aimem verified the attempt's process pin; absent while the pin is
	// unverified input.
	ProcessVerifiedReceipt string `json:"process_verified_receipt,omitempty"`
	// Repository is the attempt's repository, recorded at its creation;
	// absent for an attempt from before it was recorded.
	Repository *repositoryBody `json:"repository,omitempty"`
	// Blocked says why the team's hub blocks the open attempt.
	Blocked *store.AttemptBlock `json:"blocked,omitempty"`
}

func viewOf(a store.Attempt) attemptView {
	return attemptView{ID: a.ID, State: string(a.State), Declined: a.Declined, Stop: string(a.Stop), Phase: string(a.Phase),
		CloseReason: a.CloseReason, AcceptedResult: a.AcceptedResult, DeliveryResult: a.DeliveryResult, AcceptedHead: a.AcceptedHead,
		ProcessVerifiedReceipt: a.ProcessVerifiedReceipt, Repository: repositoryOf(a), Blocked: a.Blocked}
}

// repositoryOf is an attempt's six repository fields, or nil for an attempt
// that recorded none.
func repositoryOf(a store.Attempt) *repositoryBody {
	if a.Repository.URL == "" {
		return nil
	}
	return &repositoryBody{Kind: a.Repository.Kind, URL: a.Repository.URL, Access: a.Repository.Access,
		DefaultBranch: a.Repository.DefaultBranch, BaseCommit: a.BaseCommit, Branch: a.Branch}
}

// writeAttempt answers a local step with the attempt.
func (s *Server) writeAttempt(w http.ResponseWriter, r *http.Request, a store.Attempt, err error) {
	if err != nil {
		s.refuseSession(w, r, attemptRefusal(err), false, 0)
		return
	}
	writeJSON(w, http.StatusOK, viewOf(a))
}

// decline records the worker's decline. It is local: no step, no proof.
func (s *Server) decline(w http.ResponseWriter, r *http.Request) {
	id, _, _ := attemptPath(requestPath(r))
	token, key, ok := s.stepRequest(w, r, true, nil)
	if !ok {
		return
	}
	a, err := s.store.DeclineWithToken(r.Context(), key, token, id)
	s.writeAttempt(w, r, a, err)
}

type claimBody struct {
	Task              store.TaskRef  `json:"task"`
	ExpectedRevision  int64          `json:"expected_revision"`
	Repository        repositoryBody `json:"repository"`
	Process           processPin     `json:"process"`
	InstructionDigest string         `json:"instruction_digest"`
}

// claim begins an independent member's claim of a task for itself. The
// reply's Location names the new attempt.
func (s *Server) claim(w http.ResponseWriter, r *http.Request) {
	var in claimBody
	token, key, ok := s.stepRequest(w, r, true, &in)
	if !ok || !s.granted(w, r, token, store.RoleIndependent, in.Task, in.Repository, "") {
		return
	}
	a, step, err := s.store.BeginClaimWithToken(r.Context(), key, token, store.ClaimInput{
		Task: in.Task, ExpectedRevision: in.ExpectedRevision, BaseCommit: in.Repository.BaseCommit,
		Branch: in.Repository.Branch, Repository: in.Repository.attempt(),
		InstructionDigest: in.InstructionDigest,
		Process: store.TrustedProcess{InstructionDigest: in.InstructionDigest, Identity: store.ProcessIdentity{
			Repository: in.Process.Repo, Commit: in.Process.Commit, Manifest: in.Process.Manifest}},
	})
	s.writeStep(w, r, a, step, err)
}

// requestStop records the team's current coordinator's request to stop a
// running attempt. It is local: no step, no proof.
func (s *Server) requestStop(w http.ResponseWriter, r *http.Request) {
	id, _, _ := attemptPath(requestPath(r))
	var in stopBody
	token, key, ok := s.stepRequest(w, r, true, &in)
	if !ok {
		return
	}
	a, err := s.store.RequestStopWithToken(r.Context(), key, token, id, in.Reason)
	s.writeAttempt(w, r, a, err)
}

type answerBody struct {
	Text string `json:"text"`
}

// answer records the team's current coordinator's answer to a worker's
// blocked report, which wakes the worker. It is local: no step, no proof.
func (s *Server) answer(w http.ResponseWriter, r *http.Request) {
	id, _, _ := attemptPath(requestPath(r))
	var in answerBody
	token, key, ok := s.stepRequestMax(w, r, true, &in, maxAnswerBody)
	if !ok {
		return
	}
	a, err := s.store.AnswerWithToken(r.Context(), key, token, id, in.Text)
	s.writeAttempt(w, r, a, err)
}

// confirmStop records the worker's confirmation that it stopped. It is
// local: no step, no proof.
func (s *Server) confirmStop(w http.ResponseWriter, r *http.Request) {
	id, _, _ := attemptPath(requestPath(r))
	token, key, ok := s.stepRequest(w, r, true, nil)
	if !ok {
		return
	}
	a, err := s.store.ConfirmStopWithToken(r.Context(), key, token, id)
	s.writeAttempt(w, r, a, err)
}

// releaseStopped begins the holder's release of its stopped attempt, to
// READY or to BLOCKED with a blocker, under the stopped fact.
func (s *Server) releaseStopped(w http.ResponseWriter, r *http.Request) {
	id, _, _ := attemptPath(requestPath(r))
	var in releaseBody
	token, key, ok := s.stepRequest(w, r, true, &in)
	if !ok {
		return
	}
	a, step, err := s.store.BeginStopReleaseWithToken(r.Context(), key, token, id, in.Target, in.Blocker)
	s.writeStep(w, r, a, step, err)
}

type settleBody struct {
	RequestKey string         `json:"request_key"`
	Outcome    store.StepHint `json:"outcome"`
	Code       string         `json:"code,omitempty"`
}

type settleReply struct {
	Settled bool        `json:"settled"`
	Outcome string      `json:"outcome,omitempty"`
	Attempt attemptView `json:"attempt"`
	// WorkerPaused is whose pause holds the worker of an offer that waits:
	// "team" or "member"; absent when none does.
	WorkerPaused string `json:"worker_paused,omitempty"`
}

// offerPaused is settleReply's WorkerPaused, read at the answer: the pause
// in force for the worker of a committed offer that it can still accept. The
// offer is committed by then, so a pause that cannot be read is logged and
// changes nothing in the answer.
func (s *Server) offerPaused(ctx context.Context, a store.Attempt, set store.Settlement) string {
	if set.Outcome != string(store.HintCommitted) || a.State != store.AttemptOffered || a.Declined ||
		!time.Now().Before(a.OfferExpiresAt) {
		return ""
	}
	p, err := s.store.PauseFor(ctx, a.TeamID, a.WorkerAgentID)
	switch {
	case err != nil:
		s.log.Error("read the pause of an offer's worker", "attempt", a.ID, "err", err)
		return ""
	case p == nil:
		return ""
	case p.AgentID == "":
		return "team"
	}
	return "member"
}

// stepReadBudget bounds every read-scope lookup of one settle request
// (store.ReaderUntil), inside the server's write deadline: a step may read
// several proofs or keys, each with its own client budget.
const stepReadBudget = 7 * time.Second

// settleReadBudget is stepReadBudget; a test shortens it.
var settleReadBudget = stepReadBudget

// settle settles a step the member began. It is idempotent: a pending step
// answers 202 with Retry-After, and the client settles again.
func (s *Server) settle(w http.ResponseWriter, r *http.Request) {
	start := requestEntry(r)
	id, _, _ := attemptPath(requestPath(r))
	var in settleBody
	token, _, ok := s.stepRequest(w, r, false, &in)
	if !ok {
		return
	}
	if !keyShape.MatchString(in.RequestKey) {
		s.refuseSession(w, r, "invalid_request", false, 0)
		return
	}
	// The lookups share one deadline; the store's own work keeps the
	// request's context.
	reader := store.ReaderUntil(s.reader, start.Add(settleReadBudget))
	a, set, err := s.store.SettleWithToken(r.Context(), token, reader, id, in.RequestKey,
		store.StepReport{Outcome: in.Outcome, Code: in.Code})
	switch {
	case err != nil:
		s.refuseSession(w, r, attemptRefusal(err), false, set.RetryAfter)
	case set.Settled:
		writeJSON(w, http.StatusOK, settleReply{Settled: true, Outcome: set.Outcome, Attempt: viewOf(a),
			WorkerPaused: s.offerPaused(r.Context(), a, set)})
	default:
		w.Header().Set("Retry-After", strconv.Itoa(retrySeconds(set.RetryAfter)))
		writeJSON(w, http.StatusAccepted, settleReply{Attempt: viewOf(a)})
	}
}

type endStepReply struct {
	State      store.StepEndState  `json:"state"`
	AttemptID  string              `json:"attempt_id,omitempty"`
	RequestKey string              `json:"request_key,omitempty"`
	Operation  store.ReservationOp `json:"operation,omitempty"`
	Outcome    string              `json:"outcome,omitempty"`
	// WorkerPaused is settleReply's, for a committed offer.
	WorkerPaused string `json:"worker_paused,omitempty"`
}

// endStep says what became of the step the member began under its
// Idempotency-Key, and closes the key when it began none
// (store.EndStepWithToken). The answer never repeats the key.
func (s *Server) endStep(w http.ResponseWriter, r *http.Request) {
	token, key, ok := s.stepRequest(w, r, true, nil)
	if !ok {
		return
	}
	end, err := s.store.EndStepWithToken(r.Context(), key, token)
	if err != nil {
		s.refuseSession(w, r, attemptRefusal(err), false, 0)
		return
	}
	out := endStepReply{State: end.State, AttemptID: end.Attempt.ID, RequestKey: end.RequestKey, Operation: end.Operation,
		Outcome: end.Outcome}
	if end.State == store.StepSettled {
		out.WorkerPaused = s.offerPaused(r.Context(), end.Attempt, store.Settlement{Settled: true, Outcome: end.Outcome})
	}
	writeJSON(w, http.StatusOK, out)
}

// retrySeconds is Retry-After in whole seconds, rounded up, at least one.
func retrySeconds(d time.Duration) int {
	return max(int((d+time.Second-1)/time.Second), 1)
}

// review records the team's current coordinator's decision on the latest
// submitted result: accept or rework. It is local.
func (s *Server) review(w http.ResponseWriter, r *http.Request) {
	id, _, _ := attemptPath(requestPath(r))
	var in reviewBody
	token, key, ok := s.stepRequest(w, r, true, &in)
	if !ok {
		return
	}
	c, ok := s.checkAcceptHead(w, r, token, id, in)
	if !ok {
		return
	}
	a, err := s.store.ReviewWithToken(r.Context(), key, token, id,
		store.ResultReview{ResultSeq: in.ResultSeq, Decision: in.Decision, Head: c.head, Pull: c.pull})
	if errors.Is(err, store.ErrPullChanged) {
		s.refuseSessionSaying(w, r, "accept_refused", false, 0, acceptPullMoved)
		return
	}
	if err == nil && in.Decision == store.ReviewAccept {
		s.kickMerges()
	}
	if err != nil || c.note == "" {
		s.writeAttempt(w, r, a, err)
		return
	}
	v := viewOf(a)
	v.Note = c.note
	writeJSON(w, http.StatusOK, v)
}

// confirmDelivery records the team's current coordinator's confirmation that
// the accepted result was delivered, with the evidence it gathered from the
// forge. It is local; aicrew queries no forge.
func (s *Server) confirmDelivery(w http.ResponseWriter, r *http.Request) {
	id, _, _ := attemptPath(requestPath(r))
	var in deliveryBody
	token, key, ok := s.stepRequest(w, r, true, &in)
	if !ok {
		return
	}
	a, err := s.store.ConfirmDeliveryWithToken(r.Context(), key, token, id, in.ResultSeq, in.Evidence)
	s.writeAttempt(w, r, a, err)
}

// finalize begins finalizing the accepted result as DONE. The body names the
// result only: its terminal evidence is the confirmed delivery's, which the
// begin response returns for the member to send.
func (s *Server) finalize(w http.ResponseWriter, r *http.Request) {
	id, _, _ := attemptPath(requestPath(r))
	var in finalizeBody
	token, key, ok := s.stepRequest(w, r, true, &in)
	if !ok {
		return
	}
	a, step, err := s.store.BeginFinalizeWithToken(r.Context(), key, token, id, in.ResultSeq)
	s.writeStep(w, r, a, step, err)
}

// work begins the holder's work update: block with a blocker, submit with a
// result reference, or resume. The step has no proof. With supersedes, the
// same update (repeating its intent and detail) gets a new request key, and
// the superseded key becomes an alias of the step.
func (s *Server) work(w http.ResponseWriter, r *http.Request) {
	id, _, _ := attemptPath(requestPath(r))
	var in workBody
	token, key, ok := s.stepRequest(w, r, true, &in)
	if !ok {
		return
	}
	var (
		a    store.Attempt
		step store.Step
		err  error
	)
	if in.Supersedes != "" {
		a, step, err = s.store.SupersedeWorkWithToken(r.Context(), key, token, id, in.Supersedes, in.Intent, in.Detail)
	} else {
		a, step, err = s.store.BeginWorkWithToken(r.Context(), key, token, id, in.Intent, in.Detail)
	}
	s.writeStep(w, r, a, step, err)
}
