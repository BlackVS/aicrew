package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// These tests are the table of CREW-CONTRACT.md, "A session that no launcher
// renewed": a confirmed session is replaced by a new entry of its agent once
// the last of its tokens has ended.

// held enters and uses the token, as a launcher at work.
func (e *entries) held() (SessionEntry, EntrySecrets) {
	e.Helper()
	entry, sec := e.mustSend(e.request())
	if err := e.use(sec); err != nil {
		e.Fatal(err)
	}
	return entry, sec
}

func (e *entries) resume(id string) (SessionEntry, EntrySecrets, error) {
	e.Helper()
	r := e.request()
	return e.s.ResumeSessionWithProof(context.Background(), e.p.v, r.key, r.ch.ID, r.receipt, id, testService)
}

// oneActive checks that the member has one active session, and that it is id.
func (e *entries) oneActive(id string) {
	e.Helper()
	var n int
	var active string
	if err := e.s.db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(id), '') FROM sessions WHERE agent_id = ? AND state = 'active'`,
		e.agent.ID).Scan(&n, &active); err != nil || n != 1 || active != id {
		e.Fatalf("%d active sessions, %s, %v; want %s alone", n, active, err, id)
	}
}

// keptOut sends a new entry that must be refused before aimem is asked, with
// nothing changed and its challenge still pending.
func (e *entries) keptOut(what string) {
	e.Helper()
	r := e.request()
	calls, before := e.p.v.calls, e.left()
	if _, _, err := e.send(r); !errors.Is(err, ErrSessionActive) {
		e.Fatalf("%s: a new entry: %v, want ErrSessionActive", what, err)
	}
	e.unchanged(what, before)
	e.pending(r.ch)
	if e.p.v.calls != calls {
		e.Fatalf("%s: aimem was asked about it", what)
	}
}

// replaces sends a new entry that must end old and make a session of its own.
func (e *entries) replaces(what, old string) (SessionEntry, EntrySecrets) {
	e.Helper()
	entry, sec, err := e.send(e.request())
	if err != nil || entry.Replaced != old || entry.Session.ID == old || entry.Session.Confirmed {
		e.Fatalf("%s: a new entry: %+v, %v; want it to replace %s", what, entry, err, old)
	}
	if got := e.session(old); got.State != SessionEnded {
		e.Fatalf("%s: the replaced session: %+v", what, got)
	}
	e.oneActive(entry.Session.ID)
	l := e.left()
	if end, start := old+" ended session:"+entry.Session.ID, entry.Session.ID+" started "; len(l.Events) < 2 ||
		l.Events[len(l.Events)-2] != end || l.Events[len(l.Events)-1] != start {
		e.Fatalf("%s: the events %q do not end with %q and %q", what, l.Events, end, start)
	}
	return entry, sec
}

// Row "confirmed, expired", a new entry, in every role; and the edges: until
// the end the token works and the entry is refused, from the end on the token
// does not and the entry replaces.
func TestEntryReplacesASessionNobodyRenewed(t *testing.T) {
	for _, role := range []Role{RoleWorker, RoleCoordinator, RoleIndependent} {
		for _, late := range []time.Duration{0, 1, time.Second, 365 * 24 * time.Hour} {
			t.Run(fmt.Sprintf("%s, %s after the end", role, late), func(t *testing.T) {
				e := newEntries(t, role)
				one, sec := e.held()
				end := one.Token.ExpiresAt
				for _, early := range []time.Duration{time.Second, 1} {
					*e.now = end.Add(-early)
					e.keptOut(fmt.Sprintf("%s before the end", early))
					if err := e.use(sec); err != nil {
						t.Fatalf("the token %s before its end: %v", early, err)
					}
				}
				*e.now = end.Add(late)
				if err := e.use(sec); !errors.Is(err, ErrTokenInvalid) {
					t.Fatalf("the token at its end: %v", err)
				}
				generation := e.coordinatorGeneration()
				_, fresh := e.replaces("after the end", one.Session.ID)
				moved := int64(0)
				if role == RoleCoordinator {
					moved = 2 // the end and the start
				}
				if got := e.coordinatorGeneration() - generation; got != moved {
					t.Fatalf("the coordinator generation moved by %d, want %d", got, moved)
				}
				if handleActive(t, e.s, sec.Handle) {
					t.Fatal("the replaced session's handle is active")
				}
				if err := e.use(fresh); err != nil {
					t.Fatal(err)
				}
				e.keptOut("beside the new session")
			})
		}
	}
}

// Row "confirmed, expired", the other requests: a repeat of its entry is too
// late, its launcher's resume renews it after any time, and nothing ends it
// by time alone.
func TestAnExpiredSessionStaysUntilANewEntry(t *testing.T) {
	e := newEntries(t, RoleWorker)
	r := e.request()
	one, sec := e.mustSend(r)
	if err := e.use(sec); err != nil {
		t.Fatal(err)
	}
	*e.now = one.Token.ExpiresAt.Add(30 * 24 * time.Hour)
	before := e.left()
	if _, _, err := e.send(r); !errors.Is(err, ErrChallengeInvalid) {
		t.Fatalf("a repeat of its entry: %v", err)
	}
	e.unchanged("the late repeat", before)
	e.oneActive(one.Session.ID)
	again, fresh, err := e.resume(one.Session.ID)
	if err != nil || again.Session.ID != one.Session.ID || !e.session(one.Session.ID).Confirmed {
		t.Fatalf("its launcher's resume: %+v, %v", again, err)
	}
	if err := e.use(fresh); err != nil {
		t.Fatal(err)
	}
	e.keptOut("after the resume")
}

// A session nothing confirmed stays replaceable, its token valid or not, and
// its launcher's resume after the end keeps it unconfirmed.
func TestAnUnconfirmedSessionPastItsEnd(t *testing.T) {
	e := newEntries(t, RoleWorker)
	one, _ := e.mustSend(e.request())
	*e.now = one.Token.ExpiresAt.Add(time.Hour)
	if _, _, err := e.resume(one.Session.ID); err != nil || e.session(one.Session.ID).Confirmed {
		t.Fatalf("a resume after the end: %v, %+v", err, e.session(one.Session.ID))
	}
	two, _ := e.replaces("after the resume", one.Session.ID)
	*e.now = e.now.Add(TokenLifetime)
	e.replaces("after the next end", two.Session.ID)
}

// Beside the row: past the end, an entry whose proof fails replaces nothing.
func TestAFailedProofAfterTheEndReplacesNothing(t *testing.T) {
	e := newEntries(t, RoleWorker)
	one, _ := e.held()
	*e.now = one.Token.ExpiresAt
	for name, prepare := range map[string]func(r *entryOf) error{
		"aimem away": func(*entryOf) error { e.p.v.fail = errAimemUnavailable; return errAimemUnavailable },
		"another user": func(r *entryOf) error {
			e.p.v.fail = nil
			r.receipt = e.p.v.receipt("receipt-other", "hub-test", "user-other", "token-other")
			return ErrIdentityMismatch
		},
	} {
		r := e.request()
		want := prepare(&r)
		before := e.left()
		if _, _, err := e.send(r); !errors.Is(err, want) {
			t.Fatalf("%s: %v, want %v", name, err, want)
		}
		e.unchanged(name, before)
		e.pending(r.ch)
		e.oneActive(one.Session.ID)
	}
	e.p.v.fail = nil
	e.replaces("with a good proof", one.Session.ID)
}

// Another agent that enters as coordinator is kept out as before, whatever
// the age of the coordinator's token.
func TestAnExpiredCoordinatorKeepsAnotherAgentOut(t *testing.T) {
	e := newEntries(t, RoleCoordinator)
	one, _ := e.held()
	*e.now = one.Token.ExpiresAt.Add(time.Hour)
	other := *e
	other.agent, _ = member(t, e.s, e.tm.ID, "second", RoleCoordinator)
	r := other.request()
	before := e.left()
	if _, _, err := other.send(r); !errors.Is(err, ErrCoordinatorActive) {
		t.Fatalf("another coordinator: %v", err)
	}
	e.unchanged("the other coordinator", before)
	other.pending(r.ch)
	e.oneActive(one.Session.ID)
}

// A renewal moves the end: the entry is refused past the first token's end,
// up to the renewed one's.
func TestARenewalMovesTheEnd(t *testing.T) {
	e := newEntries(t, RoleWorker)
	one, _ := e.held()
	*e.now = one.Token.ExpiresAt.Add(-10 * time.Minute)
	two, _, err := e.resume(one.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	*e.now = one.Token.ExpiresAt
	e.keptOut("at the first token's end")
	*e.now = two.Token.ExpiresAt.Add(-1)
	e.keptOut("just before the renewed token's end")
	*e.now = two.Token.ExpiresAt
	e.replaces("at the renewed token's end", one.Session.ID)
}

// A repeat of the entry gives a new token with the first one's end, so it
// moves nothing.
func TestARepeatDoesNotMoveTheEnd(t *testing.T) {
	e := newEntries(t, RoleWorker)
	r := e.request()
	one, _ := e.mustSend(r)
	*e.now = e.now.Add(4 * time.Minute)
	_, sec := e.mustSend(r)
	if err := e.use(sec); err != nil {
		t.Fatal(err)
	}
	*e.now = one.Token.ExpiresAt.Add(-1)
	e.keptOut("before the first end")
	*e.now = one.Token.ExpiresAt
	e.replaces("at the first end", one.Session.ID)
}

// Of a living launcher and a new entry after the end, the first one that
// commits wins, and the other is told.
func TestRenewalAndEntryAfterTheEnd(t *testing.T) {
	t.Run("the renewal first", func(t *testing.T) {
		e := newEntries(t, RoleWorker)
		one, _ := e.held()
		*e.now = one.Token.ExpiresAt.Add(time.Minute)
		if _, _, err := e.resume(one.Session.ID); err != nil {
			t.Fatal(err)
		}
		e.keptOut("after the renewal")
		e.oneActive(one.Session.ID)
	})
	t.Run("the entry first", func(t *testing.T) {
		e := newEntries(t, RoleWorker)
		one, sec := e.held()
		*e.now = one.Token.ExpiresAt.Add(time.Minute)
		two, _ := e.replaces("the entry", one.Session.ID)
		r := e.request()
		before := e.left()
		if err := e.use(sec); !errors.Is(err, ErrTokenInvalid) {
			t.Fatalf("the old launcher's token: %v", err)
		}
		if _, _, err := e.s.ResumeSessionWithProof(context.Background(), e.p.v, r.key, r.ch.ID, r.receipt, one.Session.ID,
			testService); !errors.Is(err, ErrContextStale) {
			t.Fatalf("the old launcher's resume: %v", err)
		}
		e.unchanged("the old launcher", before)
		e.oneActive(two.Session.ID)
	})
}

// The check before the proof found the token at its end, and the launcher
// renewed while the proof was redeemed: the entry's transaction reads the end
// again and refuses. The proof is used up at the hub; the challenge is not,
// and there is no audit row, receipt or event. An entry that also rotates the
// agent's credential, which makes the renewed token invalid in the same
// transaction, is refused all the same, and its rotation is undone.
func TestRenewedWhileTheProofIsRedeemed(t *testing.T) {
	for _, token := range []string{"", "token-new"} {
		t.Run("credential "+token, func(t *testing.T) {
			e := newEntries(t, RoleWorker)
			one, _ := e.held()
			*e.now = one.Token.ExpiresAt
			r := e.request()
			if token != "" {
				r.ch, r.receipt = e.p.proof(e.agent.ID, token)
			}
			var renewed EntrySecrets
			var before left
			calls := 0
			e.p.v.onRedeem = func() {
				e.p.v.onRedeem = nil
				var err error
				if _, renewed, err = e.resume(one.Session.ID); err != nil {
					t.Error(err)
				}
				calls, before = e.p.v.calls, e.left()
			}
			if _, _, err := e.send(r); !errors.Is(err, ErrSessionActive) {
				t.Fatalf("the entry: %v", err)
			}
			if e.p.v.calls != calls+1 {
				t.Fatalf("the entry's proof was redeemed %d times", e.p.v.calls-calls)
			}
			e.unchanged("the refused entry", before)
			e.pending(r.ch)
			e.oneActive(one.Session.ID)
			if err := e.use(renewed); err != nil {
				t.Fatalf("the renewed token afterwards: %v", err)
			}
		})
	}
}

// A renewal that races an entry after the end has one of two ends.
func TestRenewalRacesAnEntry(t *testing.T) {
	for i := range 20 {
		e := newEntries(t, RoleWorker)
		one, _ := e.held()
		*e.now = one.Token.ExpiresAt
		mine, other := e.request(), e.request()
		renewed := make(chan error, 1)
		go func() {
			_, _, err := e.s.ResumeSessionWithProof(context.Background(), e.p.v, mine.key, mine.ch.ID, mine.receipt, one.Session.ID, testService)
			renewed <- err
		}()
		two, _, err := e.send(other)
		rerr := <-renewed
		switch {
		case rerr == nil && errors.Is(err, ErrSessionActive):
			e.oneActive(one.Session.ID)
		case errors.Is(rerr, ErrContextStale) && err == nil && two.Replaced == one.Session.ID:
			e.oneActive(two.Session.ID)
		default:
			t.Fatalf("round %d: the renewal says %v, the entry %v", i, rerr, err)
		}
	}
}

// A changed credential makes the session's tokens invalid at once, but its
// launcher is at work: until the old end no entry replaces the session.
func TestARotationDoesNotEndTheWait(t *testing.T) {
	ctx := context.Background()
	for name, rotate := range map[string]func(e *entries) (rotated bool, err error){
		"by a proof": func(e *entries) (bool, error) {
			ch, receipt := e.p.proof(e.agent.ID, "token-new")
			res, err := e.s.CompleteAgentProof(ctx, Caller{}, e.p.v, "reproof", ch.ID, receipt)
			return res.Rotated, err
		},
		"by an invitation": func(e *entries) (bool, error) {
			sc, err := newInvitationScope("inv", PurposeJoin, e.tm.ID, RoleWorker, "hub-test", "", "", "builder")
			if err != nil {
				return false, err
			}
			ch, err := e.s.issueForTest(ctx, "issue", sc)
			if err != nil {
				return false, err
			}
			res, err := e.s.redeemForTest(ctx, "redeem", sc, e.p.v, ch.ID, e.p.v.receipt("rc", "hub-test", "user-"+e.agent.ID, "token-new"))
			return res.Rotated && res.AgentID == e.agent.ID, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEntries(t, RoleWorker)
			one, sec := e.held()
			if rotated, err := rotate(e); err != nil || !rotated {
				t.Fatalf("the rotation: %v, %v", rotated, err)
			}
			if err := e.use(sec); !errors.Is(err, ErrTokenInvalid) {
				t.Fatalf("the token after the rotation: %v", err)
			}
			enter := func() (SessionEntry, error) {
				ch, receipt := e.p.proof(e.agent.ID, "token-newer")
				entry, _, err := e.s.EnterSession(ctx, e.p.v, "enter-"+ch.ID, ch.ID, receipt, e.tm.ID, testService)
				return entry, err
			}
			*e.now = one.Token.ExpiresAt.Add(-1)
			if _, err := enter(); !errors.Is(err, ErrSessionActive) {
				t.Fatalf("an entry before the old end: %v", err)
			}
			*e.now = one.Token.ExpiresAt
			if two, err := enter(); err != nil || !two.Rotated || two.Replaced != one.Session.ID {
				t.Fatalf("a rotating entry at the old end: %+v, %v", two, err)
			}
		})
	}
}

// What aicrewd recorded decides: no token, or an end it cannot read, shows
// nothing about the launcher, and of two ends the later one counts.
func TestTheRecordedEndsDecide(t *testing.T) {
	for name, c := range map[string]struct {
		stmt     string
		replaced bool
	}{
		"as recorded":            {`SELECT 1`, true},
		"no token":               {`DELETE FROM session_tokens`, false},
		"an empty end":           {`UPDATE session_tokens SET expires_at = ''`, false},
		"an end of another form": {`UPDATE session_tokens SET expires_at = '2001-01-01 00:00:00'`, false},
		"a second, earlier end": {`INSERT INTO session_tokens SELECT 'other', session_id, generation, issued_at, '2001-01-01T00:00:00.000000000Z'
			FROM session_tokens`, true},
		"a second, later end": {`INSERT INTO session_tokens SELECT 'other', session_id, generation, issued_at, '2999-01-01T00:00:00.000000000Z'
			FROM session_tokens`, false},
		"a later end of another generation": {`INSERT INTO session_tokens SELECT 'other', session_id, generation + 1, issued_at, '2999-01-01T00:00:00.000000000Z'
			FROM session_tokens`, false},
		"a second end that cannot be read": {`INSERT INTO session_tokens SELECT 'other', session_id, generation, issued_at, 'soon'
			FROM session_tokens`, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEntries(t, RoleWorker)
			one, _ := e.held()
			*e.now = one.Token.ExpiresAt
			if _, err := e.s.db.Exec(c.stmt); err != nil {
				t.Fatal(err)
			}
			if c.replaced {
				e.replaces(name, one.Session.ID)
			} else {
				e.keptOut(name)
			}
		})
	}
}

// While the recorded ends cannot be read at all, the entry fails with that
// error, and nothing changes: neither refused as beside a member at work, nor
// let in.
func TestTheEndsCannotBeRead(t *testing.T) {
	e := newEntries(t, RoleWorker)
	one, _ := e.held()
	*e.now = one.Token.ExpiresAt
	r := e.request()
	before := e.left()
	rename := func(from, to string) {
		t.Helper()
		if _, err := e.s.db.Exec(`ALTER TABLE ` + from + ` RENAME TO ` + to); err != nil {
			t.Fatal(err)
		}
	}
	rename("session_tokens", "away")
	if _, _, err := e.send(r); err == nil || errors.Is(err, ErrSessionActive) {
		t.Fatalf("the entry: %v", err)
	}
	e.unchanged("the failed entry", before)
	e.pending(r.ch)
	rename("away", "session_tokens")
	if entry, _ := e.mustSend(r); entry.Replaced != one.Session.ID {
		t.Fatalf("the same entry afterwards: %+v", entry)
	}
}

// aicrewd's clock is the only one: moved forward past the end it lets the
// entry in, moved back it keeps it out for longer.
func TestAicrewdsClockDecides(t *testing.T) {
	e := newEntries(t, RoleWorker)
	one, _ := e.held()
	start := *e.now
	*e.now = start.Add(-3 * time.Hour)
	e.keptOut("the clock moved back")
	*e.now = start.Add(-3 * time.Hour).Add(TokenLifetime)
	e.keptOut("8 hours after the clock moved back")
	*e.now = start.Add(24 * time.Hour)
	e.replaces("the clock moved forward", one.Session.ID)
}

// A start of aicrewd changes nothing: the ends are in the store.
func TestTheEndSurvivesARestart(t *testing.T) {
	s, path := openTemp(t)
	now := clock(s)
	tm := mustTeam(t, s, "t1", "crew")
	a, _ := member(t, s, tm.ID, "builder", RoleWorker)
	e := &entries{T: t, s: s, p: newProver(t, s), now: now, tm: tm, agent: a}
	one, _ := e.held()
	at := *e.now
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	e.s, e.p.s, e.now = again, again, clock(again)
	*e.now = at.Add(TokenLifetime - 1)
	e.keptOut("after the restart, before the end")
	*e.now = one.Token.ExpiresAt
	e.replaces("after the restart, at the end", one.Session.ID)
}

// Two new entries after the end, one after the other: the second replaces the
// first one's session while nothing confirmed it, as at any time.
func TestTwoEntriesAfterTheEnd(t *testing.T) {
	e := newEntries(t, RoleWorker)
	one, _ := e.held()
	*e.now = one.Token.ExpiresAt
	two, lost := e.replaces("the first entry", one.Session.ID)
	three, sec := e.replaces("the second entry", two.Session.ID)
	if err := e.use(lost); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("the first entry's token: %v", err)
	}
	if err := e.use(sec); err != nil {
		t.Fatal(err)
	}
	e.keptOut("a third entry")
	e.oneActive(three.Session.ID)
}

// The rule holds for the session that replaced one, when its end comes.
func TestAReplacingSessionIsReplacedInItsTurn(t *testing.T) {
	e := newEntries(t, RoleWorker)
	last, _ := e.held()
	for range 3 {
		*e.now = last.Token.ExpiresAt.Add(-1)
		e.keptOut("before its end")
		*e.now = last.Token.ExpiresAt
		next, sec := e.replaces("at its end", last.Session.ID)
		if err := e.use(sec); err != nil {
			t.Fatal(err)
		}
		last = next
	}
}

// The membership is asked before the session, in both places, and a pause in
// neither: an agent whose session nobody renewed gets the answer of one with
// no session at all.
func TestRemovedOrPausedAfterTheEnd(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		change func(e *entries) error
		want   error
	}{
		"removed": {func(e *entries) error {
			ms, err := getMembership(ctx, e.s.rdb, e.tm.ID, e.agent.ID)
			if err != nil {
				return err
			}
			return e.s.RemoveMember(ctx, operator(e.T), "remove", e.tm.ID, e.agent.ID, ms.Revision, "")
		}, ErrForbidden},
		"the team paused": {func(e *entries) error {
			_, err := e.s.SetPause(ctx, operator(e.T), "pause", e.tm.ID, "", true, "")
			return err
		}, nil},
		"the member paused": {func(e *entries) error {
			_, err := e.s.SetPause(ctx, operator(e.T), "pause", e.tm.ID, e.agent.ID, true, "")
			return err
		}, nil},
	} {
		for _, held := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, with a session %v", name, held), func(t *testing.T) {
				e := newEntries(t, RoleWorker)
				old := ""
				if held {
					one, _ := e.held()
					old = one.Session.ID
				}
				*e.now = e.now.Add(TokenLifetime)
				if err := c.change(e); err != nil {
					t.Fatal(err)
				}
				r := e.request()
				before := e.left()
				entry, _, err := e.send(r)
				if !errors.Is(err, c.want) {
					t.Fatalf("a new entry: %v, want %v", err, c.want)
				}
				if c.want != nil {
					e.unchanged("the refused entry", before)
					e.pending(r.ch)
					return
				}
				if entry.Replaced != old {
					t.Fatalf("the entry replaced %q, want %q", entry.Replaced, old)
				}
				p, err := e.s.PauseFor(ctx, e.tm.ID, e.agent.ID)
				if err != nil || p == nil {
					t.Fatalf("the pause after the entry: %v, %v", p, err)
				}
			})
		}
	}
}

// ended gives a session made without a token one that ended at once, so that
// the member's next start replaces it.
func ended(t *testing.T, s *Store, sess Session) {
	t.Helper()
	confirmStarted(t, s, sess)
	at := formatTime(s.now().Add(-time.Second))
	if _, err := s.db.Exec(`INSERT INTO session_tokens (digest, session_id, generation, issued_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
		"ended-"+sess.ID, sess.ID, sess.Generation, at, at); err != nil {
		t.Fatal(err)
	}
}

