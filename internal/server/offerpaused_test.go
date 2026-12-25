package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/store"
)

// setPause pauses agent, or the team when agent is empty, or resumes it.
func (e *coordEnv) setPause(t *testing.T, key, agent string, paused bool) *store.Pause {
	t.Helper()
	reason := ""
	if paused {
		reason = "private words of the operator"
	}
	res, err := e.store.SetPause(context.Background(), e.op, key, e.team.ID, agent, paused, reason)
	if err != nil || !res.Changed {
		t.Fatalf("pause %s: %+v %v", key, res, err)
	}
	return res.Paused
}

// begun begins an offer of task-1 to the worker, which aimem commits.
func (e *coordEnv) begun(t *testing.T) (string, store.Step) {
	t.Helper()
	got := e.call(t, e.lead.token, AttemptsPath, "offer-1", e.offerBody("task-1", time.Now().Add(time.Hour)))
	st, id := stepOf(t, got), attemptOf(t, got)
	if code := e.aimem.send(t, e.task("task-1"), st); code != "" {
		t.Fatalf("aimem refused the offer: %s", code)
	}
	return id, st
}

// saysPaused fails unless got's worker_paused is want, and absent for "".
func saysPaused(t *testing.T, got reply, want string) {
	t.Helper()
	v, there := got.body["worker_paused"]
	if want == "" && there || want != "" && v != want {
		t.Fatalf("worker_paused %v (there: %v), want %q: %s", v, there, want, got.raw)
	}
	if strings.Contains(got.raw, "private words") {
		t.Fatalf("the answer repeats the operator's reason: %s", got.raw)
	}
}

// An offer to a paused worker is accepted, and its answer says whose pause
// holds the worker at that moment; without a pause it says nothing. Each
// row is one state of the worker; the last three put a pause or a resume
// between the offer's steps.
func TestAnOfferSaysThatItsWorkerIsPaused(t *testing.T) {
	type env = *coordEnv
	nothing := func(*testing.T, env) {}
	member := func(t *testing.T, e env) { e.setPause(t, "p-member", e.worker.agent.ID, true) }
	team := func(t *testing.T, e env) { e.setPause(t, "p-team", "", true) }
	for _, c := range []struct {
		name          string
		before, begun func(*testing.T, env)
		want          string
	}{
		{"active", nothing, nothing, ""},
		{"its own pause, no turn running", func(t *testing.T, e env) {
			p := e.setPause(t, "p-member", e.worker.agent.ID, true)
			if got := e.call(t, e.worker.token, PauseObeyedPath, "",
				map[string]any{"paused_at": p.PausedAt.Format(time.RFC3339Nano)}); got.status != http.StatusOK {
				t.Fatalf("the launcher's report: %d %s", got.status, got.raw)
			}
			if at := e.teamState(t)[e.worker.agent.ID].PauseObeyedAt; at.IsZero() {
				t.Fatal("the worker does not show that it obeys the pause")
			}
		}, nothing, "member"},
		{"its own pause, a turn running", func(t *testing.T, e env) {
			member(t, e)
			if at := e.teamState(t)[e.worker.agent.ID].PauseObeyedAt; !at.IsZero() {
				t.Fatal("the worker obeys the pause already")
			}
		}, nothing, "member"},
		{"the team's pause", team, nothing, "team"},
		{"both pauses", func(t *testing.T, e env) { member(t, e); team(t, e) }, nothing, "team"},
		{"its own pause, the team resumed", func(t *testing.T, e env) {
			member(t, e)
			team(t, e)
			e.setPause(t, "r-team", "", false)
		}, nothing, "member"},
		{"resumed", func(t *testing.T, e env) {
			member(t, e)
			e.setPause(t, "r-member", e.worker.agent.ID, false)
		}, nothing, ""},
		{"another member's pause", func(t *testing.T, e env) { e.setPause(t, "p-indep", e.indep.agent.ID, true) }, nothing, ""},
		{"paused between the begin and the settle", nothing, member, "member"},
		{"resumed between the begin and the settle", member,
			func(t *testing.T, e env) { e.setPause(t, "r-member", e.worker.agent.ID, false) }, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setupCoordination(t)
			c.before(t, e)
			id, st := e.begun(t)
			c.begun(t, e)
			got := e.settleAs(t, e.lead, id, st, "committed", "")
			settled(t, got, "committed", "offered")
			saysPaused(t, got, c.want)

			// aicrew-agent of v0.13.0 reads the same answer as before.
			var old struct {
				Settled bool   `json:"settled"`
				Outcome string `json:"outcome"`
			}
			if err := json.Unmarshal([]byte(got.raw), &old); err != nil || !old.Settled || old.Outcome != "committed" {
				t.Fatalf("an older launcher reads %+v %v", old, err)
			}
		})
	}
}

