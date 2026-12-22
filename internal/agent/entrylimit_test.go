package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type proofOnly struct{ Aimem }

func (proofOnly) Proof(context.Context, string, string, string) (string, error) {
	return "receipt", nil
}

// entryStub is an aicrewd for the engine's real entry loop, on an injected
// clock that only its answers and the engine's sleeps move.
type entryStub struct {
	now, begin time.Time
	challenges int
	keys       []string // the key of each entry
	last       time.Duration
	// challenge and entry answer the nth request (from 1).
	challenge func(s *entryStub, n int) (int, string)
	entry     func(s *entryStub, n int) (int, string)
}

var errStubStop = errors.New("the test's stop: two hours of the engine's clock")

const (
	badGateway  = "<html>bad gateway</html>"
	unavailable = `{"code":"identity_unavailable","message":"m","retryable":true}`
	limited     = `{"code":"rate_limited","message":"m","retryable":true}`
	inProgress  = `{"code":"request_in_progress","message":"m","retryable":true}`
	badProof    = `{"code":"proof_invalid","message":"m"}`
	entered     = `{"access_token":"t","token_type":"Bearer","expires_in":60,"aimem_handle":"h","aimem_handle_expires_in":60,"session":{"id":"s-1"}}`
)

func always(status int, body string) func(*entryStub, int) (int, string) {
	return func(*entryStub, int) (int, string) { return status, body }
}

// aChallenge lives five minutes, as aicrewd's do.
func aChallenge(s *entryStub, n int) (int, string) {
	return 200, fmt.Sprintf(`{"challenge_id":"c-%d","hub_id":"h","service_id":"s","expires_at":%q}`, n, s.now.Add(5*time.Minute).Format(time.RFC3339))
}

