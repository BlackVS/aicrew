package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// confirmStarted marks a session made without a token (StartSession) as
// confirmed, as the first request with its token would.
func confirmStarted(t *testing.T, s *Store, sess Session) Session {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE sessions SET confirmed = 1 WHERE id = ?`, sess.ID); err != nil {
		t.Fatal(err)
	}
	sess.Confirmed = true
	return sess
}

// entries drives the entries of one member and reads what each one left.
type entries struct {
	*testing.T
	s     *Store
	p     *prover
	now   *time.Time
	tm    Team
	agent Agent
}

func newEntries(t *testing.T, role Role) *entries {
	s, _ := openTemp(t)
	now := clock(s)
	tm := mustTeam(t, s, "t1", "crew")
	a, _ := member(t, s, tm.ID, "builder", role)
	return &entries{T: t, s: s, p: newProver(t, s), now: now, tm: tm, agent: a}
}

// entryOf is one entry request: a repeat sends the same one again.
type entryOf struct {
	key     string
	ch      Challenge
	receipt Secret
}

func (e *entries) request() entryOf {
	e.Helper()
	ch, receipt := e.p.proof(e.agent.ID, "token-"+e.agent.ID)
	return entryOf{key: "enter-" + ch.ID, ch: ch, receipt: receipt}
}

func (e *entries) send(r entryOf) (SessionEntry, EntrySecrets, error) {
	return e.s.EnterSession(context.Background(), e.p.v, r.key, r.ch.ID, r.receipt, e.tm.ID, testService)
}

func (e *entries) mustSend(r entryOf) (SessionEntry, EntrySecrets) {
	e.Helper()
	entry, sec, err := e.send(r)
	if err != nil {
		e.Fatalf("entry: %v", err)
	}
	return entry, sec
}

func (e *entries) use(sec EntrySecrets) error {
	if err := e.s.ConfirmToken(context.Background(), sec.Token.Reveal()); err != nil {
		return err
	}
	_, err := e.s.AuthenticateSessionToken(context.Background(), sec.Token.Reveal())
	return err
}

func (e *entries) coordinatorGeneration() int64 {
	e.Helper()
	team, err := e.s.GetTeam(context.Background(), e.tm.ID)
	if err != nil {
		e.Fatal(err)
	}
	return team.CoordinatorGeneration
}

func (e *entries) session(id string) Session {
	e.Helper()
	sess, err := e.s.GetSession(context.Background(), id)
	if err != nil {
		e.Fatal(err)
	}
	return sess
}

// left is everything an entry may write: the sessions, the member's events
// with their actors, and the counts of audit rows and receipts.
type left struct {
	Sessions, Events []string
	Audit, Receipts  int
}

func (e *entries) left() (l left) {
	e.Helper()
	for q, into := range map[string]*[]string{
		`SELECT id || ' ' || state || ' ' || generation || ' ' || confirmed FROM sessions ORDER BY ordinal`: &l.Sessions,
		`SELECT json_extract(payload, '$.session_id') || ' ' || json_extract(payload, '$.change') || ' ' ||
			COALESCE(json_extract(payload, '$.actor'), '') FROM events WHERE kind = 'member.changed' ORDER BY rowid`: &l.Events,
	} {
		rows, err := e.s.db.Query(q)
		if err != nil {
			e.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				e.Fatal(err)
			}
			*into = append(*into, line)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			e.Fatal(err)
		}
	}
	l.Audit, l.Receipts = count(e.T, e.s, "audit"), count(e.T, e.s, "receipts")
	return l
}

// unchanged checks that a refused request wrote nothing.
func (e *entries) unchanged(what string, before left) {
	e.Helper()
	if after := e.left(); !reflect.DeepEqual(after, before) {
		e.Fatalf("%s changed the store:\n%+v\nwas\n%+v", what, after, before)
	}
}

func (e *entries) pending(ch Challenge) {
	e.Helper()
	var state string
	if err := e.s.db.QueryRow(`SELECT state FROM challenges WHERE id = ?`, ch.ID).Scan(&state); err != nil || state != "pending" {
		e.Fatalf("the refused entry's challenge is %s, %v", state, err)
	}
}

const challengeOver = 5*time.Minute + time.Second

// Table 1, row "none": the first entry makes a session that is not
// confirmed; the token of no session confirms nothing.
func TestEntryWithoutASession(t *testing.T) {
	e := newEntries(t, RoleWorker)
	entry, _ := e.mustSend(e.request())
	id := entry.Session.ID
	if entry.Session.Confirmed || entry.Replaced != "" {
		t.Fatalf("entry = %+v", entry)
	}
	l := e.left()
	if fmt.Sprint(l.Sessions, l.Events) != fmt.Sprintf("[%s active 1 0] [%s started ]", id, id) {
		t.Fatalf("left %+v", l)
	}
	for _, token := range []string{"", "no-such-token", tokenPrefix + "0123456789012345678901234567890123456789012"} {
		if err := e.s.ConfirmToken(context.Background(), token); err != nil {
			t.Fatalf("token %q: %v", token, err)
		}
	}
	e.unchanged("a token of no session", l)
}

// Table 1, row "not confirmed", same key: the same session with fresh
// secrets, still not confirmed; after the challenge, refused.
func TestRepeatOfAnUnconfirmedEntry(t *testing.T) {
	e := newEntries(t, RoleWorker)
	r := e.request()
	first, lost := e.mustSend(r)
	again, fresh := e.mustSend(r)
	if again.Session.ID != first.Session.ID || e.session(first.Session.ID).Confirmed {
		t.Fatalf("the repeat: %+v", again)
	}
	if err := e.use(lost); !errors.Is(err, ErrTokenInvalid) || e.session(first.Session.ID).Confirmed {
		t.Fatalf("the lost token: %v", err)
	}
	*e.now = e.now.Add(challengeOver)
	before := e.left()
	if _, _, err := e.send(r); !errors.Is(err, ErrChallengeInvalid) {
		t.Fatalf("a repeat after the challenge: %v", err)
	}
	e.unchanged("a late repeat", before)
	if err := e.use(fresh); err != nil || !e.session(first.Session.ID).Confirmed {
		t.Fatalf("the fresh token: %v", err)
	}
}

// Table 1, row "not confirmed", a new entry of the agent, from whatever
// host: it replaces the session in one transaction, and the replaced one's
// token, handle and entry are dead and confirm nothing.
func TestEntryReplacesAnUnconfirmedSession(t *testing.T) {
	for _, role := range []Role{RoleWorker, RoleCoordinator, RoleIndependent} {
		t.Run(string(role), func(t *testing.T) {
			e := newEntries(t, role)
			before := e.coordinatorGeneration()
			r1 := e.request()
			one, sec1 := e.mustSend(r1)
			if !handleActive(t, e.s, sec1.Handle) || e.session(one.Session.ID).Confirmed {
				t.Fatal("an unconfirmed session's handle is not active, or its introspection confirmed the session")
			}
			first := e.coordinatorGeneration()
			*e.now = e.now.Add(time.Minute)
			two, sec2 := e.mustSend(e.request())
			s1, s2 := one.Session.ID, two.Session.ID
			if two.Replaced != s1 || s2 == s1 {
				t.Fatalf("the second entry: %+v", two)
			}
			l := e.left()
			if fmt.Sprint(l.Sessions) != fmt.Sprintf("[%s ended 2 0 %s active 1 0]", s1, s2) ||
				fmt.Sprint(l.Events) != fmt.Sprintf("[%s started  %s ended session:%s %s started ]", s1, s1, s2, s2) {
				t.Fatalf("left %+v", l)
			}
			var audited string
			if err := e.s.db.QueryRow(`SELECT json_extract(result, '$.replaced') FROM audit WHERE operation = ? ORDER BY id DESC LIMIT 1`,
				opEnterSession).Scan(&audited); err != nil || audited != s1 {
				t.Fatalf("the audit row names %q, %v", audited, err)
			}
			if err := e.use(sec1); !errors.Is(err, ErrTokenInvalid) || handleActive(t, e.s, sec1.Handle) {
				t.Fatalf("the replaced session's secrets: %v", err)
			}
			if _, _, err := e.send(r1); !errors.Is(err, ErrContextStale) {
				t.Fatalf("a repeat of the replaced entry: %v", err)
			}
			e.unchanged("the replaced launcher", l)
			if err := e.use(sec2); err != nil {
				t.Fatal(err)
			}
			// A coordinator's start moves the team's generation by one, and so
			// does its end: a replacement moves it by two.
			start, replacement := int64(0), int64(0)
			if role == RoleCoordinator {
				start, replacement = 1, 2
			}
			now := e.coordinatorGeneration()
			if first != before+start || now != first+replacement || role == RoleCoordinator && two.Session.CoordinatorGeneration != now {
				t.Fatalf("the team's coordinator generation went %d, %d, %d; the session has %d", before, first, now, two.Session.CoordinatorGeneration)
			}
		})
	}
}

// Table 1, rows "confirmed", alive and silent for any time: a new entry is
// refused before aimem is asked, and nothing changes.
func TestConfirmedSessionIsNotReplaced(t *testing.T) {
	e := newEntries(t, RoleWorker)
	r := e.request()
	one, sec := e.mustSend(r)
	if err := e.use(sec); err != nil {
		t.Fatal(err)
	}
	for _, silent := range []time.Duration{0, time.Hour, 9 * time.Hour, 365 * 24 * time.Hour} {
		*e.now = e.now.Add(silent)
		next := e.request()
		calls, before := e.p.v.calls, e.left()
		if _, _, err := e.send(next); !errors.Is(err, ErrSessionActive) {
			t.Fatalf("an entry after %s: %v", silent, err)
		}
		e.unchanged("the refused entry", before)
		e.pending(next.ch)
		if e.p.v.calls != calls {
			t.Fatal("aimem was asked about it")
		}
	}
	before := e.left()
	if _, _, err := e.send(r); !errors.Is(err, ErrChallengeInvalid) {
		t.Fatalf("a late repeat of the confirmed entry: %v", err)
	}
	if err := e.use(sec); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("the silent session's token after its limit: %v", err)
	}
	e.unchanged("the silent session's launcher", before)
	if got := e.session(one.Session.ID); got.State != SessionActive || !got.Confirmed {
		t.Fatalf("the session: %+v", got)
	}
}

// A repeat within the challenge gives a confirmed session new secrets, and
// it stays confirmed.
func TestRepeatOfAConfirmedEntry(t *testing.T) {
	e := newEntries(t, RoleWorker)
	r := e.request()
	one, sec := e.mustSend(r)
	if err := e.use(sec); err != nil {
		t.Fatal(err)
	}
	again, fresh := e.mustSend(r)
	if again.Session.ID != one.Session.ID || !e.session(one.Session.ID).Confirmed {
		t.Fatalf("the repeat: %+v", again)
	}
	if err := e.use(sec); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("the earlier token: %v", err)
	}
	if err := e.use(fresh); err != nil {
		t.Fatal(err)
	}
}

// Table 1, row "ended": the ended session's entry and token do nothing, and
// a new entry is the first one again. Every way a session ends is one.
func TestEntryAfterTheEnd(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		confirmed bool
		end       func(e *entries, id string, sec EntrySecrets) error
	}{
		"left": {true, func(e *entries, _ string, sec EntrySecrets) error {
			_, err := e.s.LeaveWithToken(ctx, "leave", sec.Token.Reveal())
			return err
		}},
		"stopped": {true, func(e *entries, id string, _ EntrySecrets) error {
			_, _, err := e.s.StopMemberSession(ctx, operator(e.T), "stop", e.tm.ID, e.agent.ID, id)
			return err
		}},
		"stopped, never confirmed": {false, func(e *entries, id string, _ EntrySecrets) error {
			_, _, err := e.s.StopMemberSession(ctx, operator(e.T), "stop", e.tm.ID, e.agent.ID, id)
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEntries(t, RoleWorker)
			r := e.request()
			one, sec := e.mustSend(r)
			if c.confirmed {
				if err := e.use(sec); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.end(e, one.Session.ID, sec); err != nil {
				t.Fatal(err)
			}
			before := e.left()
			if err := e.use(sec); !errors.Is(err, ErrTokenInvalid) {
				t.Fatalf("its token: %v", err)
			}
			if _, _, err := e.send(r); !errors.Is(err, ErrContextStale) {
				t.Fatalf("its entry again: %v", err)
			}
			*e.now = e.now.Add(challengeOver)
			if _, _, err := e.send(r); !errors.Is(err, ErrChallengeInvalid) {
				t.Fatalf("its entry again, late: %v", err)
			}
			e.unchanged("the ended session's launcher", before)
			two, _ := e.mustSend(e.request())
			if two.Replaced != "" || two.Session.ID == one.Session.ID || e.session(two.Session.ID).Confirmed {
				t.Fatalf("the next entry: %+v", two)
			}
		})
	}
}

// Beside table 1: a failed proof replaces nothing.
func TestAFailedProofReplacesNothing(t *testing.T) {
	e := newEntries(t, RoleWorker)
	_, sec := e.mustSend(e.request())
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
	}
	if err := e.use(sec); err != nil {
		t.Fatalf("the session afterwards: %v", err)
	}
}

// Beside table 1: the session is confirmed while the entry's proof is
// redeemed. The entry's transaction asks again and is refused.
func TestConfirmedWhileTheProofIsRedeemed(t *testing.T) {
	e := newEntries(t, RoleWorker)
	one, sec := e.mustSend(e.request())
	r := e.request()
	var before left
	e.p.v.onRedeem = func() {
		if err := e.use(sec); err != nil {
			t.Error(err)
		}
		before = e.left()
	}
	if _, _, err := e.send(r); !errors.Is(err, ErrSessionActive) {
		t.Fatalf("the entry: %v", err)
	}
	e.p.v.onRedeem = nil
	e.unchanged("the refused entry", before)
	e.pending(r.ch)
	if err := e.use(sec); err != nil || e.session(one.Session.ID).State != SessionActive {
		t.Fatalf("the confirmed session: %v", err)
	}
}

// Beside table 1: a resume neither confirms a session nor clears its mark,
// and names a replaced session in vain.
func TestResumeKeepsTheMark(t *testing.T) {
	ctx := context.Background()
	e := newEntries(t, RoleWorker)
	resume := func(id string) (SessionEntry, EntrySecrets, error) {
		r := e.request()
		return e.s.ResumeSessionWithProof(ctx, e.p.v, r.key, r.ch.ID, r.receipt, id, testService)
	}
	one, _ := e.mustSend(e.request())
	if _, _, err := resume(one.Session.ID); err != nil || e.session(one.Session.ID).Confirmed {
		t.Fatalf("a resume before the first use: %v, %+v", err, e.session(one.Session.ID))
	}
	two, _ := e.mustSend(e.request())
	if two.Replaced != one.Session.ID {
		t.Fatalf("the entry after an unused resume: %+v", two)
	}
	if _, _, err := resume(one.Session.ID); !errors.Is(err, ErrContextStale) {
		t.Fatalf("a resume of the replaced session: %v", err)
	}
	_, sec, err := resume(two.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.use(sec); err != nil {
		t.Fatal(err)
	}
	if _, _, err := resume(two.Session.ID); err != nil || !e.session(two.Session.ID).Confirmed {
		t.Fatalf("a resume after the first use: %v", err)
	}
	if _, _, err := e.send(e.request()); !errors.Is(err, ErrSessionActive) {
		t.Fatalf("an entry beside the resumed session: %v", err)
	}
}

// A rotation of the agent's credential in the replacing entry, and a
// re-proof beside a session, do not confirm it either.
func TestRotationKeepsTheMark(t *testing.T) {
	ctx := context.Background()
	e := newEntries(t, RoleWorker)
	one, sec := e.mustSend(e.request())
	ch, receipt := e.p.proof(e.agent.ID, "token-new")
	if _, err := e.s.CompleteAgentProof(ctx, Caller{}, e.p.v, "reproof", ch.ID, receipt); err != nil {
		t.Fatal(err)
	}
	if err := e.use(sec); !errors.Is(err, ErrTokenInvalid) || e.session(one.Session.ID).Confirmed {
		t.Fatalf("the token before the rotation: %v", err)
	}
	ch, receipt = e.p.proof(e.agent.ID, "token-newer")
	two, _, err := e.s.EnterSession(ctx, e.p.v, "enter", ch.ID, receipt, e.tm.ID, testService)
	if err != nil || !two.Rotated || two.Replaced != one.Session.ID {
		t.Fatalf("a rotating entry: %+v, %v", two, err)
	}
}

// Beside table 1: the mechanism is for the same agent. Another agent's
// coordinator session, never confirmed, keeps a coordinator out.
func TestUnconfirmedCoordinatorKeepsAnotherAgentOut(t *testing.T) {
	e := newEntries(t, RoleCoordinator)
	one, _ := e.mustSend(e.request())
	other, _ := member(t, e.s, e.tm.ID, "second", RoleCoordinator)
	ch, receipt := e.p.proof(other.ID, "token-"+other.ID)
	before := e.left()
	if _, _, err := e.s.EnterSession(context.Background(), e.p.v, "enter", ch.ID, receipt, e.tm.ID, testService); !errors.Is(err, ErrCoordinatorActive) {
		t.Fatalf("another coordinator: %v", err)
	}
	e.unchanged("the other coordinator", before)
	e.pending(ch)
	if e.session(one.Session.ID).State != SessionActive {
		t.Fatal("the session ended")
	}
}

// Table 2: the first launcher whose token request is committed keeps its
// session, in every order.
func TestTwoLaunchersInsideTheWindow(t *testing.T) {
	enter := func(e *entries) (string, EntrySecrets) {
		entry, sec := e.mustSend(e.request())
		return entry.Session.ID, sec
	}
	t.Run("the first confirms before the second enters", func(t *testing.T) {
		e := newEntries(t, RoleWorker)
		s1, l1 := enter(e)
		if err := e.use(l1); err != nil {
			t.Fatal(err)
		}
		if _, _, err := e.send(e.request()); !errors.Is(err, ErrSessionActive) {
			t.Fatalf("L2: %v", err)
		}
		if err := e.use(l1); err != nil || e.session(s1).State != SessionActive {
			t.Fatalf("L1 afterwards: %v", err)
		}
	})
	t.Run("the second confirms first", func(t *testing.T) {
		e := newEntries(t, RoleWorker)
		_, l1 := enter(e)
		s2, l2 := enter(e)
		if err := e.use(l2); err != nil {
			t.Fatal(err)
		}
		if err := e.use(l1); !errors.Is(err, ErrTokenInvalid) {
			t.Fatalf("L1's token: %v", err)
		}
		if _, _, err := e.send(e.request()); !errors.Is(err, ErrSessionActive) {
			t.Fatalf("L1 anew: %v", err)
		}
		if err := e.use(l2); err != nil || e.session(s2).State != SessionActive {
			t.Fatalf("L2 afterwards: %v", err)
		}
	})
	t.Run("the first uses its token before the second confirms", func(t *testing.T) {
		e := newEntries(t, RoleWorker)
		_, l1 := enter(e)
		_, l2 := enter(e)
		if err := e.use(l1); !errors.Is(err, ErrTokenInvalid) {
			t.Fatalf("L1's token: %v", err)
		}
		s3, l3 := enter(e) // L1 anew
		if err := e.use(l2); !errors.Is(err, ErrTokenInvalid) {
			t.Fatalf("L2's token: %v", err)
		}
		if err := e.use(l3); err != nil {
			t.Fatal(err)
		}
		if _, _, err := e.send(e.request()); !errors.Is(err, ErrSessionActive) || e.session(s3).State != SessionActive {
			t.Fatalf("L2 anew: %v", err)
		}
	})
}

// A token confirms its own session only: the unconfirmed session of another
// agent of the team, and one in another team, stay as they are, and each
// agent's next entry replaces its own.
func TestATokenConfirmsItsOwnSessionOnly(t *testing.T) {
	e := newEntries(t, RoleWorker)
	teammate, stranger := *e, *e
	teammate.agent, _ = member(t, e.s, e.tm.ID, "second", RoleWorker)
	stranger.tm = mustTeam(t, e.s, "t2", "other")
	stranger.agent, _ = member(t, e.s, stranger.tm.ID, "third", RoleWorker)
	others := map[string]*entries{"another agent of the team": &teammate, "an agent of another team": &stranger}
	lost := map[string]string{}
	for who, o := range others {
		entry, _ := o.mustSend(o.request())
		lost[who] = entry.Session.ID
	}
	own, sec := e.mustSend(e.request())
	if err := e.use(sec); err != nil || !e.session(own.Session.ID).Confirmed {
		t.Fatalf("the token's own session: %v", err)
	}
	for who, o := range others {
		if sess := o.session(lost[who]); sess.State != SessionActive || sess.Confirmed {
			t.Errorf("%s: the session after another one's confirmation: %+v", who, sess)
		}
		if entry, _, err := o.send(o.request()); err != nil || entry.Replaced != lost[who] {
			t.Errorf("%s: the next entry replaced %q, %v; want %s", who, entry.Replaced, err, lost[who])
		}
	}
	if sess := e.session(own.Session.ID); sess.State != SessionActive || !sess.Confirmed {
		t.Fatalf("the confirmed session afterwards: %+v", sess)
	}
}

// A confirmation that races an entry has one of two ends, never both.
func TestConfirmationRacesAnEntry(t *testing.T) {
	for i := range 20 {
		e := newEntries(t, RoleWorker)
		one, sec := e.mustSend(e.request())
		r := e.request()
		used := make(chan error, 1)
		go func() { used <- e.use(sec) }()
		two, _, err := e.send(r)
		uerr := <-used
		switch {
		case uerr == nil && errors.Is(err, ErrSessionActive) && e.session(one.Session.ID).State == SessionActive:
		case errors.Is(uerr, ErrTokenInvalid) && err == nil && two.Replaced == one.Session.ID:
		default:
			t.Fatalf("round %d: the token's use says %v, the entry %v", i, uerr, err)
		}
	}
}

// No operation works with the token of a session that is not confirmed: one
// reached without ConfirmToken is refused, and does nothing.
func TestAnUnconfirmedTokenDoesNothing(t *testing.T) {
	ctx := context.Background()
	e := newEntries(t, RoleWorker)
	_, sec := e.mustSend(e.request())
	token, before := sec.Token.Reveal(), e.left()
	for name, op := range map[string]func() error{
		"authenticate": func() error { _, err := e.s.AuthenticateSessionToken(ctx, token); return err },
		"refresh":      func() error { _, _, err := e.s.RefreshHandle(ctx, "r", token, testService); return err },
		"leave":        func() error { _, err := e.s.LeaveWithToken(ctx, "l", token); return err },
		"inbox":        func() error { _, err := e.s.ReadInboxWithToken(ctx, token, 1); return err },
		"projects":     func() error { _, err := e.s.TeamProjectsWithToken(ctx, token); return err },
	} {
		if err := op(); !errors.Is(err, ErrNotConfirmed) {
			t.Errorf("%s: %v", name, err)
		}
	}
	e.unchanged("the refused operations", before)
}

// A confirmation that cannot be written is an error, and the session stays
// replaceable.
func TestConfirmationThatCannotBeWritten(t *testing.T) {
	e := newEntries(t, RoleWorker)
	one, sec := e.mustSend(e.request())
	if _, err := e.s.db.Exec(`CREATE TRIGGER full BEFORE UPDATE OF confirmed ON sessions BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if err := e.s.ConfirmToken(context.Background(), sec.Token.Reveal()); err == nil || errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("the confirmation: %v", err)
	}
	if e.session(one.Session.ID).Confirmed {
		t.Fatal("the session is confirmed")
	}
	if _, err := e.s.db.Exec(`DROP TRIGGER full`); err != nil {
		t.Fatal(err)
	}
	if err := e.use(sec); err != nil {
		t.Fatalf("the next request: %v", err)
	}
}

