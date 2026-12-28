package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

// The command end to end against aicrewd: it shows the member's session,
// ends it, and says so when there is none, before and after.
func TestMemberEndSessionCommand(t *testing.T) {
	s := serve(t)
	ctx := context.Background()
	tm := decodeTeam(t, teamCLI(t, 0, "create", "-name", "crew"))
	op := operator(t)
	a, err := s.store.CreateAgent(ctx, op, "agent", store.NewAgent{Label: "w1"})
	if err == nil {
		_, err = s.store.AddMember(ctx, op, "member", tm.ID, a.ID, store.RoleWorker)
	}
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", s.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE agents SET linked_hub_id = 'hub', linked_user_id = 'user', linked_token_id = 'tok' WHERE id = ?`, a.ID); err != nil {
		t.Fatal(err)
	}
	answer := func(r result) (got opapi.MemberSessionEnd) {
		t.Helper()
		if err := json.Unmarshal([]byte(r.stdout), &got); err != nil {
			t.Fatalf("%v\n%s%s", err, r.stdout, r.stderr)
		}
		return got
	}
	const none = "has no active session; nothing changed\n"
	if r := memberCLI(t, 0, "end-session", "-team-name", "crew", "-agent", "w1"); answer(r) != (opapi.MemberSessionEnd{TeamID: tm.ID, AgentID: a.ID}) ||
		!strings.HasSuffix(r.stderr, none) {
		t.Fatalf("without a session: %s%s", r.stdout, r.stderr)
	}
	caller, err := store.AgentCaller(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := s.store.StartSession(ctx, caller, "start", tm.ID)
	if err != nil {
		t.Fatal(err)
	}
	// As after its launcher's first request, and aicrewd's restart since.
	if _, err := db.Exec(`UPDATE sessions SET confirmed = 1 WHERE id = ?`, sess.ID); err != nil {
		t.Fatal(err)
	}
	r := memberCLI(t, 0, "end-session", "-team-name", "crew", "-agent", "w1")
	if answer(r) != (opapi.MemberSessionEnd{TeamID: tm.ID, AgentID: a.ID, SessionID: sess.ID, Ended: true}) {
		t.Fatalf("the end: %s%s", r.stdout, r.stderr)
	}
	if want := "aicrew: ending session " + sess.ID + " of agent " + a.ID + " (w1) in team crew: started " + sess.CreatedAt.UTC().Format(time.RFC3339) +
		", not heard from since"; !strings.HasPrefix(r.stderr, want) || strings.Contains(r.stderr, "a launcher held this session") {
		t.Fatalf("what the command says: %s\nwant %s", r.stderr, want)
	}
	if want := "within about 10 minutes: restart its service"; !strings.Contains(r.stderr, want) {
		t.Fatalf("no %q for a session a launcher may hold after aicrewd's restart: %s", want, r.stderr)
	}
	if got, err := s.store.GetSession(ctx, sess.ID); err != nil || got.State != store.SessionStopped {
		t.Fatalf("the session: %+v %v", got, err)
	}
	if r := memberCLI(t, 0, "end-session", "-team", tm.ID, "-agent", a.ID); answer(r).Ended || !strings.HasSuffix(r.stderr, none) {
		t.Fatalf("a repeat: %s%s", r.stdout, r.stderr)
	}
	if r := memberCLI(t, 1, "end-session", "-team", tm.ID, "-agent", "w2"); !strings.Contains(r.stderr, "no current member") || r.stdout != "" {
		t.Fatalf("an unknown member: %s%s", r.stdout, r.stderr)
	}
	for _, args := range [][]string{{}, {"-team", "x"}, {"-agent", "w1"}, {"-team", "x", "-agent", "w1", "-reason", "r"}} {
		memberCLI(t, 2, append([]string{"end-session"}, args...)...)
	}
}

