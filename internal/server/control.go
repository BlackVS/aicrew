package server

import (
	"net/http"
	"sync"
	"time"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

// The operator's control of a team (docs/DESIGN-CONTROL-PLANE.md, section
// 4.2 and decision D12; increment C1): the team's state, pause and resume of
// the team or a member, and a nudge. The store holds the pauses and writes
// the nudge's message; this file adds what the service sees of each
// member's session, from which a member's state follows until the runner
// reports it (B2).

func (s *Server) registerControl() {
	s.handle(http.MethodGet, opapi.TeamStatePath, s.operator("team.state", s.teamState))
	s.handle(http.MethodGet, opapi.TeamStatesPath, s.adminRoute("team.states", true, s.teamStates))
	s.handle(http.MethodPost, opapi.TeamPausePath, s.operator("team.pause", s.pauseRoute(false, true)))
	s.handle(http.MethodPost, opapi.TeamResumePath, s.operator("team.resume", s.pauseRoute(false, false)))
	s.handle(http.MethodPost, opapi.MemberPausePath, s.operator("member.pause", s.pauseRoute(true, true)))
	s.handle(http.MethodPost, opapi.MemberResumePath, s.operator("member.resume", s.pauseRoute(true, false)))
	s.handle(http.MethodPost, opapi.MemberNudgePath, s.operator("member.nudge", s.nudge))
	s.handle(http.MethodPost, opapi.MemberRemovePath, s.operator("member.remove", s.removeMember))
	s.handle(http.MethodPost, opapi.MemberRestorePath, s.operator("member.restore", s.restoreMember))
	s.handle(http.MethodPost, opapi.MemberEndSessionPath, s.operator("member.end-session", s.endMemberSession))
}

// endMemberSession is POST /v1/admin/member/end-session: it ends the named
// session of the named member (CREW-CONTRACT.md, "Ending a member's
// session").
func (s *Server) endMemberSession(w http.ResponseWriter, r *http.Request, op store.Caller) (string, string) {
	var req opapi.MemberEndSessionRequest
	if !adminBody(w, r, &req) {
		return opapi.CodeInvalid, ""
	}
	if req.TeamID == "" || req.AgentID == "" || req.SessionID == "" {
		adminRefuse(w, http.StatusBadRequest, opapi.CodeInvalid, "the body names the team, the agent and the session by ID")
		return opapi.CodeInvalid, ""
	}
	_, ended, err := s.store.StopMemberSession(r.Context(), op, commandKey(), req.TeamID, req.AgentID, req.SessionID)
	if err != nil {
		return adminFail(w, err), ""
	}
	writeJSON(w, http.StatusOK, opapi.MemberSessionEnd{TeamID: req.TeamID, AgentID: req.AgentID, SessionID: req.SessionID, Ended: ended})
	return "ok", req.SessionID
}

// liveness is what the service saw of members' sessions since it started:
// when each was last heard from on a member route, and when its wake last
// read the pending list. It is kept in memory: a restart forgets it, and a
// session is then heard from again at its next call.
type liveness struct {
	mu   sync.Mutex
	seen map[string]sessionSeen
	// obeyed is, per member, the last pause its turn loop reported it
	// obeys and when aicrewd received that (pauseobeyed.go).
	obeyed map[memberKey]pauseObeyed
}

type sessionSeen struct{ seen, waited time.Time }

// maxLiveness bounds the sessions remembered; past it, those not heard from
// within the working window are forgotten.
const maxLiveness = 4096

// saw records a session heard from at now, and its wake's pending read when
// waited is set.
func (l *liveness) saw(sessionID string, waited bool, now time.Time) {
	if sessionID == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen == nil {
		l.seen = map[string]sessionSeen{}
	}
	if len(l.seen) >= maxLiveness {
		for id, v := range l.seen {
			if now.Sub(v.seen) > store.WorkingWindow {
				delete(l.seen, id)
			}
		}
	}
	v := l.seen[sessionID]
	v.seen = now
	if waited {
		v.waited = now
	}
	l.seen[sessionID] = v
}

func (l *liveness) of(sessionID string) sessionSeen {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seen[sessionID]
}

func (s *Server) teamState(w http.ResponseWriter, r *http.Request, op store.Caller) (string, string) {
	start := requestEntry(r)
	id := r.URL.Query().Get("id")
	if id == "" {
		adminRefuse(w, http.StatusBadRequest, opapi.CodeInvalid, "the query names the team: ?id=TEAM")
		return opapi.CodeInvalid, ""
	}
	st, err := s.store.GetTeamState(r.Context(), op, id)
	if err != nil {
		return adminFail(w, err), ""
	}
	now := time.Now()
	out := s.teamStateOf(st, now)
	ctx, cancel := reviewReads(r.Context(), start)
	defer cancel()
	s.withInternalReviews(ctx, st, &out)
	writeJSON(w, http.StatusOK, out)
	return "ok", st.TeamID
}

// teamStates is GET /v1/admin/team-states[?team=ID], for the operator and
// an architect credential.
func (s *Server) teamStates(w http.ResponseWriter, r *http.Request, op store.Caller) (string, string) {
	start := requestEntry(r)
	q := r.URL.Query()
	for name := range q {
		if name != "team" {
			adminRefuse(w, http.StatusBadRequest, opapi.CodeInvalid, "the only parameter is team")
			return opapi.CodeInvalid, ""
		}
	}
	list, err := s.store.TeamStates(r.Context(), op, q.Get("team"))
	if err != nil {
		return adminFail(w, err), ""
	}
	now := time.Now()
	out := make([]opapi.TeamState, 0, len(list))
	// One read budget for every team of the list.
	ctx, cancel := reviewReads(r.Context(), start)
	defer cancel()
	for _, st := range list {
		v := s.teamStateOf(st, now)
		s.withInternalReviews(ctx, st, &v)
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
	return "ok", ""
}

// teamStateOf converts the store's team state and derives each member's
// state from its pause and what the service saw of its session.
func (s *Server) teamStateOf(st store.TeamState, now time.Time) opapi.TeamState {
	out := opapi.TeamState{TeamID: st.TeamID, TeamName: st.TeamName, Paused: pauseOf(st.Paused),
		Members: []opapi.MemberState{}, Removed: []opapi.RemovedMember{}, ReadAt: now}
	for _, m := range st.Removed {
		out.Removed = append(out.Removed, opapi.RemovedMember{AgentID: m.AgentID, Label: m.Label})
	}
	for _, m := range st.Members {
		v := opapi.MemberState{AgentID: m.AgentID, Label: m.Label, Role: string(m.Role),
			Profile: opapi.MemberProfile{Model: m.Profile.Model, Client: m.Profile.Client, ClientVersion: m.Profile.ClientVersion},
			Paused:  pauseOf(m.Paused), Unacknowledged: m.Unacknowledged}
		var seen sessionSeen
		if sess := m.Session; sess != nil {
			seen = s.live.of(sess.ID)
			// The store's last-seen time is the session's start or resume.
			if sess.LastSeenAt.After(seen.seen) {
				seen.seen = sess.LastSeenAt
			}
			v.Session = &opapi.MemberSession{ID: sess.ID, Generation: sess.Generation, StartedAt: sess.CreatedAt,
				LastSeenAt: seen.seen, LastWaitedAt: seen.waited, Unconfirmed: !sess.Confirmed}
		}
		var (
			changed time.Time
			phase   store.AttemptPhase
		)
		if a := m.OpenAttempt; a != nil {
			v.OpenAttempt = &opapi.MemberAttempt{ID: a.ID, State: string(a.State), Phase: string(a.Phase),
				HubID: a.Task.HubID, ProjectID: a.Task.ProjectID, TaskID: a.Task.TaskID, UpdatedAt: a.UpdatedAt,
				HandoffUpdatedAt: a.HandoffUpdatedAt}
			if b := a.Block; b != nil {
				v.OpenAttempt.Block = &opapi.AttemptBlock{Reason: b.Reason, Since: b.Since}
			}
			if b := a.HubBlock; b != nil {
				v.OpenAttempt.HubBlock = &opapi.AttemptBlock{Reason: b.Reason, Since: b.Since}
			}
			if w := a.ReviewWait; w != nil {
				v.OpenAttempt.ReviewWait = &opapi.ReviewWait{Pull: w.Pull, URL: w.URL, Head: w.Head, Since: w.Since,
					Overdue: !now.Before(w.Since.Add(store.ReviewPickupAfter))}
			}
			changed, phase = a.UpdatedAt, a.Phase
		}
		// A report is shown only while the member's session is open: a
		// member without one is unknown, whatever it reported before.
		if p := firstPause(st.Paused, m.Paused); p != nil && m.Session != nil {
			v.PauseObeyedAt = s.live.obeyedSince(st.TeamID, m.AgentID, p.PausedAt)
		}
		v.State = store.DeriveState(st.Paused != nil || m.Paused != nil, m.Session, seen.seen, seen.waited, now)
		v.Stalled = store.LooksStalled(v.State, phase, changed, now)
		if h := m.Hold; h != nil {
			v.Hold = &opapi.MemberHold{Kind: h.Kind, AttemptID: h.AttemptID, SpentUSD: h.SpentUSD, SpentNote: h.SpentNote, LimitUSD: h.LimitUSD,
				NextCheck: h.NextCheck, ResetAt: h.ResetAt, Command: h.Command, Messages: h.Messages, Turns: h.Turns,
				Summary: h.Summary, StuckSince: h.StuckSince, Since: h.Since}
		}
		out.Members = append(out.Members, v)
	}
	return out
}

// pauseRoute is a pause (paused set) or a resume of the team, or of one
// member when member is set.
func (s *Server) pauseRoute(member, paused bool) adminAction {
	return func(w http.ResponseWriter, r *http.Request, op store.Caller) (string, string) {
		return s.setPause(w, r, op, member, paused)
	}
}

func (s *Server) setPause(w http.ResponseWriter, r *http.Request, op store.Caller, member, paused bool) (string, string) {
	var in opapi.PauseRequest
	if !adminBody(w, r, &in) {
		return opapi.CodeInvalid, ""
	}
	if member != (in.AgentID != "") {
		msg := "a team's pause names no member: use the member routes"
		if member {
			msg = "name the member: agent_id"
		}
		adminRefuse(w, http.StatusBadRequest, opapi.CodeInvalid, msg)
		return opapi.CodeInvalid, ""
	}
	res, err := s.store.SetPause(r.Context(), op, commandKey(), in.TeamID, in.AgentID, paused, in.Reason)
	if err != nil {
		return adminFail(w, err), ""
	}
	writeJSON(w, http.StatusOK, opapi.PauseResult{TeamID: res.TeamID, AgentID: res.AgentID, Paused: pauseOf(res.Paused),
		Changed: res.Changed})
	outcome := "unchanged"
	if res.Changed {
		outcome = map[bool]string{true: "paused", false: "resumed"}[paused]
	}
	return outcome, res.TeamID
}

func (s *Server) nudge(w http.ResponseWriter, r *http.Request, op store.Caller) (string, string) {
	var in opapi.NudgeRequest
	if !adminBody(w, r, &in) {
		return opapi.CodeInvalid, ""
	}
	m, err := s.store.Nudge(r.Context(), op, commandKey(), in.TeamID, in.AgentID, in.Note)
	if err != nil {
		return adminFail(w, err), ""
	}
	writeJSON(w, http.StatusOK, opapi.Nudge{MessageID: m.ID, Seq: m.Seq, TeamID: m.TeamID, AgentID: m.To, CreatedAt: m.CreatedAt})
	return "sent", m.ID
}

// firstPause is the pause in force for a member: the team's, else its own,
// as store.PauseFor reads it.
func firstPause(team, member *store.Pause) *store.Pause {
	if team != nil {
		return team
	}
	return member
}

func pauseOf(p *store.Pause) *opapi.Pause {
	if p == nil {
		return nil
	}
	return &opapi.Pause{TeamID: p.TeamID, AgentID: p.AgentID, Reason: p.Reason, PausedBy: p.PausedBy, PausedAt: p.PausedAt}
}