// What a replaced session leaves (criterion 5): a running attempt stays with
// the agent and its next session works on it, and an offer made while the
// replaced session was active is stale.
func TestReplacedSessionLeavesTheWork(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	x := newExecTeam(t, s)
	running := x.accept(t, "accept", x.offer(t, "offer", "task-1"))
	b := x.builder
	if _, _, err := s.StopMemberSession(ctx, operator(t), "stop", x.tm.ID, b.agent.ID, b.sess.ID); err != nil {
		t.Fatal(err)
	}
	start := func(key string) Session {
		t.Helper()
		sess, err := s.StartSession(ctx, b.caller, key, x.tm.ID)
		if err != nil {
			t.Fatal(err)
		}
		return sess
	}
	lost := start("lost")
	x.builder.sess = start("found")
	if got, err := s.GetSession(ctx, lost.ID); err != nil || got.State != SessionEnded {
		t.Fatalf("the lost session: %+v, %v", got, err)
	}
	confirmStarted(t, s, x.builder.sess)
	x.mustWork(t, "submit", running, IntentSubmit, "https://example.invalid/pull/1")
}

func TestReplacedSessionMakesItsOfferStale(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	x := newExecTeam(t, s)
	b := x.builder
	if _, _, err := s.StopMemberSession(ctx, operator(t), "stop", x.tm.ID, b.agent.ID, b.sess.ID); err != nil {
		t.Fatal(err)
	}
	var err error
	if x.builder.sess, err = s.StartSession(ctx, b.caller, "lost", x.tm.ID); err != nil {
		t.Fatal(err)
	}
	offered := x.offer(t, "offer", "task-1")
	if x.builder.sess, err = s.StartSession(ctx, b.caller, "found", x.tm.ID); err != nil {
		t.Fatal(err)
	}
	confirmStarted(t, s, x.builder.sess)
	if _, err := s.AcceptOffer(ctx, b.caller, x.port, "accept", offered.ID, x.acceptReq()); !errors.Is(err, ErrOfferStale) {
		t.Fatalf("the offer after the replacement: %v", err)
	}
	if _, err := x.release(t, "release", offered); err != nil {
		t.Fatalf("the coordinator withdraws it: %v", err)
	}
}