// What the command says and answers when the end does not arrive whole, and
// that it sends the session it showed.
func TestMemberEndSessionAnswers(t *testing.T) {
	serve(t) // for the operator token's environment
	start := time.Date(2026, 12, 26, 18, 4, 30, 0, time.UTC)
	state := func(heard time.Time, unconfirmed bool) opapi.TeamState {
		return opapi.TeamState{TeamID: "team-1", TeamName: "crew", Members: []opapi.MemberState{{AgentID: "id-1", Label: "w1",
			Session: &opapi.MemberSession{ID: "s-1", StartedAt: start, LastSeenAt: heard, Unconfirmed: unconfirmed}}}}
	}
	ended := func(w http.ResponseWriter) {
		_ = json.NewEncoder(w).Encode(opapi.MemberSessionEnd{TeamID: "team-1", AgentID: "id-1", SessionID: "s-1", Ended: true})
	}
	const look = "  look first: aicrew team state shows the member's session, compare its ID with that one;\n" +
		"  running this command again ends the session the member holds then, also one it has just entered\n"
	for name, c := range map[string]struct {
		heard       time.Time
		state       func(http.ResponseWriter) bool // false: answer the team state
		post        func(http.ResponseWriter)
		exit        int
		posts       int
		say         []string
		saynot      string
		closed      bool // aicrewd does not listen
		unconfirmed bool
	}{
		"a healthy session": {heard: start.Add(time.Minute), post: ended, posts: 1,
			say: []string{"started 2026-12-26T18:04:30Z, last heard from 2026-12-26T18:05:30Z\n", "a launcher held this session"}, saynot: "was refused with session_active"},
		"a session nobody was heard from in": {heard: start, post: ended, posts: 1,
			say: []string{"not heard from since", "the session's token ends at most 8 hours after a lost launcher last renewed the session or entered;\n",
				"the member's service then enters at its next try, waiting at most 5 minutes between two, ", "if aicrewd is not older than this aicrew", "is started again by a person\n", "enters at its next try"}},
		"the answer is lost": {heard: start, post: func(http.ResponseWriter) { panic(http.ErrAbortHandler) }, exit: 1, posts: 1,
			say: []string{"aicrewd could not be reached", "aicrew: session s-1 may have ended or not\n", look}, saynot: "is ended"},
		"another session by then": {heard: start, post: func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(opapi.Error{Code: opapi.CodeRevisionConflict, Message: "the member now holds session s-2"})
		}, exit: 1, posts: 1, say: []string{"now holds session s-2", "aicrew: session s-1 had ended before, and the member entered again\n", look}, saynot: "is ended"},
		"a session never confirmed": {heard: start, unconfirmed: true, post: ended, posts: 1,
			say:    []string{"started 2026-12-26T18:04:30Z, its token never used (the member's next entry replaces such a session by itself)\n"},
			saynot: "without this command"},
		"another refusal": {heard: start, post: func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(opapi.Error{Code: opapi.CodeNotFound, Message: "no such session"})
		}, exit: 1, posts: 1, say: []string{"no such session"}, saynot: "look first"},
		"aicrewd away at the read": {state: func(http.ResponseWriter) bool { panic(http.ErrAbortHandler) }, exit: 1,
			say: []string{"aicrewd could not be reached"}, saynot: "ending session"},
		"aicrewd does not listen": {closed: true, exit: 1, say: []string{"aicrew: aicrewd could not be reached: "}, saynot: "ending session"},
	} {
		t.Run(name, func(t *testing.T) {
			posts := 0
			ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != opapi.MemberEndSessionPath {
					if c.state == nil || !c.state(w) {
						_ = json.NewEncoder(w).Encode(state(c.heard, c.unconfirmed))
					}
					return
				}
				posts++
				raw, _ := io.ReadAll(r.Body)
				if string(raw) != `{"team_id":"team-1","agent_id":"id-1","session_id":"s-1"}` {
					t.Errorf("sent %s", raw)
				}
				c.post(w)
			}))
			ts.StartTLS()
			defer ts.Close()
			sum := sha256.Sum256(ts.Certificate().RawSubjectPublicKeyInfo)
			t.Setenv("AICREW_URL", ts.URL)
			t.Setenv("AICREW_TLS_TRUST_VALUE", "sha256-"+base64.StdEncoding.EncodeToString(sum[:]))
			if c.closed {
				ts.Close()
			}
			r := memberCLI(t, c.exit, "end-session", "-team", "team-1", "-agent", "w1")
			for _, want := range c.say {
				if !strings.Contains(r.stderr, want) {
					t.Errorf("not said: %q in\n%s", want, r.stderr)
				}
			}
			if c.saynot != "" && strings.Contains(r.stderr, c.saynot) {
				t.Errorf("said %q in\n%s", c.saynot, r.stderr)
			}
			if posts != c.posts || (c.exit != 0 && r.stdout != "") {
				t.Errorf("%d calls, want %d; stdout %q", posts, c.posts, r.stdout)
			}
		})
	}
}
