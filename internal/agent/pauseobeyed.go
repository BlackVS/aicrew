package agent

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// The pause a member obeys (aicrew task 01a28a37-d681; CREW-CONTRACT.md,
// "The pause a member obeys"). A pause stops a member's next turn, not the
// one it runs. The turn loop is one goroutine and a turn runs inside a
// tick, so a tick that reads a pause runs between turns, and every later
// tick reads the pause before it starts one. Such a tick tells aicrewd the
// pause it obeys, by the pause's paused_at; the operator's `pause --wait`
// reads that fact in the team state. Only Tick's pause branches report:
// nothing a turn's steps reach calls the route.

// PauseObeyedPath is aicrewd's route for the report (server.PauseObeyedPath).
const PauseObeyedPath = "/v1/crew/pause-obeyed"

// pauseReportTimeout bounds one report, so a slow aicrewd never holds the
// loop: the tick's pause handling has run before it, and a report that
// does not arrive is sent again at the next tick.
const pauseReportTimeout = 2 * time.Second

// ReportPauseObeyed tells aicrewd that the loop obeys the pause of
// pausedAt, as the launcher's session.
func (s *StepServer) ReportPauseObeyed(ctx context.Context, pausedAt time.Time) error {
	body, err := json.Marshal(struct {
		PausedAt time.Time `json:"paused_at"`
	}{pausedAt})
	if err != nil {
		return err
	}
	_, err = s.local.LocalStep(ctx, newKey("pause"), s.driver.Session.stepToken(), PauseObeyedPath, body)
	return err
}

// obeyPause reports the pause p the tick read, when it names one. A
// failure changes nothing but the log, each kind once in a row: an
// aicrewd without the route, a refusal, or no answer in time. It never
// stops the loop and never admits a turn.
func (l *TurnLoop) obeyPause(ctx context.Context, p *PauseNote) {
	if p == nil || p.PausedAt.IsZero() {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, pauseReportTimeout)
	defer cancel()
	err := l.Host.ReportPauseObeyed(rctx, p.PausedAt)
	kind, msg := "", ""
	var refusal *Refusal
	switch {
	case err == nil:
	case errors.As(err, &refusal) && refusal.Code == "not_found":
		kind, msg = "not_found", "aicrewd does not take the pause a member obeys; the operator's pause --wait "+
			"cannot see this member: upgrade aicrewd"
	case errors.As(err, &refusal):
		kind, msg = "refused:"+refusal.Code, "aicrewd refused the pause this member obeys; it is reported again at the next tick"
	default:
		kind, msg = "unsent", "the pause this member obeys was not reported to aicrewd; it is reported again at the next tick"
	}
	if kind == l.obeyedSaid {
		return
	}
	l.obeyedSaid = kind
	if kind != "" {
		l.Log.Warn(msg, "error", err.Error())
	}
}