func (s *entryStub) engine(t *testing.T, home string) *Engine {
	t.Helper()
	s.begin = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	s.now, s.challenges, s.keys = s.begin, 0, nil
	if s.challenge == nil {
		s.challenge = aChallenge
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.last = s.now.Sub(s.begin)
		var status int
		var body string
		if strings.HasSuffix(r.URL.Path, "/challenges") {
			s.challenges++
			status, body = s.challenge(s, s.challenges)
		} else {
			s.keys = append(s.keys, r.Header.Get("Idempotency-Key"))
			status, body = s.entry(s, len(s.keys))
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	clock := func() time.Time { return s.now }
	e, _ := nameEngine(t, home, "claude", nil)
	e.Aimem, e.Crew = proofOnly{}, &Crew{base: srv.URL, client: srv.Client(), now: clock}
	e.Now = clock
	e.Sleep = func(_ context.Context, d time.Duration) error {
		if s.now = s.now.Add(d); s.now.Sub(s.begin) > 2*time.Hour {
			return errStubStop
		}
		return nil
	}
	return e
}

func distinct(keys []string) int {
	m := map[string]bool{}
	for _, k := range keys {
		m[k] = true
	}
	return len(m)
}

// The entry's limit, through the real loop: what is still sent after it, and
// when the entry ends.
func TestEntryLimit(t *testing.T) {
	const minute = time.Minute
	later := func(d time.Duration, status int, body string) func(*entryStub, int) (int, string) {
		return func(s *entryStub, _ int) (int, string) { s.now = s.now.Add(d); return status, body }
	}
	first := func(status int, body string, then func(*entryStub, int) (int, string)) func(*entryStub, int) (int, string) {
		return func(s *entryStub, n int) (int, string) {
			if n == 1 {
				return status, body
			}
			return then(s, n)
		}
	}
	for _, tc := range []struct {
		name       string
		stub       entryStub
		last       time.Duration // when the last request was sent
		challenges int
		entries    int // -1: not counted
		keys       int
		ok, lost   bool
	}{
		{name: "no challenge", stub: entryStub{challenge: always(502, badGateway)}, last: minute, challenges: 4},
		{name: "every entry refused", stub: entryStub{entry: always(503, unavailable)}, last: minute, challenges: 1, entries: 4, keys: 1},
		{name: "every entry unanswered", stub: entryStub{entry: always(502, badGateway)}, last: 5 * minute, challenges: 1, entries: -1, keys: 1, lost: true},
		{name: "every entry in progress", stub: entryStub{entry: always(503, inProgress)}, last: 5 * minute, challenges: 1, entries: -1, keys: 1, lost: true},
		{name: "rate limited", stub: entryStub{entry: always(429, limited)}, last: minute, challenges: 1, entries: 4, keys: 1},
		{name: "unanswered, then refused", stub: entryStub{entry: first(502, badGateway, always(503, unavailable))}, last: minute, challenges: 1, entries: 4, keys: 1},
		{name: "unanswered, then rate limited", stub: entryStub{entry: first(502, badGateway, always(429, limited))}, last: 5 * minute, challenges: 1, entries: -1, keys: 1, lost: true},
		{name: "unanswered, then taken after the limit", stub: entryStub{entry: func(s *entryStub, _ int) (int, string) {
			if s.now.Sub(s.begin) < 3*minute {
				return 502, badGateway
			}
			return 200, entered
		}}, last: 190 * time.Second, challenges: 1, entries: -1, keys: 1, ok: true},
		{name: "an answer that comes after the limit", stub: entryStub{entry: later(2*minute, 200, entered)}, challenges: 1, entries: 1, keys: 1, ok: true},
		{name: "a proof refused after the limit", stub: entryStub{entry: later(2*minute, 400, badProof)}, challenges: 1, entries: 1, keys: 1},
		{name: "a proof refused before the limit", stub: entryStub{entry: first(400, badProof, always(200, entered))}, challenges: 1, entries: 2, keys: 2, ok: true},
		{name: "a challenge that comes after the limit", stub: entryStub{challenge: func(s *entryStub, n int) (int, string) {
			s.now = s.now.Add(2 * minute)
			return aChallenge(s, n)
		}}, challenges: 1},
		{name: "a challenge no longer valid after the limit", stub: entryStub{entry: later(2*minute, 400, `{"code":"challenge_invalid","message":"m"}`)}, challenges: 1, entries: 1, keys: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &tc.stub
			e := s.engine(t, t.TempDir())
			e.EntryLimit = joinEntryLimit
			err := e.enter(context.Background(), "")
			if s.last != tc.last || s.challenges != tc.challenges || distinct(s.keys) != tc.keys || (tc.entries >= 0 && len(s.keys) != tc.entries) {
				t.Fatalf("last request at %s, %d challenges, %d entries under %d keys: %v", s.last, s.challenges, len(s.keys), distinct(s.keys), err)
			}
			if tc.ok {
				if err != nil || e.SessionID() != "s-1" {
					t.Fatalf("the entry was not taken: %v", err)
				}
				return
			}
			var x *entryEnded
			if !errors.As(err, &x) || x.lost != tc.lost || (lostEntry(err) != "") != tc.lost {
				t.Fatalf("ended with %v (%+v)", err, x)
			}
		})
	}
}

// The launcher's engine has no limit: it asks on for a challenge, and uses
// each of its rounds for an entry that is always refused.
func TestLaunchersEntryHasNoLimit(t *testing.T) {
	s := &entryStub{challenge: always(502, badGateway)}
	if err := s.engine(t, t.TempDir()).enter(context.Background(), ""); !errors.Is(err, errStubStop) {
		t.Fatalf("no challenge: ended with %v", err)
	}
	s = &entryStub{entry: always(503, unavailable)}
	if err := s.engine(t, t.TempDir()).enter(context.Background(), ""); err == nil || s.challenges != entryRounds || s.last < 20*time.Minute {
		t.Fatalf("refused entries: %d challenges, the last request at %s: %v", s.challenges, s.last, err)
	}
}

// join and the skills' conversation enter under the limit. join goes on as
// before R5 and says why; both name the session a lost answer may leave,
// and only then.
func TestJoinEntryEndsAtItsLimit(t *testing.T) {
	for _, tc := range []struct {
		name string
		stub entryStub
		lost bool
	}{
		{name: "no challenge", stub: entryStub{challenge: always(502, badGateway)}},
		{name: "every entry refused", stub: entryStub{entry: always(503, unavailable)}},
		{name: "every entry unanswered", stub: entryStub{entry: always(502, badGateway)}, lost: true},
	} {
		for _, installed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, skills %v", tc.name, installed), func(t *testing.T) {
				env := setupJoin(t)
				r := &skillsRun{supports: true, installedOK: installed, projects: []string{"alpha"}}
				r.open = func(ctx context.Context, home string) (Conversation, error) {
					s := tc.stub
					e := s.engine(t, home)
					return enterConversation(ctx, home, "", e, e.Crew.(SessionReader))
				}
				rep := env.joinSkills(t, r)
				said := rep.Instruction
				if installed {
					said = rep.HubName.ReportLine()
					if rep.Status != JoinReady || rep.HubName.State != JoinNameNotEntered {
						t.Fatalf("join %s/%s, hub name %+v", rep.Status, rep.Reason, rep.HubName)
					}
				} else if rep.Reason != SkillsConversation {
					t.Fatalf("join %s/%s", rep.Status, rep.Reason)
				}
				if !strings.Contains(said, "the entry was not made within 1m0s: ") || !strings.Contains(said, joinRerun(env.opts().Home)) ||
					strings.Contains(said, "it holds a session this home does not record") != tc.lost {
					t.Fatalf("said %q", said)
				}
			})
		}
	}
}