// The settle seen again answers by the state at that moment: a pause made
// after the first answer is told, and an offer that no longer waits says
// nothing, declined or accepted. No other step's answer names the pause.
func TestOnlyAWaitingOfferSaysThatItsWorkerIsPaused(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		e := setupCoordination(t)
		id, offer := e.offerAndSettle(t, "offer-1", "task-1", time.Now().Add(time.Hour))
		e.setPause(t, "p-1", e.worker.agent.ID, true)
		saysPaused(t, e.settleAs(t, e.lead, id, offer, "committed", ""), "member")

		// The turn that ran at the pause accepts the offer.
		acc := e.accept(t, id, "accept-1")
		if code := e.aimem.send(t, e.task("task-1"), acc); code != "" {
			t.Fatalf("accept: %s", code)
		}
		got := e.settleAs(t, e.worker, id, acc, "committed", "")
		settled(t, got, "committed", "running")
		saysPaused(t, got, "")
		saysPaused(t, e.settleAs(t, e.lead, id, offer, "committed", ""), "")
	})
	t.Run("declined and withdrawn", func(t *testing.T) {
		e := setupCoordination(t)
		id, offer := e.offerAndSettle(t, "offer-1", "task-1", time.Now().Add(time.Hour))
		e.setPause(t, "p-1", e.worker.agent.ID, true)
		if got := e.call(t, e.worker.token, AttemptsPath+"/"+id+"/decline", "decline-1", nil); got.status != http.StatusOK {
			t.Fatalf("decline: %d %s", got.status, got.raw)
		}
		got := e.settleAs(t, e.lead, id, offer, "committed", "")
		settled(t, got, "committed", "offered")
		saysPaused(t, got, "")

		wd := stepOf(t, e.call(t, e.lead.token, AttemptsPath+"/"+id+"/withdraw", "withdraw-1", nil))
		if code := e.aimem.send(t, e.task("task-1"), wd); code != "" {
			t.Fatalf("withdraw: %s", code)
		}
		got = e.settleAs(t, e.lead, id, wd, "committed", "")
		settled(t, got, "committed", "closed")
		saysPaused(t, got, "")
	})
	t.Run("a second offer to the busy worker", func(t *testing.T) {
		e := setupCoordination(t)
		e.offerAndSettle(t, "offer-1", "task-1", time.Now().Add(time.Hour))
		e.setPause(t, "p-1", e.worker.agent.ID, true)
		got := e.call(t, e.lead.token, AttemptsPath, "offer-2", e.offerBody("task-2", time.Now().Add(time.Hour)))
		refused(t, got, http.StatusConflict, "agent_busy")
		if strings.Contains(got.raw, "paused") {
			t.Fatalf("the refusal names the pause: %s", got.raw)
		}
	})
}

// An offer that did not commit or has expired names no pause, and a pause
// that cannot be read leaves the committed offer's answer as it is and is logged.
func TestAnOffersPauseThatCannotBeRead(t *testing.T) {
	e := setupCoordination(t)
	id, _ := e.offerAndSettle(t, "offer-1", "task-1", time.Now().Add(time.Hour))
	e.setPause(t, "p-1", e.worker.agent.ID, true)
	a, err := e.store.GetAttempt(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got := e.srv.offerPaused(context.Background(), a, store.Settlement{Settled: true, Outcome: "not_committed"}); got != "" {
		t.Fatalf("an offer that did not commit says %q", got)
	}
	committed := store.Settlement{Settled: true, Outcome: string(store.HintCommitted)}
	if got := e.srv.offerPaused(context.Background(), a, committed); got != "member" {
		t.Fatalf("the committed offer says %q", got)
	}
	expired := a
	expired.OfferExpiresAt = time.Now().Add(-time.Second)
	if got := e.srv.offerPaused(context.Background(), expired, committed); got != "" {
		t.Fatalf("an expired offer says %q", got)
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if got := e.srv.offerPaused(gone, a, committed); got != "" || !strings.Contains(e.logs.String(), "read the pause of an offer's worker") {
		t.Fatalf("an unreadable pause says %q; logs %s", got, e.logs.String())
	}
}
