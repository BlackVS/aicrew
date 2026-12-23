package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/BlackVS/aicrew/internal/hubteams"
	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

// The team's directions of mail, "who may write to whom" (aicrew task R6;
// CREW-CONTRACT.md, "Who may write to whom"). The operator's route records
// a direction; one worker, runRights, brings the hub's rights to what the
// directions ask for. Every call to the hub that gives or withdraws a right
// is the worker's, one at a time, each read from the store right before it
// (store.NextRight), so an ensure and a change of a direction only have to
// wake it. A removal does not: the next minute's pass withdraws its rights.

const (
	// RightsEvery is how often the worker looks for a call that is due.
	RightsEvery = time.Minute
	// rightsPerMinute bounds the worker's calls to one hub in any minute.
	// The hub admits 60 team.names calls a minute; the rest is the ensures'.
	rightsPerMinute = 30
	// rightsHold is how long after its start the worker makes no call. The
	// calls before a restart are forgotten, and by then they are a minute old.
	rightsHold = time.Minute
	// rightsWait is how long a change of a direction waits for the pass
	// that applies it, within the service's write timeout.
	rightsWait = 8 * time.Second
)

// rightsState is the worker's own state. A restart forgets it: rightsHold
// keeps the minute's bound, and the hub's own time is in the store.
type rightsState struct {
	mu   sync.Mutex
	hubs map[string]*rightsHub
	// waiting are the changes that wait for a pass that begins after them.
	waiting []chan struct{}
	// from is when the worker's first call may be made (rightsHold).
	from time.Time
}

// rightsHub is what the worker knows of one hub: its calls in the last
// minute, and why it takes no right at all at the moment.
type rightsHub struct {
	calls   []time.Time
	problem string // a code of rightsOutcome, "" when the last call was answered
	tries   int
	until   time.Time // no call before it: aicrewd's own wait after a refusal
}

// hub returns the state of a hub; the caller holds mu.
func (r *rightsState) hub(alias string) *rightsHub {
	if r.hubs == nil {
		r.hubs = map[string]*rightsHub{}
	}
	h := r.hubs[alias]
	if h == nil {
		h = &rightsHub{}
		r.hubs[alias] = h
	}
	return h
}

func (s *Server) registerDirections() {
	s.handle(http.MethodGet, opapi.TeamDirectionsPath, s.operator("team.directions", s.showDirections))
	s.handle(http.MethodPost, opapi.TeamDirectionsPath, s.operator("team.direction.set", s.setDirection))
}

func (s *Server) runRights(ctx context.Context) {
	s.rights.mu.Lock()
	s.rights.from = s.rightsNow().Add(s.rightsHold)
	s.rights.mu.Unlock()
	tick := time.NewTicker(s.rightsEvery)
	defer tick.Stop()
	for {
		s.rightsPass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.rightsKick:
		}
	}
}

// kickRights wakes the worker; a wake already pending is enough.
func (s *Server) kickRights() {
	select {
	case s.rightsKick <- struct{}{}:
	default:
	}
}

// rightsPass makes every call that is due. A hub that does not answer, or
// takes no right at all, ends the pass for its teams only.
func (s *Server) rightsPass(ctx context.Context) {
	s.rights.mu.Lock()
	waiting, held := s.rights.waiting, s.rights.from.After(s.rightsNow())
	s.rights.waiting = nil
	s.rights.mu.Unlock()
	defer func() {
		for _, ch := range waiting {
			close(ch)
		}
	}()
	if held {
		return
	}
	teams, err := s.store.RightTeams(ctx, store.ReconcilerCaller())
	if err != nil {
		s.log.Warn("the rights between hub names were not read", "error", err.Error())
		return
	}
	done := map[string]bool{}
	for _, t := range teams {
		for !done[t.Hub] && ctx.Err() == nil {
			if !s.mayCall(t.Hub) {
				done[t.Hub] = true
				break
			}
			call, due, err := s.store.NextRight(ctx, store.ReconcilerCaller(), t.TeamID, s.rightsNow())
			if err != nil {
				s.log.Warn("a team's rights between hub names were not read", "team", t.TeamID, "error", err.Error())
				break
			}
			if !due {
				break
			}
			if !s.applyRight(ctx, t.Hub, call) {
				done[t.Hub] = true
			}
		}
	}
}

