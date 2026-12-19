package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/agent"
	"github.com/BlackVS/aicrew/internal/opapi"
)

// The pause a member obeys (aicrew task 01a28a37-d681): the report is kept
// only for the pause in force, by its instant, with aicrewd's own receipt
// time, and a report that names no pause in force leaves no trace a reader
// could take for an obeyed pause, in either order with a resume or a new
// pause. The rows are those of the task's table (comment 1030).
func TestPauseObeyed(t *testing.T) {
	e := setupCoordination(t)
	w := e.worker
	report := func(at any) reply {
		t.Helper()
		return e.call(t, w.token, PauseObeyedPath, "", map[string]any{"paused_at": at})
	}
	obeyed := func() time.Time {
		t.Helper()
		return e.teamState(t)[w.agent.ID].PauseObeyedAt
	}
	pause := func(path string, agent string) opapi.Pause {
		t.Helper()
		var res opapi.PauseResult
		if got := e.adminCall(t, http.MethodPost, path, e.opToken, nil,
			opapi.PauseRequest{TeamID: e.team.ID, AgentID: agent}, &res); got.status != http.StatusOK {
			t.Fatalf("%s: %d %s", path, got.status, got.raw)
		}
		if res.Paused == nil {
			return opapi.Pause{}
		}
		return *res.Paused
	}
	// after waits until the wall clock has passed t, so the next pause has
	// another instant: a clock may tick in steps of milliseconds.
	after := func(t time.Time) {
		for !time.Now().After(t) {
			time.Sleep(time.Millisecond)
		}
	}
	ok := func(r reply) {
		t.Helper()
		if r.status != http.StatusOK || strings.TrimSpace(r.raw) != "{}" {
			t.Fatalf("the report: %d %s", r.status, r.raw)
		}
	}

	// No pause in force: answered ok, recorded nowhere.
	ok(report(time.Now().UTC().Format(time.RFC3339Nano)))
	if at := obeyed(); !at.IsZero() {
		t.Fatalf("a report with no pause in force shows %v", at)
	}

	// Row 1: the member's pause, reported by its instant.
	p1 := pause(opapi.MemberPausePath, w.agent.ID)
	if at := obeyed(); !at.IsZero() {
		t.Fatalf("an obeyed pause before any report: %v", at)
	}
	before := time.Now()
	ok(report(p1.PausedAt.Add(time.Second).Format(time.RFC3339Nano)))
	if at := obeyed(); !at.IsZero() {
		t.Fatalf("a report of another instant shows %v", at)
	}
	// Row 19: the same instant in another spelling is the same pause.
	ok(report(p1.PausedAt.In(time.FixedZone("x", 2*3600)).Format(time.RFC3339Nano)))
	first := obeyed()
	if first.IsZero() || first.Before(before) || first.Before(p1.PausedAt) {
		t.Fatalf("the obeyed pause: %v (pause at %v)", first, p1.PausedAt)
	}
	// A later report of the same pause keeps the first receipt.
	ok(report(p1.PausedAt.Format(time.RFC3339Nano)))
	if at := obeyed(); !at.Equal(first) {
		t.Fatalf("a repeated report moved the time: %v, then %v", first, at)
	}

	// Row 9: a resume ends it with no clearing call.
	pause(opapi.MemberResumePath, w.agent.ID)
	if at := obeyed(); !at.IsZero() {
		t.Fatalf("after the resume: %v", at)
	}
	// Row 10: a late report of the lifted pause, then a new pause: no trace.
	ok(report(p1.PausedAt.Format(time.RFC3339Nano)))
	if at := obeyed(); !at.IsZero() {
		t.Fatalf("a late report after the resume: %v", at)
	}
	after(p1.PausedAt)
	p2 := pause(opapi.MemberPausePath, w.agent.ID)
	if p2.PausedAt.Equal(p1.PausedAt) {
		t.Fatalf("the two pauses share an instant: %v", p2.PausedAt)
	}
	if at := obeyed(); !at.IsZero() {
		t.Fatalf("the new pause shows the old pause's report: %v", at)
	}
	// Row 12: a late report of the old pause under the new one: no trace.
	ok(report(p1.PausedAt.Format(time.RFC3339Nano)))
	if at := obeyed(); !at.IsZero() {
		t.Fatalf("an old pause's report under the new pause: %v", at)
	}
	ok(report(p2.PausedAt.Format(time.RFC3339Nano)))
	if at := obeyed(); at.IsZero() {
		t.Fatal("the new pause's report is not shown")
	}

	// Row 16: a team pause over the member's: the team's is in force.
	after(p2.PausedAt)
	p3 := pause(opapi.TeamPausePath, "")
	if at := obeyed(); !at.IsZero() {
		t.Fatalf("the member's pause's report under the team's pause: %v", at)
	}
	ok(report(p3.PausedAt.Format(time.RFC3339Nano)))
	if at := obeyed(); at.IsZero() {
		t.Fatal("the team pause's report is not shown")
	}
	// Another member is not reached by this one's report.
	if at := e.teamState(t)[e.lead.agent.ID].PauseObeyedAt; !at.IsZero() {
		t.Fatalf("the coordinator shows the worker's report: %v", at)
	}

	// Row 13: a restart forgets the report until the next one.
	e.srv.live.mu.Lock()
	e.srv.live.obeyed = nil
	e.srv.live.mu.Unlock()
	if at := obeyed(); !at.IsZero() {
		t.Fatalf("after a restart: %v", at)
	}
	ok(report(p3.PausedAt.Format(time.RFC3339Nano)))
	if at := obeyed(); at.IsZero() {
		t.Fatal("the report after a restart is not shown")
	}

	// The body: one field, an RFC 3339 time, at most 1 KiB, the session
	// token.
	for name, body := range map[string]any{
		"no field":      map[string]any{},
		"a null":        map[string]any{"paused_at": nil},
		"not a time":    map[string]any{"paused_at": "yesterday"},
		"a zero time":   map[string]any{"paused_at": time.Time{}},
		"another field": map[string]any{"paused_at": p3.PausedAt, "at": time.Now()},
		"too long":      map[string]any{"paused_at": p3.PausedAt.Format(time.RFC3339Nano) + strings.Repeat(" ", 2<<10)},
	} {
		if got := e.call(t, w.token, PauseObeyedPath, "", body); got.status != http.StatusBadRequest ||
			!strings.Contains(got.raw, "invalid_request") {
			t.Fatalf("%s: %d %s", name, got.status, got.raw)
		}
	}
	if got := e.call(t, "", PauseObeyedPath, "", map[string]any{"paused_at": p3.PausedAt}); got.status != http.StatusUnauthorized {
		t.Fatalf("without a token: %d %s", got.status, got.raw)
	}

	// Row 17: the member reported, then left. Its session is closed, so the
	// report is not shown, though the pause in force is the same.
	if at := obeyed(); at.IsZero() {
		t.Fatal("the report before the leave is not shown")
	}
	if got := e.call(t, w.token, LeavePath, "leave-after-report", map[string]any{}); got.status != http.StatusOK {
		t.Fatalf("leave: %d %s", got.status, got.raw)
	}
	m := e.teamState(t)[w.agent.ID]
	if m.Session != nil || !m.PauseObeyedAt.IsZero() {
		t.Fatalf("after the leave: session %+v, pause obeyed at %v", m.Session, m.PauseObeyedAt)
	}
}

