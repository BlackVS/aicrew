package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/store"
)

// putRecord writes the home's record whoever's it is, as another launcher
// of the home that knows the record does.
func putRecord(home string, s State) error {
	st, _, err := LoadState(home)
	if err != nil {
		return err
	}
	return changeRecord(home, st.SessionID, &s)
}

// hookedCrew is the real client with a moment at each request of a start:
// after an entry that aicrewd committed, and before the hub name and a read
// of a path. Without a confirmation, the confirming request gets no answer.
type hookedCrew struct {
	*Crew
	entered     func()
	unconfirmed bool
	unnamed     bool // the hub name's request gets no answer
	naming      func()
	reading     map[string]func()
	leaves      int
}

func once(f *func()) {
	if g := *f; g != nil {
		*f = nil
		g()
	}
}

func (h *hookedCrew) Enter(ctx context.Context, key, receipt, audience, challenge, team, session string) (Entry, error) {
	entry, err := h.Crew.Enter(ctx, key, receipt, audience, challenge, team, session)
	if err == nil {
		once(&h.entered)
	}
	return entry, err
}

func (h *hookedCrew) Confirm(ctx context.Context, token string) error {
	if h.unconfirmed {
		return unreachable()
	}
	return h.Crew.Confirm(ctx, token)
}

func (h *hookedCrew) TeamName(ctx context.Context, token, client string) (TeamName, error) {
	once(&h.naming)
	if h.unnamed {
		return TeamName{}, unreachable()
	}
	return h.Crew.TeamName(ctx, token, client)
}

func (h *hookedCrew) Read(ctx context.Context, token, path string) (json.RawMessage, error) {
	if f := h.reading[path]; f != nil {
		delete(h.reading, path)
		f()
	}
	return h.Crew.Read(ctx, token, path)
}

func (h *hookedCrew) Leave(ctx context.Context, key, token string) (Session, error) {
	h.leaves++
	return h.Crew.Leave(ctx, key, token)
}

func (c *crewEnv) hooked(t *testing.T) (*Engine, *hookedCrew) {
	t.Helper()
	e := c.engine(t)
	h := &hookedCrew{Crew: e.Crew.(*Crew), reading: map[string]func(){}}
	e.Crew = h
	e.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	return e, h
}

func (c *crewEnv) recorded(t *testing.T, want string) {
	t.Helper()
	if st, _, err := LoadState(c.cfg.Home); err != nil || st.SessionID != want {
		t.Fatalf("the home records %q, %v; want %q", st.SessionID, err, want)
	}
}

// resumes starts the home again and wants it in session want.
func (c *crewEnv) resumes(t *testing.T, want string) {
	t.Helper()
	e := c.engine(t)
	if err := e.Start(context.Background()); err != nil || e.SessionID() != want {
		t.Fatalf("the home's next start is in session %q, %v; want %q", e.SessionID(), err, want)
	}
	c.recorded(t, want)
}

// entersAnew starts the home again and wants it in a new confirmed session.
func (c *crewEnv) entersAnew(t *testing.T, old ...string) {
	t.Helper()
	e := c.engine(t)
	if err := e.Start(context.Background()); err != nil {
		t.Fatalf("the home's next start: %v", err)
	}
	if sess := c.sessionOf(t, e.SessionID()); slices.Contains(old, sess.ID) || sess.State != store.SessionActive || !sess.Confirmed {
		t.Fatalf("the home's next start is in %+v", sess)
	}
	c.recorded(t, e.SessionID())
}

func (c *crewEnv) end(t *testing.T, session string) {
	t.Helper()
	if _, ended, err := c.store.StopMemberSession(context.Background(), c.operator, "end-"+session, c.cfg.TeamID, c.cfg.AgentID, session); err != nil || !ended {
		t.Fatalf("the operator's end: %v %v", ended, err)
	}
}

// starters are the two ways into a team that record a new session: the
// launcher's start and join's own entry, each with its cleanup.
var starters = map[string]func(*crewEnv, *Engine) error{
	"start": func(_ *crewEnv, e *Engine) error {
		err := e.Start(context.Background())
		return errors.Join(err, leaveStopped(context.Background(), e)) // a stop came during the start
	},
	"join": func(c *crewEnv, e *Engine) error {
		_, err := enterConversation(context.Background(), c.cfg.Home, c.cfg.AimemHub, e, e.Crew.(SessionReader))
		return err
	},
}

