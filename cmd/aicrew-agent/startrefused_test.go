package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/agent"
)

// boundAimem stands in for the home's aimem: it proves and binds.
type boundAimem struct{}

func (boundAimem) Proof(context.Context, string, string, string) (string, error) {
	return "amr1_x", nil
}
func (boundAimem) Open(context.Context, string, string, string, string) (string, error) {
	return "/aimem/s.json", nil
}
func (boundAimem) Refresh(context.Context, string, string) error        { return nil }
func (boundAimem) Close(context.Context, string) error                  { return nil }
func (boundAimem) Status(context.Context, string) (string, bool, error) { return "", false, nil }

// stopAtSuccess ends the command once it has reported its success.
type stopAtSuccess struct {
	bytes.Buffer
	stop context.CancelFunc
}

func (w *stopAtSuccess) Write(b []byte) (int, error) {
	n, err := w.Buffer.Write(b)
	if strings.Contains(w.String(), "AIMEM_TEAM_SESSION=") {
		w.stop()
	}
	return n, err
}

// A coordinator's `session start` whose confirming request got no answer and
// whose session was then replaced: the open attempts' request is refused for
// its token, so the command prints no success line and fails. The same
// request failing in another way changes nothing.
func TestSessionStartOfAReplacedCoordinator(t *testing.T) {
	for _, tc := range []struct {
		code string
		ok   bool
	}{{"invalid_token", false}, {"identity_unavailable", true}} {
		t.Run(tc.code, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/crew/challenges":
					fmt.Fprintf(w, `{"challenge_id": "ch", "hub_id": "hub", "service_id": "svc", "expires_at": %q}`,
						time.Now().Add(5*time.Minute).UTC().Format(time.RFC3339))
				case "/v1/crew/token":
					io.WriteString(w, `{"access_token": "ast1_x", "token_type": "Bearer", "expires_in": 28800, "session": {"id": "sess-1",
						"team_id": "team-1", "role": "coordinator", "generation": "1"}, "aimem_handle": "acs1_x", "aimem_handle_expires_in": 900}`)
				case "/v1/crew/attempts":
					w.WriteHeader(http.StatusUnauthorized)
					fmt.Fprintf(w, `{"code": %q, "message": "refused", "next_action": "do it"}`, tc.code)
				case "/v1/crew/session/leave":
					io.WriteString(w, `{"id": "sess-1"}`)
				default: // the confirming request: no answer of aicrewd's
					w.WriteHeader(http.StatusBadGateway)
				}
			}))
			defer srv.Close()
			sum := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
			home := t.TempDir()
			doc := fmt.Sprintf(`{"clients": ["claude"], "aicrew": {"url": %q, "tls_trust_mode": "spki_sha256", "tls_trust_value": "sha256-%s",
				"agent_id": "agent-1", "team_id": "team-1", "aimem_command": "aimem-not-installed-here", "aimem_hub": "main"}}`,
				srv.URL, base64.StdEncoding.EncodeToString(sum[:]))
			if err := os.WriteFile(filepath.Join(home, "agent.json"), []byte(doc), 0o600); err != nil {
				t.Fatal(err)
			}
			build := func(cfg agent.Config, log *slog.Logger) (*agent.Engine, error) {
				crew, err := agent.NewCrew(cfg, nil)
				if err != nil {
					return nil, err
				}
				e := agent.NewEngine(cfg, crew, boundAimem{}, log)
				sleep := e.Sleep
				e.Sleep = func(ctx context.Context, d time.Duration) error { return sleep(ctx, min(d, time.Millisecond)) }
				return e, nil
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			out := &stopAtSuccess{stop: cancel}
			var errb bytes.Buffer
			code := run(ctx, []string{"session", "start", "-home", home}, out, &errb, build, noEnv)
			said := strings.Contains(out.String(), "AIMEM_TEAM_SESSION=")
			if said != tc.ok || (code == exitOK) != tc.ok {
				t.Fatalf("exit %d, success reported %v\n%s%s", code, said, out.String(), errb.String())
			}
			if !strings.Contains(errb.String(), "open attempts could not be read") {
				t.Fatalf("the test did not reach the open attempts:\n%s", errb.String())
			}
		})
	}
}