// succeed replaces m's session, which nobody renewed, and gives m the new one.
func succeed(t *testing.T, s *Store, teamID string, m *crewMember) {
	t.Helper()
	old := m.sess
	ended(t, s, old)
	next, err := s.StartSession(context.Background(), m.caller, "next-"+old.ID, teamID)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetSession(context.Background(), old.ID); err != nil || got.State != SessionEnded {
		t.Fatalf("the session nobody renewed: %+v, %v", got, err)
	}
	m.sess = confirmStarted(t, s, next)
}

// What the replaced session leaves: the worker's running attempt stays with
// the agent, and its next session works on it.
func TestUnrenewedSessionLeavesTheWork(t *testing.T) {
	e, a := running(t)
	succeed(t, e.s, e.tm.ID, &e.builder)
	mustState(t, e.s, a.ID, AttemptRunning)
	e.mustWork(t, "submit", a, IntentSubmit, "https://example.invalid/pull/1")
}

// An offer the worker had not accepted is stale, and the coordinator
// withdraws it.
func TestUnrenewedSessionMakesItsOfferStale(t *testing.T) {
	s, _ := openTemp(t)
	e := newExecTeam(t, s)
	offered := e.offer(t, "offer", "task-1")
	succeed(t, s, e.tm.ID, &e.builder)
	if _, err := s.AcceptOffer(context.Background(), e.builder.caller, e.port, "accept", offered.ID, e.acceptReq()); !errors.Is(err, ErrOfferStale) {
		t.Fatalf("the offer after the replacement: %v", err)
	}
	if _, err := e.release(t, "release", offered); err != nil {
		t.Fatalf("the coordinator withdraws it: %v", err)
	}
}