// The first save after the entry fails while the member has open work. No
// request carries the token, the cleanup's leave included, so the session
// stays unconfirmed and the agent's next entry replaces it.
func TestFailedFirstSaveUsesNoToken(t *testing.T) {
	for name, enter := range starters {
		t.Run(name, func(t *testing.T) {
			c := setupCrew(t)
			c.seedOpenWork(t)
			e, h := c.hooked(t)
			var lost string
			h.entered = func() { // a directory in the record's place: it cannot be written
				lost = c.queryString(t, `SELECT id FROM sessions WHERE agent_id = ? AND state = 'active'`, c.agentID)
				if err := os.MkdirAll(filepath.Join(statePath(c.cfg.Home), "x"), 0o700); err != nil {
					t.Error(err)
				}
			}
			if err := enter(c, e); err == nil {
				t.Fatal("the entry succeeded without its record")
			}
			if e.SessionID() != "" || e.stepToken() != "" || h.leaves != 0 {
				t.Fatalf("the launcher still holds %q, %d leaves sent", e.SessionID(), h.leaves)
			}
			if sess := c.sessionOf(t, lost); sess.Confirmed || sess.State != store.SessionActive {
				t.Fatalf("the unrecorded session: %+v", sess)
			}
			if err := os.RemoveAll(statePath(c.cfg.Home)); err != nil {
				t.Fatal(err)
			}
			c.entersAnew(t, lost)
			if state := c.queryString(t, `SELECT state FROM attempts WHERE id = 'attempt-open'`); state != "running" {
				t.Fatalf("the open work is %s", state)
			}
		})
	}
}

// queryString is one value of aicrewd's store.
func (c *crewEnv) queryString(t *testing.T, query string, args ...any) (v string) {
	t.Helper()
	db, err := sql.Open("sqlite", storeDSN(c.storePath))
	if err != nil {
		t.Error(err)
		return ""
	}
	defer db.Close()
	if err := db.QueryRow(query, args...).Scan(&v); err != nil {
		t.Error(err)
	}
	return v
}

// Two launchers of one home. The first one's entry is committed and its
// answer is late: the second replaces it, records its own session and
// confirms it. The first then finds the second's record, leaves it, and uses
// no token; the home's restart resumes the second's session.
func TestLateAnswerKeepsTheWinnersRecord(t *testing.T) {
	for name, enter := range starters {
		t.Run(name, func(t *testing.T) {
			c := setupCrew(t)
			one, h := c.hooked(t)
			two := c.engine(t)
			h.entered = func() {
				if err := two.Start(context.Background()); err != nil {
					t.Error(err)
				}
			}
			err := enter(c, one)
			var taken *RecordTaken
			if !errors.As(err, &taken) || taken.Session != two.SessionID() {
				t.Fatalf("the late launcher: %v", err)
			}
			if one.SessionID() != "" || one.stepToken() != "" || h.leaves != 0 {
				t.Fatalf("the late launcher still holds %q, %d leaves sent", one.SessionID(), h.leaves)
			}
			c.resumes(t, two.SessionID())
		})
	}
}

// The same, but the second has left and removed its record before the late
// answer: the first writes its record into the empty home and is refused.
// The next start is told that session has ended, clears the record that
// names it, and enters anew.
func TestLateAnswerInAHomeTheWinnerLeft(t *testing.T) {
	c := setupCrew(t)
	ctx := context.Background()
	one, h := c.hooked(t)
	h.entered = func() {
		two := c.engine(t)
		if err := errors.Join(two.Start(ctx), two.Leave(ctx)); err != nil {
			t.Error(err)
		}
		c.recorded(t, "")
	}
	if err := one.Start(ctx); codeOf(err) != "invalid_token" {
		t.Fatalf("the late launcher: %v", err)
	}
	c.recorded(t, one.SessionID())
	c.entersAnew(t, one.SessionID())
}

// Both starts read the empty home, and the first records its session before
// the second's entry replaces it. The second finds that record and ends
// without using its token; the first is refused. Neither is in session, and
// nothing is held: the next start enters anew.
func TestRecordBetweenTheOthersReadAndEntry(t *testing.T) {
	c := setupCrew(t)
	ctx := context.Background()
	one := c.engine(t)
	two, h := c.hooked(t)
	two.Aimem = proofThen{Aimem: two.Aimem, then: func() {
		if err := errors.Join(one.enter(ctx, ""), one.record("")); err != nil {
			t.Error(err)
		}
	}}
	var second string
	h.entered = func() {
		second = c.queryString(t, `SELECT id FROM sessions WHERE agent_id = ? AND state = 'active'`, c.agentID)
	}
	var taken *RecordTaken
	if err := two.Start(ctx); !errors.As(err, &taken) || taken.Session != one.SessionID() {
		t.Fatalf("the second: %v", err)
	}
	if err := one.confirm(ctx); codeOf(err) != "invalid_token" {
		t.Fatalf("the first: %v", err)
	}
	if sess := c.sessionOf(t, second); sess.Confirmed {
		t.Fatalf("the second's session: %+v", sess)
	}
	c.entersAnew(t, one.SessionID(), second)
}