// A coordinator whose entry was lost and replaced finds an earlier session's
// offer as after any coordinator change: stale, announced once at each start,
// and released by the coordinator.
func TestReplacedCoordinatorFencesOffersAsAnyChange(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	x := newExecTeam(t, s)
	offered := x.offer(t, "offer", "task-1")
	if _, err := s.StopSession(ctx, operator(t), "stop", x.lead.sess.ID); err != nil {
		t.Fatal(err)
	}
	for i, key := range []string{"lost", "found"} {
		old := x.lead.sess
		var err error
		if x.lead.sess, err = s.StartSession(ctx, x.lead.caller, key, x.tm.ID); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		// The end of old and this start: one each.
		if got := x.lead.sess.CoordinatorGeneration - old.CoordinatorGeneration; got != 2 {
			t.Fatalf("%s: the coordinator generation moved by %d, want 2", key, got)
		}
		n := staleNotices(t, s, offered.ID)
		if len(n) != i+1 {
			t.Fatalf("%s: %d stale notices, want %d", key, len(n), i+1)
		}
		checkStaleNotice(t, n[i], x, offered, "made under an earlier coordinator session")
	}
	confirmStarted(t, s, x.lead.sess)
	if _, err := s.AcceptOffer(ctx, x.builder.caller, x.port, "accept", offered.ID, x.acceptReq()); !errors.Is(err, ErrOfferStale) {
		t.Fatalf("the accept: %v", err)
	}
	if _, err := x.release(t, "release", offered); err != nil {
		t.Fatalf("the release: %v", err)
	}
	x.accept(t, "accept-again", x.offer(t, "offer-again", "task-1"))
}

// Schema 46 counts every session of an older store as confirmed, so that the
// upgrade lets no second launcher replace a member at work.
func TestMigrationV46ConfirmsWhatIsThere(t *testing.T) {
	ctx := context.Background()
	s, path := openTemp(t)
	tm := mustTeam(t, s, "t1", "crew")
	_, self := member(t, s, tm.ID, "builder", RoleWorker)
	sess, err := s.StartSession(ctx, self, "start", tm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	raw := rawDB(t, path)
	dropConfirmed(t, raw)
	if _, err := raw.Exec(`UPDATE schema_version SET version = 45`); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open the v45 store: %v", err)
	}
	defer s2.Close()
	if got, err := s2.GetSession(ctx, sess.ID); err != nil || !got.Confirmed || got.State != SessionActive {
		t.Fatalf("the session after the upgrade: %+v, %v", got, err)
	}
	if _, err := s2.StartSession(ctx, self, "second", tm.ID); !errors.Is(err, ErrSessionActive) {
		t.Fatalf("a second start after the upgrade: %v", err)
	}
}
