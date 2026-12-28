package agent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/store"
)

func (c *crewEnv) sessionOf(t *testing.T, id string) store.Session {
	t.Helper()
	sess, err := c.store.GetSession(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

func (c *crewEnv) exec(t *testing.T, stmt string) {
	t.Helper()
	db, err := sql.Open("sqlite", storeDSN(c.storePath))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(stmt); err != nil {
		t.Fatal(err)
	}
}

// copyHome is the agent's home on another host: the same agent, and no
// record of a session. The stand-ins' guard knows one home, so it is off.
func (c *crewEnv) copyHome(t *testing.T) *crewEnv {
	t.Helper()
	t.Setenv(homeGuardEnv, "")
	other := *c
	other.cfg.Home = filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(other.cfg.Home, 0o700); err != nil {
		t.Fatal(err)
	}
	return &other
}

// A member whose entry was committed and never answered: its home records no
// session. Its next start enters by itself and ends the lost session, however
// many entries were lost before it, and the new one is confirmed.
func TestLostEntryIsReplaced(t *testing.T) {
	c := setupCrew(t)
	ctx := context.Background()
	var lost []string
	for range 3 {
		e := c.engine(t)
		if err := e.enter(ctx, ""); err != nil { // committed; the home hears nothing of it
			t.Fatal(err)
		}
		lost = append(lost, e.SessionID())
	}
	e := c.engine(t)
	if err := e.Start(ctx); err != nil {
		t.Fatalf("the start after the lost entries: %v", err)
	}
	if sess := c.sessionOf(t, e.SessionID()); sess.State != store.SessionActive || !sess.Confirmed || slices.Contains(lost, sess.ID) {
		t.Fatalf("the member's session: %+v", sess)
	}
	for _, id := range lost {
		if sess := c.sessionOf(t, id); sess.State != store.SessionEnded || sess.Confirmed {
			t.Fatalf("a lost session: %+v", sess)
		}
	}
}

// The launcher ends between its record and its first request: the restarted
// one resumes the session it recorded, and confirms it.
func TestRecordedUnconfirmedSessionIsResumed(t *testing.T) {
	c := setupCrew(t)
	ctx := context.Background()
	first := c.engine(t)
	if err := first.enter(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if err := first.record(""); err != nil {
		t.Fatal(err)
	}
	e := c.engine(t)
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if sess := c.sessionOf(t, first.SessionID()); e.SessionID() != sess.ID || sess.State != store.SessionActive || !sess.Confirmed {
		t.Fatalf("the restarted launcher holds %s, the session is %+v", e.SessionID(), sess)
	}
}

// Two launchers of one agent, each with its own home, inside the window: the
// first whose token aicrewd sees keeps its session, and the other is told.
func TestTwoLaunchersOfOneAgent(t *testing.T) {
	ctx := context.Background()
	t.Run("the first is in session before the second enters", func(t *testing.T) {
		c := setupCrew(t)
		one, two := c.engine(t), c.copyHome(t).engine(t)
		if err := one.Start(ctx); err != nil {
			t.Fatal(err)
		}
		if err := two.Start(ctx); codeOf(err) != "session_active" {
			t.Fatalf("the second: %v", err)
		}
		if err := one.refresh(ctx); err != nil {
			t.Fatalf("the first afterwards: %v", err)
		}
	})
	t.Run("the second enters and confirms before the first uses its token", func(t *testing.T) {
		c := setupCrew(t)
		one, two := c.engine(t), c.copyHome(t).engine(t)
		if err := one.enter(ctx, ""); err != nil {
			t.Fatal(err)
		}
		if err := two.Start(ctx); err != nil {
			t.Fatal(err)
		}
		if err := one.bind(ctx); codeOf(err) != "invalid_token" {
			t.Fatalf("the first: %v", err)
		}
		if err := c.engine(t).Start(ctx); codeOf(err) != "session_active" {
			t.Fatalf("the first, started again: %v", err)
		}
		if err := two.refresh(ctx); err != nil {
			t.Fatalf("the second afterwards: %v", err)
		}
	})
	t.Run("the first uses its token before the second does", func(t *testing.T) {
		c := setupCrew(t)
		d := c.copyHome(t)
		one, two := c.engine(t), d.engine(t)
		if err := errors.Join(one.enter(ctx, ""), two.enter(ctx, "")); err != nil {
			t.Fatal(err)
		}
		if err := one.bind(ctx); codeOf(err) != "invalid_token" {
			t.Fatalf("the first: %v", err)
		}
		// Its home had recorded the session before the token was refused. The
		// next start finds that record ended, forgets it and enters anew.
		recorded := func(want string) {
			t.Helper()
			if st, ok, err := LoadState(c.cfg.Home); err != nil || !ok || st.SessionID != want {
				t.Fatalf("the home records %+v, %v, %v; want session %s", st, ok, err, want)
			}
		}
		recorded(one.SessionID())
		again := c.engine(t)
		if err := again.Start(ctx); err != nil {
			t.Fatalf("the first, started again: %v", err)
		}
		recorded(again.SessionID())
		if sess := c.sessionOf(t, again.SessionID()); again.SessionID() == one.SessionID() || sess.State != store.SessionActive || !sess.Confirmed {
			t.Fatalf("the first, started again, holds %+v", sess)
		}
		if err := two.bind(ctx); codeOf(err) != "invalid_token" {
			t.Fatalf("the second: %v", err)
		}
		if err := d.engine(t).Start(ctx); codeOf(err) != "session_active" {
			t.Fatalf("the second, started again: %v", err)
		}
		if err := again.refresh(ctx); err != nil {
			t.Fatalf("the first afterwards: %v", err)
		}
	})
}

// lastRelease is the client of a launcher from before sessions were
// confirmed: it sends no request of its own for it.
type lastRelease struct{ CrewAPI }

func (lastRelease) Confirm(context.Context, string) error { return nil }

// A launcher of the last release against this aicrewd. Its first handle
// refresh confirms the session. Until then a second copy of the agent
// replaces it (the accepted regression), and it is told at that refresh.
func TestLastReleasesLauncherWithThisAicrewd(t *testing.T) {
	ctx := context.Background()
	old := func(t *testing.T, c *crewEnv) *Engine {
		e := c.engine(t)
		e.Crew = lastRelease{e.Crew}
		if err := e.Start(ctx); err != nil {
			t.Fatal(err)
		}
		if c.sessionOf(t, e.SessionID()).Confirmed {
			t.Fatal("the start confirmed the session")
		}
		return e
	}
	t.Run("alone", func(t *testing.T) {
		c := setupCrew(t)
		e := old(t, c)
		if err := e.refresh(ctx); err != nil || !c.sessionOf(t, e.SessionID()).Confirmed {
			t.Fatalf("after the refresh: %v", err)
		}
		if err := c.copyHome(t).engine(t).Start(ctx); codeOf(err) != "session_active" {
			t.Fatalf("a second copy after it: %v", err)
		}
	})
	t.Run("restarted before its first request", func(t *testing.T) {
		c := setupCrew(t)
		one := old(t, c)
		if two := old(t, c); two.SessionID() != one.SessionID() {
			t.Fatal("the restart made another session")
		}
	})
	t.Run("its entry lost", func(t *testing.T) {
		c := setupCrew(t)
		if err := c.engine(t).enter(ctx, ""); err != nil {
			t.Fatal(err)
		}
		old(t, c)
	})
	t.Run("a second copy inside the window", func(t *testing.T) {
		c := setupCrew(t)
		e := old(t, c)
		two := c.copyHome(t).engine(t)
		if err := two.Start(ctx); err != nil {
			t.Fatal(err)
		}
		if err := e.refresh(ctx); !errors.Is(err, ErrSessionEnded) {
			t.Fatalf("the replaced launcher's refresh: %v", err)
		}
		if err := c.engine(t).Start(ctx); codeOf(err) != "session_active" {
			t.Fatalf("the replaced launcher, started again: %v", err)
		}
	})
}

// This launcher against an aicrewd of the last release, which the trigger
// stands for: there every session counts as in use from its entry. A start
// works; a lost entry keeps the member out, as before, and the refusal names
// the operator's command, after which the member enters.
func TestThisLauncherWithTheLastReleasesAicrewd(t *testing.T) {
	ctx := context.Background()
	c := setupCrew(t)
	c.exec(t, `CREATE TRIGGER last_release AFTER INSERT ON sessions BEGIN UPDATE sessions SET confirmed = 1 WHERE id = NEW.id; END`)
	lost := c.engine(t)
	if err := lost.enter(ctx, ""); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		err := c.engine(t).Start(ctx)
		if codeOf(err) != "session_active" || !strings.Contains(err.Error(), "aicrew member end-session --team-name TEAM --agent AGENT") {
			t.Fatalf("a start beside the lost session: %v", err)
		}
	}
	if _, ended, err := c.store.StopMemberSession(ctx, c.operator, "end", c.cfg.TeamID, c.cfg.AgentID, lost.SessionID()); err != nil || !ended {
		t.Fatalf("the end: %v %v", ended, err)
	}
	e := c.engine(t)
	if err := e.Start(ctx); err != nil {
		t.Fatalf("the start after the end: %v", err)
	}
	if sess := c.sessionOf(t, e.SessionID()); sess.State != store.SessionActive || sess.ID == lost.SessionID() {
		t.Fatalf("the member's session: %+v", sess)
	}
}

// The engine's first request with a token: after the home records the
// session and before aimem is asked, at every entry and resume; what each
// answer leads to.
func TestConfirmAfterTheEntry(t *testing.T) {
	ctx := context.Background()
	busy := refused("identity_unavailable", true)
	for name, c := range map[string]struct {
		errs     []error
		confirms int
		code     string // of the start's error
		order    string
	}{
		"answered":                  {nil, 1, "", "confirm open"},
		"its answer lost":           {[]error{unreachable()}, 2, "", "confirm confirm open"},
		"not now, then answered":    {[]error{busy, unreachable()}, 3, "", "confirm confirm confirm open"},
		"never answered":            {[]error{unreachable(), busy, unreachable()}, 3, "", "confirm confirm confirm open"},
		"refused for the request":   {[]error{refused("not_found", false)}, 1, "", "confirm open"},
		"replaced":                  {[]error{refused("invalid_token", false)}, 1, "invalid_token", "confirm"},
		"replaced, after an outage": {[]error{unreachable(), refused("invalid_token", false)}, 2, "invalid_token", "confirm confirm"},
	} {
		t.Run(name, func(t *testing.T) {
			var order []string
			crew := &stubCrew{confirmErrs: c.errs, order: &order}
			e := stubEngine(t, crew, &stubAimem{order: &order})
			sleep := e.Sleep
			e.Sleep = func(ctx context.Context, d time.Duration) error {
				if d < retryBase {
					t.Errorf("a retry after %s", d)
				}
				return sleep(ctx, d)
			}
			err := e.Start(ctx)
			if (err == nil) != (c.code == "") || codeOf(err) != c.code {
				t.Fatalf("the start: %v", err)
			}
			if got := strings.Join(order, " "); got != c.order || crew.confirms != c.confirms {
				t.Fatalf("asked %q, want %q", got, c.order)
			}
			// The record stays also when the token is refused: the next
			// start asks aicrewd what became of the session.
			if st, ok, err := LoadState(e.Cfg.Home); err != nil || !ok || st.SessionID != "sess" {
				t.Fatalf("the record: %+v %v %v", st, ok, err)
			}
		})
	}
	t.Run("the record cannot be written", func(t *testing.T) {
		crew := &stubCrew{}
		e := stubEngine(t, crew, &stubAimem{})
		if err := os.WriteFile(filepath.Join(e.Cfg.Home, "state"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := e.bind(ctx); err == nil || crew.confirms != 0 {
			t.Fatalf("%v, %d confirmations of a session the home does not record", err, crew.confirms)
		}
	})
	t.Run("a resume", func(t *testing.T) {
		crew := &stubCrew{}
		e := stubEngine(t, crew, &stubAimem{})
		if err := errors.Join(e.Start(ctx), e.resume(ctx)); err != nil || crew.confirms != 2 {
			t.Fatalf("%v, %d confirmations", err, crew.confirms)
		}
	})
}

// tokensEnd moves the end of the session's tokens into the past, as if no
// launcher had renewed it.
func (c *crewEnv) tokensEnd(t *testing.T, session string) {
	t.Helper()
	c.exec(t, `UPDATE session_tokens SET expires_at = '2001-01-01T00:00:00.000000000Z' WHERE session_id = '`+session+`'`)
}

// A member whose host is lost with the record of its session: its launcher
// elsewhere is refused and asks again by itself, and is in session at the
// first ask after the session's end, with no operator command.
func TestALostHostsMemberComesBack(t *testing.T) {
	c := setupCrew(t)
	ctx := context.Background()
	lost := c.engine(t)
	if err := lost.Start(ctx); err != nil {
		t.Fatal(err)
	}
	e := c.copyHome(t).engine(t)
	waits := 0
	e.Sleep = func(context.Context, time.Duration) error {
		if sess := c.sessionOf(t, lost.SessionID()); sess.State != store.SessionActive {
			t.Errorf("wait %d: the lost launcher's session is %+v", waits, sess)
		}
		switch waits++; waits {
		case 3:
			c.tokensEnd(t, lost.SessionID())
		case 4:
			return errors.New("refused after the session's end too")
		}
		return nil
	}
	if err := e.startWaiting(ctx); err != nil || waits != 3 {
		t.Fatalf("the start: %v after %d waits, want 3", err, waits)
	}
	if sess := c.sessionOf(t, e.SessionID()); sess.State != store.SessionActive || !sess.Confirmed {
		t.Fatalf("the member's session: %+v", sess)
	}
	if sess := c.sessionOf(t, lost.SessionID()); sess.State != store.SessionEnded {
		t.Fatalf("the lost launcher's session: %+v", sess)
	}
}

// A launcher that lives and was kept from renewing keeps its session if
// nobody entered meanwhile; otherwise it is told that its session ended, and
// its next start is refused as any second launcher's.
func TestALateLauncherIsTold(t *testing.T) {
	ctx := context.Background()
	for i := range 4 {
		entered, scheduled := i&1 != 0, i&2 != 0
		t.Run(fmt.Sprintf("another entered %v, a scheduled resume %v", entered, scheduled), func(t *testing.T) {
			c := setupCrew(t)
			wake := (*Engine).refresh
			if scheduled {
				wake = (*Engine).resume
			}
			late, other := c.engine(t), c.copyHome(t).engine(t)
			if err := late.Start(ctx); err != nil {
				t.Fatal(err)
			}
			held := late.SessionID()
			c.tokensEnd(t, held)
			if !entered {
				if err := wake(late, ctx); err != nil || late.SessionID() != held {
					t.Fatalf("the late launcher: %v, in session %s, had %s", err, late.SessionID(), held)
				}
				if err := other.Start(ctx); codeOf(err) != "session_active" {
					t.Fatalf("the other launcher afterwards: %v", err)
				}
				return
			}
			if err := other.Start(ctx); err != nil {
				t.Fatal(err)
			}
			if err := wake(late, ctx); !errors.Is(err, ErrSessionEnded) {
				t.Fatalf("the late launcher: %v", err)
			}
			if err := c.engine(t).Start(ctx); codeOf(err) != "session_active" {
				t.Fatalf("the late launcher, started again: %v", err)
			}
			if err := other.refresh(ctx); err != nil {
				t.Fatalf("the other launcher afterwards: %v", err)
			}
		})
	}
}