// Each later change of the record by a launcher whose session has ended
// while another start of its home recorded a new one: the new record stays,
// and the home's restart resumes it.
func TestLaterChangesKeepTheWinnersRecord(t *testing.T) {
	ctx := context.Background()
	// won ends the session that the home records and starts the home again.
	won := func(t *testing.T, c *crewEnv, old string) (id string) {
		t.Helper()
		c.end(t, old)
		two := c.engine(t)
		if err := two.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return two.SessionID()
	}
	started := func(t *testing.T, c *crewEnv) *Engine {
		t.Helper()
		e := c.engine(t)
		if err := e.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return e
	}
	t.Run("the handle refresh", func(t *testing.T) {
		c := setupCrew(t)
		one := started(t, c)
		winner := won(t, c, one.SessionID())
		if err := one.refresh(ctx); !errors.Is(err, ErrSessionEnded) {
			t.Fatalf("the refresh: %v", err)
		}
		c.resumes(t, winner)
	})
	t.Run("the leave", func(t *testing.T) {
		c := setupCrew(t)
		one := started(t, c)
		winner := won(t, c, one.SessionID())
		if err := one.Leave(ctx); err != nil {
			t.Fatalf("the leave: %v", err)
		}
		c.resumes(t, winner)
	})
	t.Run("session leave", func(t *testing.T) {
		c := setupCrew(t)
		one := started(t, c)
		c.end(t, one.SessionID())
		var winner string
		leave := c.engine(t)
		leave.Aimem = closeThen{Aimem: leave.Aimem, then: func() { winner = started(t, c).SessionID() }}
		if err := leave.LeaveRecorded(ctx); err != nil {
			t.Fatalf("session leave: %v", err)
		}
		c.resumes(t, winner)
	})
	t.Run("a start that finds its record ended", func(t *testing.T) {
		c := setupCrew(t)
		one := started(t, c)
		c.end(t, one.SessionID())
		late := c.engine(t)
		var winner string
		late.Aimem = proofThen{Aimem: late.Aimem, then: func() { winner = started(t, c).SessionID() }}
		var taken *RecordTaken
		if err := late.Start(ctx); !errors.As(err, &taken) || taken.Session != winner {
			t.Fatalf("the late start: %v", err)
		}
		c.resumes(t, winner)
	})
	t.Run("the save after the binding", func(t *testing.T) {
		c := setupCrew(t)
		one, h := c.hooked(t)
		h.unconfirmed = true
		var winner string
		one.Aimem = openThen{Aimem: one.Aimem, then: func() { winner = won(t, c, one.SessionID()) }}
		var taken *RecordTaken
		if err := one.Start(ctx); !errors.As(err, &taken) || taken.Session != winner {
			t.Fatalf("the start: %v", err)
		}
		if one.SessionID() != "" || one.stepToken() != "" {
			t.Fatal("the launcher kept a session the home does not record")
		}
		c.resumes(t, winner)
	})
}

// A launcher that holds its session goes on when another command of the home
// resumed the same session (`session leave`, refused for open work): the
// record names the session it knows.
func TestSameSessionsRecordIsNotAnothers(t *testing.T) {
	c := setupCrew(t)
	ctx := context.Background()
	e := c.engine(t)
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	c.seedOpenWork(t)
	var kept *WorkOutstanding
	if err := c.engine(t).LeaveRecorded(ctx); !errors.As(err, &kept) {
		t.Fatalf("session leave: %v", err)
	}
	if err := e.refresh(ctx); err != nil {
		t.Fatalf("the launcher afterwards: %v", err)
	}
	c.recorded(t, e.SessionID())
}

// proofThen and openThen run then once, before a proof and after a binding.
type proofThen struct {
	Aimem
	then func()
}

func (p proofThen) Proof(ctx context.Context, service, hub, challenge string) (string, error) {
	p.then()
	return p.Aimem.Proof(ctx, service, hub, challenge)
}

type openThen struct {
	Aimem
	then func()
}

func (o openThen) Open(ctx context.Context, service, team, session, handle string) (string, error) {
	path, err := o.Aimem.Open(ctx, service, team, session, handle)
	o.then()
	return path, err
}