// The launcher's side of the contract against this aicrewd: the same
// route, the pause's paused_at as the launcher decodes the real pending
// reply, and the body the launcher sends recorded as the pause obeyed.
func TestPauseObeyedLauncherContract(t *testing.T) {
	if agent.PauseObeyedPath != PauseObeyedPath {
		t.Fatalf("the launcher posts to %s, aicrewd serves %s", agent.PauseObeyedPath, PauseObeyedPath)
	}
	e := setupCoordination(t)
	var res opapi.PauseResult
	if got := e.adminCall(t, http.MethodPost, opapi.MemberPausePath, e.opToken, nil,
		opapi.PauseRequest{TeamID: e.team.ID, AgentID: e.worker.agent.ID}, &res); got.status != http.StatusOK || res.Paused == nil {
		t.Fatalf("pause: %d %s", got.status, got.raw)
	}
	var pending struct {
		Paused *agent.PauseNote `json:"paused"`
	}
	got := e.get(t, e.worker.token, InboxPendingPath)
	if err := json.Unmarshal([]byte(got.raw), &pending); err != nil || pending.Paused == nil ||
		!pending.Paused.PausedAt.Equal(res.Paused.PausedAt) {
		t.Fatalf("the launcher's reading of %s: %+v %v", got.raw, pending.Paused, err)
	}
	body := struct {
		PausedAt time.Time `json:"paused_at"`
	}{pending.Paused.PausedAt}
	if r := e.call(t, e.worker.token, agent.PauseObeyedPath, "", body); r.status != http.StatusOK {
		t.Fatalf("the launcher's report: %d %s", r.status, r.raw)
	}
	if at := e.teamState(t)[e.worker.agent.ID].PauseObeyedAt; at.IsZero() {
		t.Fatal("the launcher's report is not shown")
	}
}
