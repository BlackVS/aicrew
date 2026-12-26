package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

// memberStops are the actors of the agent's member.changed events that say
// stopped, and how many of its events of another change carry an actor.
func memberStops(t *testing.T, s *Store, agentID string) (actors []string, others int) {
	t.Helper()
	rows, err := s.db.Query(`SELECT json_extract(payload, '$.change'), COALESCE(json_extract(payload, '$.actor'), '')
		FROM events WHERE kind = 'member.changed' AND subject = ? ORDER BY rowid`, "member:"+agentID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var change, actor string
		if err := rows.Scan(&change, &actor); err != nil {
			t.Fatal(err)
		}
		if change == string(SessionStopped) {
			actors = append(actors, actor)
		} else if actor != "" {
			others++
		}
	}
	return actors, others
}

func stopAudits(t *testing.T, s *Store) (n int) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM audit WHERE operation = ?`, opStopSession).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Whom and what the operator's end of a member's session reaches: the named
// session of the named present member, and no other. Only an end that
// happened leaves an event, with its actor, and an audit row.
func TestStopMemberSession(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	e := newExecTeam(t, s)
	op, b := operator(t), e.builder
	refused := func(name string, want error, c Caller, team, agent, session string) {
		t.Helper()
		if _, stopped, err := s.StopMemberSession(ctx, c, "refused "+name, team, agent, session); !errors.Is(err, want) || stopped {
			t.Fatalf("%s: stopped %v, %v; want %v", name, stopped, err, want)
		}
	}
	refused("the member itself", ErrForbidden, b.caller, e.tm.ID, b.agent.ID, b.sess.ID)
	refused("an unknown session", ErrNotFound, op, e.tm.ID, b.agent.ID, "nope")
	refused("another member's session", ErrNotFound, op, e.tm.ID, b.agent.ID, e.lead.sess.ID)
	refused("another team", ErrNotFound, op, "nope", b.agent.ID, b.sess.ID)
	other, err := s.CreateTeam(ctx, op, "other", NewTeam{Name: "other"})
	if err == nil {
		_, err = s.AddMember(ctx, op, "other member", other.ID, b.agent.ID, RoleWorker)
	}
	if err != nil {
		t.Fatal(err)
	}
	refused("the agent's session of another team", ErrNotFound, op, other.ID, b.agent.ID, b.sess.ID)
	refused("an unknown agent", ErrNotFound, op, e.tm.ID, "nope", b.sess.ID)
	for _, id := range []string{b.sess.ID, e.lead.sess.ID} {
		if sess, err := s.GetSession(ctx, id); err != nil || sess.State != SessionActive {
			t.Fatalf("a refused call ended a session: %+v, %v", sess, err)
		}
	}
	if n := stopAudits(t, s); n != 0 {
		t.Fatalf("%d audit rows after refusals", n)
	}

	got, stopped, err := s.StopMemberSession(ctx, op, "stop", e.tm.ID, b.agent.ID, b.sess.ID)
	if err != nil || !stopped || got.State != SessionStopped || got.Generation != b.sess.Generation+1 {
		t.Fatalf("the end: %+v %v %v", got, stopped, err)
	}
	// A repeat changes nothing and is no refusal.
	if _, stopped, err := s.StopMemberSession(ctx, op, "again", e.tm.ID, b.agent.ID, b.sess.ID); err != nil || stopped {
		t.Fatalf("a repeat: %v %v", stopped, err)
	}
	// Once the member entered anew, the old session's name ends nothing.
	fresh, err := s.StartSession(ctx, b.caller, "restart", e.tm.ID)
	if err != nil {
		t.Fatal(err)
	}
	refused("the old session beside a new one", ErrRevisionConflict, op, e.tm.ID, b.agent.ID, b.sess.ID)
	if sess, err := s.GetSession(ctx, fresh.ID); err != nil || sess.State != SessionActive {
		t.Fatalf("the new session: %+v, %v", sess, err)
	}
	actors, others := memberStops(t, s, b.agent.ID)
	if strings.Join(actors, ",") != op.String() || others != 0 {
		t.Fatalf("stopped by %q; %d other events have an actor", actors, others)
	}
	if n := stopAudits(t, s); n != 1 {
		t.Fatalf("%d audit rows, want 1", n)
	}

	// A removed member has no session to end.
	m, err := getMembership(ctx, s.rdb, e.tm.ID, b.agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveMember(ctx, op, "remove", e.tm.ID, b.agent.ID, m.Revision, ""); err != nil {
		t.Fatal(err)
	}
	refused("a removed member", ErrNotFound, op, e.tm.ID, b.agent.ID, fresh.ID)
	if actors, others := memberStops(t, s, b.agent.ID); len(actors) != 1 || others != 0 {
		t.Fatalf("after the removal: stopped by %q; %d other events have an actor", actors, others)
	}
}

// Of calls at once for one session, exactly one ends it, with one event.
func TestStopMemberSessionAtOnce(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	e := newExecTeam(t, s)
	op := operator(t)
	const calls = 8
	var wg sync.WaitGroup
	ended, errs := make([]bool, calls), make([]error, calls)
	begin := make(chan struct{})
	for i := range calls {
		wg.Go(func() {
			<-begin
			_, ended[i], errs[i] = s.StopMemberSession(ctx, op, "stop-"+string(rune('a'+i)), e.tm.ID, e.builder.agent.ID, e.builder.sess.ID)
		})
	}
	close(begin)
	wg.Wait()
	n := 0
	for i := range calls {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if ended[i] {
			n++
		}
	}
	if actors, _ := memberStops(t, s, e.builder.agent.ID); n != 1 || len(actors) != 1 || stopAudits(t, s) != 1 {
		t.Fatalf("%d calls ended the session, %d events", n, len(actors))
	}
}

// A running attempt stays with its worker when the operator ends the
// worker's session: the old session can no longer act on it, and the
// worker's next session carries it to a submitted result.
func TestRunningAttemptOutlivesAStoppedSession(t *testing.T) {
	ctx := context.Background()
	e, a := running(t)
	if _, stopped, err := e.s.StopMemberSession(ctx, operator(t), "stop", e.tm.ID, e.builder.agent.ID, e.builder.sess.ID); err != nil || !stopped {
		t.Fatalf("stop: %v %v", stopped, err)
	}
	if got, err := e.s.GetAttempt(ctx, a.ID); err != nil || got.State != AttemptRunning || got.Phase != PhaseWorking || !busy(t, e.s, e.builder.agent.ID) {
		t.Fatalf("the attempt after the stop: %+v, %v", got, err)
	}
	if _, err := e.s.UpdateWork(ctx, e.builder.caller, e.port, "old", a.ID, WorkUpdate{SessionID: e.builder.sess.ID, Generation: e.builder.sess.Generation,
		Intent: IntentSubmit, Detail: "https://example.invalid/pull/1"}); !errors.Is(err, ErrContextStale) {
		t.Fatalf("a submit from the ended session: %v", err)
	}
	sess, err := e.s.StartSession(ctx, e.builder.caller, "restart", e.tm.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.builder.sess = sess
	if got := e.mustWork(t, "new", a, IntentSubmit, "https://example.invalid/pull/1"); got.ID != a.ID || got.State != AttemptRunning || got.Phase != PhaseSubmitted {
		t.Fatalf("the submit from the new session: %+v", got)
	}
}