// mayCall says whether a call to the hub is allowed now.
func (s *Server) mayCall(alias string) bool {
	b, ok := s.hubs[alias]
	if !ok || b.teams == nil || !b.teams.CanEnsureNames() {
		return false // directionsOf names the reason from the binding itself
	}
	s.rights.mu.Lock()
	defer s.rights.mu.Unlock()
	h, now := s.rights.hub(alias), s.rightsNow()
	h.calls = slices.DeleteFunc(h.calls, func(at time.Time) bool { return now.Sub(at) >= time.Minute })
	return !h.until.After(now) && len(h.calls) < rightsPerMinute
}

// applyRight makes one call and records its outcome. It answers false when
// the hub takes no more calls in this pass.
func (s *Server) applyRight(ctx context.Context, alias string, c store.RightCall) bool {
	s.rights.mu.Lock()
	h := s.rights.hub(alias)
	h.calls = append(h.calls, s.rightsNow())
	s.rights.mu.Unlock()
	var err error
	if hub := s.hubs[alias].teams; c.Give {
		_, err = hub.GiveTeamNameRight(ctx, c.TeamID, c.ToAgent, c.Sender)
	} else {
		err = hub.WithdrawTeamNameRight(ctx, c.TeamID, c.ToAgent, c.Sender)
		if hubteams.Code(err) == "name_not_found" {
			err = nil // no name of this membership, so no right to it
		}
	}
	s.holdRights(ctx, alias, err)
	if ctx.Err() != nil {
		return false // aicrewd stops: the row stays, and the next start asks again
	}
	problem, refusal := rightsOutcome(err)
	s.noteHub(alias, problem, err)
	if problem != "" {
		return false
	}
	if refusal != "" {
		s.log.Warn("the hub refused a right between hub names", "team", c.TeamID, "to", c.ToName, "from", c.Sender,
			"give", c.Give, "code", refusal)
		err = s.store.RightRefused(ctx, store.ReconcilerCaller(), c, refusal)
	} else {
		s.log.Info("a right between hub names", "team", c.TeamID, "to", c.ToName, "from", c.Sender, "give", c.Give)
		err = s.store.RightDone(ctx, store.ReconcilerCaller(), c)
	}
	if err != nil {
		// The row still says that the right may stand: the next pass asks
		// the hub again, which changes nothing there.
		s.log.Error("the hub's answer for a right was not recorded", "team", c.TeamID, "error", err.Error())
		return false
	}
	return true
}

// holdRights records the time that a refusal of the hub's team.names
// operation gives, if it gives one: no right's call is made before it. The
// refused call is the worker's own or a member's ensure.
func (s *Server) holdRights(ctx context.Context, alias string, err error) {
	var e *hubteams.Error
	if !errors.As(err, &e) || e.RetryAfter <= 0 {
		return
	}
	// Kept also when aicrewd stops, or the member hangs up, right now.
	if err := s.store.HoldRights(context.WithoutCancel(ctx), store.ReconcilerCaller(), alias, s.rightsNow().Add(e.RetryAfter)); err != nil {
		s.log.Error("the hub's Retry-After was not recorded", "hub", alias, "error", err.Error())
	}
}

// rightsOutcome sorts a call's error into a problem of the whole hub and a
// refusal of this one right; both are "" for a call the hub took.
func rightsOutcome(err error) (problem, refusal string) {
	if err == nil {
		return "", ""
	}
	var e *hubteams.Error
	if !errors.As(err, &e) {
		return hubteams.CodeUnavailable, ""
	}
	switch e.Code {
	case "name_not_found", "name_inactive", "profile_disabled", "not_found", "invalid_request", "name_invalid":
		return "", e.Code
	case hubteams.CodeTeamNamesUnsupported, hubteams.CodeNoTeamNames:
		return hubteams.CodeTeamNamesUnsupported, ""
	case "peer_unauthenticated", "peer_unknown", "peer_forbidden", "tls_required", "unsupported_version":
		return "hub_peer_refused", ""
	case "rate_limited":
		return "rate_limited", ""
	case hubteams.CodeUnavailable:
		if e.Reason == "credential_file" {
			return "peer_credential_unreadable", "" // nothing was sent to the hub
		}
	}
	return hubteams.CodeUnavailable, ""
}

