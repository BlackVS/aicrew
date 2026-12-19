package server

import (
	"net/http"
	"time"

	"github.com/BlackVS/aicrew/internal/store"
)

// The pause a member obeys (aicrew task 01a28a37-d681; CREW-CONTRACT.md,
// "The pause a member obeys"). A member's turn loop reports, from each
// tick that reads a pause, the paused_at of the pause it obeys; such a tick
// runs between turns. aicrewd keeps the report in memory, with its own
// clock at receipt, only while that pause is in force for the member, and
// the team state shows it only for the pause in force: a report of
// another pause, or one after a resume, leaves no trace, and a resume
// needs no clearing call. A restart forgets it until the next tick.

// PauseObeyedPath is the report, POST {"paused_at"} under the session
// token. It is not a step and needs no Idempotency-Key.
const PauseObeyedPath = "/v1/crew/pause-obeyed"

// maxPauseObeyedBody bounds the report's body.
const maxPauseObeyedBody = 1 << 10

type memberKey struct{ team, agent string }

// pauseObeyed is the pause a member last reported it obeys, by its
// paused_at, and when aicrewd received that report.
type pauseObeyed struct{ pausedAt, at time.Time }

func (s *Server) registerPauseObeyed() {
	s.handle(http.MethodPost, PauseObeyedPath, s.reportPauseObeyed)
}

// reportPauseObeyed records the token's member's report when it names the
// pause in force for the member, the team's or its own, and answers ok
// either way: a report that crossed a resume or a new pause is a race, not
// a fault.
func (s *Server) reportPauseObeyed(w http.ResponseWriter, r *http.Request) {
	var in struct {
		PausedAt *time.Time `json:"paused_at"`
	}
	token, _, ok := s.stepRequestMax(w, r, false, &in, maxPauseObeyedBody)
	if !ok {
		return
	}
	if in.PausedAt == nil || in.PausedAt.IsZero() {
		s.refuseSession(w, r, "invalid_request", false, 0)
		return
	}
	b, err := s.store.AuthenticateSessionToken(r.Context(), token)
	if err != nil {
		s.refuseSession(w, r, refusalCode(err), false, 0)
		return
	}
	p, err := s.store.PauseFor(r.Context(), b.TeamID, b.AgentID)
	if err != nil {
		s.refuseSession(w, r, refusalCode(err), false, 0)
		return
	}
	if p != nil && p.PausedAt.Equal(*in.PausedAt) {
		s.live.obey(b.TeamID, b.AgentID, p.PausedAt, time.Now())
	}
	writeJSON(w, http.StatusOK, struct{}{})
}

// obey records that the member obeys the pause of pausedAt, received at
// now. The members remembered are bounded as the sessions are.
func (l *liveness) obey(team, agent string, pausedAt, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.obeyed == nil {
		l.obeyed = map[memberKey]pauseObeyed{}
	}
	k := memberKey{team, agent}
	if _, known := l.obeyed[k]; !known && len(l.obeyed) >= maxLiveness {
		for id, v := range l.obeyed {
			if now.Sub(v.at) > store.WorkingWindow {
				delete(l.obeyed, id)
			}
		}
		if len(l.obeyed) >= maxLiveness {
			return
		}
	}
	v := l.obeyed[k]
	if !v.pausedAt.Equal(pausedAt) {
		// The first report of this pause: from then on it is obeyed.
		v = pauseObeyed{pausedAt: pausedAt, at: now}
	}
	l.obeyed[k] = v
}

// obeyedSince is when the member was first heard to obey the pause of
// pausedAt, zero when it was not.
func (l *liveness) obeyedSince(team, agent string, pausedAt time.Time) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	v, ok := l.obeyed[memberKey{team, agent}]
	if !ok || !v.pausedAt.Equal(pausedAt) {
		return time.Time{}
	}
	return v.at
}