// A coordinator's replaced session leaves its running attempts, makes its
// open offers stale, and leaves a result it accepted to the member that holds
// the attempt: the coordinator's next session may not finalize it.
func TestUnrenewedCoordinatorLeavesAsAnyEnd(t *testing.T) {
	t.Run("an open offer", func(t *testing.T) {
		s, _ := openTemp(t)
		e := newExecTeam(t, s)
		offered := e.offer(t, "offer", "task-1")
		succeed(t, s, e.tm.ID, &e.lead)
		if _, err := s.AcceptOffer(context.Background(), e.builder.caller, e.port, "accept", offered.ID, e.acceptReq()); !errors.Is(err, ErrOfferStale) {
			t.Fatalf("the accept: %v", err)
		}
		if _, err := e.release(t, "release", offered); err != nil {
			t.Fatalf("the release: %v", err)
		}
	})
	t.Run("an accepted result", func(t *testing.T) {
		e, a := running(t)
		a = e.mustWork(t, "submit", a, IntentSubmit, "https://example.invalid/pull/1")
		if _, err := e.review(t, "accept-result", a, e.lead, 1, ReviewAccept); err != nil {
			t.Fatal(err)
		}
		succeed(t, e.s, e.tm.ID, &e.lead)
		mustState(t, e.s, a.ID, AttemptRunning)
		if _, err := e.finalize(t, "by-lead", a, e.lead, 1, devDelivery("1")); !errors.Is(err, ErrForbidden) {
			t.Fatalf("the next session's finalize: %v", err)
		}
		if got, err := e.finalize(t, "by-holder", a, e.builder, 1, devDelivery("1")); err != nil || got.State != AttemptClosed {
			t.Fatalf("the holder's finalize: %+v, %v", got, err)
		}
	})
}