// noteHub keeps what a call said about the whole hub. A hub that did not
// answer, or was not asked for want of a readable credential, is asked at
// the next pass; one that refuses is left alone for a wait that grows. The
// hub's own Retry-After is kept apart, in the store (holdRights).
func (s *Server) noteHub(alias, problem string, err error) {
	s.rights.mu.Lock()
	defer s.rights.mu.Unlock()
	h := s.rights.hub(alias)
	if problem != "" && problem != h.problem {
		s.log.Warn("the hub takes no right between hub names", "hub", alias, "code", problem, "hub_code", hubteams.Code(err),
			"reason", hubReason(err))
	}
	h.problem = problem
	switch problem {
	case "":
		h.tries, h.until = 0, time.Time{}
	case hubteams.CodeUnavailable, "rate_limited", "peer_credential_unreadable":
		h.until = time.Time{}
	default:
		h.until = s.rightsNow().Add(store.RetryWait(h.tries))
		h.tries++
	}
}

func (s *Server) rightsNow() time.Time {
	if s.rightsClock != nil {
		return s.rightsClock()
	}
	return time.Now()
}

// showDirections is GET /v1/admin/team/directions?id=TEAM.
func (s *Server) showDirections(w http.ResponseWriter, r *http.Request, op store.Caller) (string, string) {
	id := r.URL.Query().Get("id")
	if id == "" {
		adminRefuse(w, http.StatusBadRequest, opapi.CodeInvalid, "the query names the team: ?id=TEAM")
		return opapi.CodeInvalid, ""
	}
	return s.answerDirections(w, r, op, id, nil)
}

// setDirection is POST /v1/admin/team/directions. The change is recorded
// before the hub is asked, and the answer says what the hub has taken once
// a pass that began after it ended, or once the wait did.
func (s *Server) setDirection(w http.ResponseWriter, r *http.Request, op store.Caller) (string, string) {
	var req opapi.DirectionRequest
	if !adminBody(w, r, &req) {
		return opapi.CodeInvalid, ""
	}
	if req.TeamID == "" || req.On == nil {
		adminRefuse(w, http.StatusBadRequest, opapi.CodeInvalid, "the body names the team, both ends and on")
		return opapi.CodeInvalid, ""
	}
	d, err := s.store.SetDirection(r.Context(), op, commandKey(), req.TeamID, store.Direction{
		From: store.DirectionEnd{Kind: store.EndKind(req.From.Kind), Ref: req.From.Ref},
		To:   store.DirectionEnd{Kind: store.EndKind(req.To.Kind), Ref: req.To.Ref}, On: *req.On})
	if err != nil {
		return adminFail(w, err), ""
	}
	passed := make(chan struct{})
	s.rights.mu.Lock()
	if d.Changed {
		for _, h := range s.rights.hubs {
			h.until = time.Time{} // the operator may have just repaired it
		}
	}
	s.rights.waiting = append(s.rights.waiting, passed)
	s.rights.mu.Unlock()
	s.kickRights()
	wait := time.NewTimer(s.rightsWait)
	defer wait.Stop()
	select {
	case <-passed:
	case <-wait.C:
	case <-r.Context().Done():
	}
	return s.answerDirections(w, r, op, req.TeamID, &d.Direction)
}

func (s *Server) answerDirections(w http.ResponseWriter, r *http.Request, op store.Caller, team string, changed *store.Direction) (string, string) {
	t, err := s.store.GetTeamDirections(r.Context(), op, team)
	if err != nil {
		return adminFail(w, err), ""
	}
	problem := s.rightsProblem(t.Hub)
	if problem == "" && t.NotBefore.After(s.rightsNow()) {
		problem = "rate_limited" // said to a member's ensure, or before aicrewd's start
	}
	out := directionsOf(t, problem)
	for i, d := range t.Directions {
		out.Directions[i].Changed = changed != nil && d.From == changed.From && d.To == changed.To
	}
	writeJSON(w, http.StatusOK, out)
	return "ok", t.TeamID
}