// Whatever request of a start is told that the token is refused, the start
// ends and no client is started. The confirming request got no answer, so
// another copy of the agent could replace the session at any later request.
// The same requests failing in another way end no start.
func TestRefusedTokenEndsTheStart(t *testing.T) {
	for name, tc := range map[string]struct {
		role store.Role
		at   func(h *hookedCrew, replace func())
	}{
		"the hub name": {store.RoleWorker, func(h *hookedCrew, replace func()) { h.naming = replace }},
		"the projects, after an unanswered hub name": {store.RoleWorker, func(h *hookedCrew, replace func()) {
			h.unnamed, h.reading[projectsPath] = true, replace
		}},
		"the open attempts": {store.RoleCoordinator, func(h *hookedCrew, replace func()) {
			h.unnamed, h.reading[openAttemptsPath] = true, replace
		}},
		"none": {store.RoleWorker, func(h *hookedCrew, _ func()) { h.unnamed = true }},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			c := setupCrewWith(t, crewOptions{role: tc.role, shortHome: true})
			defer swapAccess(fakeAccess{})()
			probeEnv(t, "0")
			copied := c.copyHome(t)
			e, h := c.hooked(t)
			h.unconfirmed = true
			e.NameClient = "claude"
			winner := ""
			tc.at(h, func() {
				two := copied.engine(t)
				if err := two.Start(ctx); err != nil {
					t.Error(err)
				}
				winner = two.SessionID()
			})
			dir := t.TempDir()
			_, err := RunClient(ctx, e, Client{Path: selfPath(t), Args: []string{"probe-client", dir}},
				Stdio{Out: io.Discard, Err: io.Discard}, nil)
			ran, rerr := os.ReadDir(dir)
			if rerr != nil {
				t.Fatal(rerr)
			}
			if name == "none" {
				if err != nil || len(ran) == 0 {
					t.Fatalf("a start without a refused token: %v, client ran %v", err, len(ran) > 0)
				}
				return
			}
			if codeOf(err) != "invalid_token" || len(ran) != 0 {
				t.Fatalf("the start: %v, client ran %v", err, len(ran) > 0)
			}
			if sess := c.sessionOf(t, winner); sess.State != store.SessionActive || !sess.Confirmed {
				t.Fatalf("the session that replaced it: %+v", sess)
			}
		})
	}
}

// A refusal counts for the token it was given to, not for a later one.
func TestTokenRefusedIsPerToken(t *testing.T) {
	c := &Crew{refusedToken: "old", refusal: &Refusal{Code: "invalid_token"}}
	if codeOf(c.TokenRefused("old")) != "invalid_token" || c.TokenRefused("new") != nil || (&Crew{}).TokenRefused("") != nil {
		t.Fatal("the refusal is not the refused token's")
	}
}

// serve ends its start in the same way, before its turn loop.
func TestRefusedTokenEndsTheStartOfServe(t *testing.T) {
	ctx := context.Background()
	s, e := servingHome(t, func(*stepEnv, string) {})
	defer swapAccess(fakeAccess{})()
	copied := s.copyHome(t)
	h := &hookedCrew{Crew: e.Crew.(*Crew), unconfirmed: true, reading: map[string]func(){}}
	e.Crew = h
	e.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	h.reading[projectsPath] = func() {
		if err := copied.engine(t).Start(ctx); err != nil {
			t.Error(err)
		}
	}
	if err := ServeHome(ctx, e, selfPath(t), make(chan os.Signal)); codeOf(err) != "invalid_token" {
		t.Fatalf("serve: %v", err)
	}
	if strings.Contains(s.logs.String(), "the turn loop runs") {
		t.Fatal("the turn loop ran with a replaced session")
	}
}

// The home's record has one writer, and only the engine's two methods call
// it. Any other use of the record's path or name in the product is a writer
// beside the rule until this list says otherwise.
func TestTheRecordsWriters(t *testing.T) {
	allowed := map[string][]string{
		"statePath":           {"LoadState", "changeRecord", "loadState"},
		"changeRecord":        {"forget", "record"},
		"aicrew-session.json": {"statePath"},
		// The last contact beside it: one writer in the engine.
		"contactPath": {"loadContact", "readContact", "replaceContact", "saveContact"},
		"saveContact": {"contact"},
	}
	got := map[string][]string{}
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			for _, decl := range f.Decls {
				in := path // a use outside a function
				fn, isFunc := decl.(*ast.FuncDecl)
				if isFunc {
					in = fn.Name.Name
				}
				ast.Inspect(decl, func(n ast.Node) bool {
					use := ""
					switch n := n.(type) {
					case *ast.Ident:
						if isFunc && n == fn.Name {
							return true
						}
						use = n.Name
					case *ast.BasicLit:
						if s, err := strconv.Unquote(n.Value); n.Kind == token.STRING && err == nil && strings.Contains(s, "aicrew-session.json") {
							use = "aicrew-session.json"
						}
					}
					if _, watched := allowed[use]; watched && !slices.Contains(got[use], in) {
						got[use] = append(got[use], in)
					}
					return true
				})
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for use, want := range allowed {
		slices.Sort(got[use])
		if !slices.Equal(got[use], want) {
			t.Errorf("%s is used in %v, want %v: the session's record is written only through changeRecord, the last contact's only through saveContact", use, got[use], want)
		}
	}
}