// A claim an independent member's session began settles by what the hub says,
// whoever reports it: committed or not.
func TestUnrenewedSessionsClaimSettlesByTheHub(t *testing.T) {
	for _, committed := range []bool{true, false} {
		t.Run(fmt.Sprintf("committed %v", committed), func(t *testing.T) {
			ctx := context.Background()
			c := newClaimStopEnv(t)
			e := &entries{T: t, s: c.s, p: c.p, now: c.now, tm: Team{ID: c.teamID}, agent: c.indepAgent}
			old, err := activeSession(ctx, c.s.rdb, c.teamID, c.indep)
			if err != nil {
				t.Fatal(err)
			}
			*c.now = c.expires.Add(-time.Second)
			a, st, err := c.s.BeginClaimWithToken(ctx, "claim-1", c.indepTk, c.claimInput("task-1"))
			if err != nil {
				t.Fatal(err)
			}
			if committed {
				c.reader.commit(st.CoordinationProof, receiptFor(a, st, "res-1", "1", 4))
			}
			*c.now = c.expires
			_, sec := e.replaces("at the end", old.ID)
			if err := e.use(sec); err != nil {
				t.Fatal(err)
			}
			if active(t, c.s, st.CoordinationProof) {
				t.Fatal("the replaced session's claim still answers active")
			}
			*c.now = c.now.Add(NoneFinalAfter)
			a, set, err := c.s.ReconcileStep(ctx, c.reader, a.ID)
			want := AttemptClosed
			if committed {
				want = AttemptRunning
			}
			if err != nil || !set.Settled || a.State != want {
				t.Fatalf("the claim settled: %+v %+v %v, want %s", a, set, err, want)
			}
		})
	}
}

// The member's hub name belongs to its membership, not to a session.
func TestUnrenewedSessionLeavesTheHubName(t *testing.T) {
	ctx := context.Background()
	e := newEntries(t, RoleWorker)
	one, _ := e.held()
	if _, err := e.s.RecordTeamName(ctx, ReconcilerCaller(), e.tm.ID, e.agent.ID, "crew-builder"); err != nil {
		t.Fatal(err)
	}
	*e.now = one.Token.ExpiresAt
	_, sec := e.replaces("at the end", one.Session.ID)
	var name string
	if err := e.s.db.QueryRow(`SELECT name FROM team_names WHERE team_id = ? AND agent_id = ?`, e.tm.ID, e.agent.ID).Scan(&name); err != nil || name != "crew-builder" {
		t.Fatalf("the hub name: %q, %v", name, err)
	}
	if err := e.use(sec); err != nil {
		t.Fatal(err)
	}
}