// rightsProblem is why the team's hub takes no right at all, or "".
func (s *Server) rightsProblem(alias string) string {
	b, ok := s.hubs[alias]
	switch {
	case alias == "":
		return "team_without_hub"
	case !ok || b.teams == nil:
		return "hub_not_configured"
	case !b.teams.CanEnsureNames():
		return hubteams.CodeNoTeamNames
	}
	s.rights.mu.Lock()
	defer s.rights.mu.Unlock()
	return s.rights.hub(alias).problem
}

// directionsOf forms the operator's answer from one read of the table.
func directionsOf(t store.TeamDirections, problem string) opapi.TeamDirections {
	out := opapi.TeamDirections{TeamID: t.TeamID, TeamName: t.TeamName, Problem: problem,
		Directions: []opapi.TeamDirection{}, Withdrawing: []opapi.TeamRight{}}
	members := map[string]store.DirectionMember{}
	for _, m := range t.Members {
		members[m.AgentID] = m
	}
	end := func(e store.DirectionEnd) opapi.DirectionEnd {
		m := members[e.Ref]
		return opapi.DirectionEnd{Kind: string(e.Kind), Ref: e.Ref, Label: m.Label, Removed: m.Removed}
	}
	right := func(k store.RightKey) opapi.TeamRight {
		return opapi.TeamRight{From: k.Sender, To: k.ToName, Refusal: t.Rights[k].Refusal}
	}
	wanted := t.Wanted()
	for _, d := range t.Directions {
		v := opapi.TeamDirection{From: end(d.From), To: end(d.To), On: d.On, Default: d.Default()}
		keys, unnamed := t.Covers(d)
		slices.SortFunc(keys, compareRights)
		for _, k := range keys {
			r, stands := t.Rights[k]
			switch by := wanted[k]; {
			case d.On:
				v.Rights++
				if r.Given {
					v.Given++
				} else if r.Refusal != "" {
					v.Refused = append(v.Refused, right(k))
				}
			case len(by) > 0:
				kept := opapi.KeptRight{From: k.Sender, To: k.ToName}
				for _, o := range by {
					kept.By = append(kept.By, opapi.DirectionEnds{From: end(o.From), To: end(o.To)})
				}
				v.Kept = append(v.Kept, kept)
			case stands:
				v.Withdrawing = append(v.Withdrawing, right(k))
			}
		}
		if d.On {
			for _, m := range unnamed {
				v.Unnamed = append(v.Unnamed, m.Label)
			}
			if len(keys)+len(unnamed) == 0 {
				v.Nothing = nothingToApply(t, d)
			}
		}
		out.Directions = append(out.Directions, v)
	}
	var left []store.RightKey
	for k := range t.Rights {
		if _, ok := wanted[k]; !ok {
			left = append(left, k)
		}
	}
	slices.SortFunc(left, compareRights)
	for _, k := range left {
		out.Withdrawing = append(out.Withdrawing, right(k))
	}
	return out
}

func compareRights(a, b store.RightKey) int {
	return slices.Compare([]string{a.ToName, a.Sender, a.ToAgent}, []string{b.ToName, b.Sender, b.ToAgent})
}

// nothingToApply is why a direction that is on covers no pair of members.
func nothingToApply(t store.TeamDirections, d store.Direction) string {
	present, coordinators := 0, 0
	for _, m := range t.Members {
		if m.Removed {
			if (d.From.Kind == store.EndMember && d.From.Ref == m.AgentID) || (d.To.Kind == store.EndMember && d.To.Ref == m.AgentID) {
				return opapi.NothingRemoved
			}
			continue
		}
		present++
		if m.Role == store.RoleCoordinator {
			coordinators++
		}
	}
	switch {
	case present == 0:
		return opapi.NothingNoMembers
	case coordinators == 0 && (d.From.Kind == store.EndCoordinator || d.To.Kind == store.EndCoordinator):
		return opapi.NothingNoCoordinator
	}
	return opapi.NothingNoOther
}
