package agent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// check's report of the hub name, one row of task R5's table d each.
func TestHubNameReport(t *testing.T) {
	at := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	named := HubNameRecord{At: at, Name: "worker.crew", Address: "hub:worker.crew"}
	with := func(f func(*HubNameRecord)) *HubNameRecord { r := named; f(&r); return &r }
	for _, tc := range []struct {
		name     string
		rec      *HubNameRecord
		raw      string
		keyFile  bool
		keyDir   bool
		settings string
		state    string
		lines    []string
	}{
		{name: "no record", state: HubNamePending,
			lines: []string{"no hub name yet: the member's next start or `aicrew-agent join` ensures it"}},
		{name: "keyed and bound", rec: with(func(r *HubNameRecord) { r.Key = keyMade; r.BoundAt = &at }), keyFile: true,
			settings: denyBoth, state: HubNameNamed, lines: []string{"hub:worker.crew (recorded 2026-12-21T10:00:00Z)",
				"key file present", "the last binding step succeeded at 2026-12-21T10:00:00Z"}},
		{name: "waiting for the rule", rec: with(func(r *HubNameRecord) {
			r.Key, r.KeyDetail = keyWaiting, "the home's deny rule for the key files is absent"
		}), state: HubNameNamed, lines: []string{"hub:worker.crew (recorded 2026-12-21T10:00:00Z)", "no key file",
			"at the last ensure the key waited: the home's deny rule for the key files is absent"}},
		{name: "the binding failed", rec: with(func(r *HubNameRecord) { r.Key, r.BindError = keyKept, "aimem: refused" }), keyFile: true,
			state: HubNameNamed, lines: []string{"hub:worker.crew (recorded 2026-12-21T10:00:00Z)", "key file present",
				"the last binding step failed: aimem: refused"}},
		{name: "the key failed", rec: with(func(r *HubNameRecord) { r.Key, r.KeyDetail = keyFailed, "aimem: refused" }),
			state: HubNameNamed, lines: []string{"hub:worker.crew (recorded 2026-12-21T10:00:00Z)", "no key file",
				"the last key step failed: aimem: refused"}},
		{name: "opencode", rec: with(func(r *HubNameRecord) { r.Key = keyNotClient }), state: HubNameNamed,
			lines: []string{"hub:worker.crew (recorded 2026-12-21T10:00:00Z)", "no key file",
				"no key or binding: the home's deny rules do not bind this client's tools"}},
		{name: "the key file a directory", rec: with(func(r *HubNameRecord) { r.Key = keyNotRegular }), keyDir: true,
			state: HubNameNamed, lines: []string{"hub:worker.crew (recorded 2026-12-21T10:00:00Z)", "KEYDIR"}},
		{name: "a definitive refusal", rec: &HubNameRecord{At: at, Code: "team_names_no_credential", NextAction: "move the binding"},
			state: HubNameNone, lines: []string{"no hub name: team_names_no_credential (move the binding)"}},
		{name: "a retryable refusal", rec: &HubNameRecord{At: at, Code: "name_outcome_unknown", NextAction: "repeat"},
			state: HubNamePending, lines: []string{"no hub name yet: name_outcome_unknown (repeat); the next start or resume tries again"}},
		{name: "a half-written record", raw: `{"version":1,"at":"2026-12-21T10:00:00Z","name":"wor`, state: HubNameUnreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if tc.settings != "" {
				writeSettings(t, home, tc.settings)
			}
			if tc.rec != nil {
				if err := SaveHubNameRecord(home, *tc.rec); err != nil {
					t.Fatal(err)
				}
			}
			if tc.raw != "" {
				if err := os.MkdirAll(filepath.Join(home, "state"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(hubNameRecordPath(home), []byte(tc.raw), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.keyFile {
				k := NameKeyFile(home, "worker.crew")
				if err := os.MkdirAll(filepath.Dir(k), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(k, []byte("SECRET-KEY"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.keyDir {
				k := NameKeyFile(home, "worker.crew")
				if err := os.MkdirAll(k, 0o700); err != nil {
					t.Fatal(err)
				}
				for i, l := range tc.lines {
					if l == "KEYDIR" {
						tc.lines[i] = "the key file " + k + " is not a regular file"
					}
				}
			}
			r := hubNameReport(home)
			if r.State != tc.state {
				t.Fatalf("state %s, want %s: %q", r.State, tc.state, r.Lines)
			}
			all := strings.Join(r.Lines, "\n")
			if strings.Contains(all, "SECRET-KEY") || strings.Contains(all, `"wor`) {
				t.Fatalf("a line repeats a file's content: %q", r.Lines)
			}
			if tc.state == HubNameUnreadable {
				if len(r.Lines) != 1 || !strings.Contains(r.Lines[0], "cannot be read") {
					t.Fatalf("lines %q", r.Lines)
				}
				return
			}
			if strings.Join(r.Lines, "\n") != strings.Join(tc.lines, "\n") {
				t.Fatalf("lines\n%s\nwant\n%s", all, strings.Join(tc.lines, "\n"))
			}
		})
	}
}

// A refusal's text from aicrewd reaches check as one bounded line.
func TestHubNameReportBoundsTheRefusal(t *testing.T) {
	home := t.TempDir()
	long := "line one\nline two\x1b[2J" + strings.Repeat("x", 2000)
	if err := SaveHubNameRecord(home, HubNameRecord{At: time.Now(), Code: "rate_limited", NextAction: long}); err != nil {
		t.Fatal(err)
	}
	r := hubNameReport(home)
	if len(r.Lines) != 1 || strings.ContainsAny(r.Lines[0], "\n\x1b") || len(r.Lines[0]) > 2*maxRecordText {
		t.Fatalf("lines %q", r.Lines)
	}
}

// An answer of aicrewd, or of a proxy before it, that holds no usable code
// is recorded by its HTTP status, so check says that the name was not
// ensured and why, never that the record cannot be read. The answers go
// through the real client, the ensure, the record and check's section.
func TestAnAnswerWithoutACodeReachesCheck(t *testing.T) {
	const again = " (the next start or resume ensures it again); the next start or resume tries again"
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"a proxy's page", 502, "<html>bad gateway</html>", "http_502" + again},
		{"an empty answer", 500, "", "http_500" + again},
		{"JSON without a code", 503, `{"error":"x"}`, "http_503" + again},
		{"a plain 404, which is not aicrewd's not_found", 404, "404 page not found\n", "http_404" + again},
		{"a redirect", 302, "", "http_302" + again},
		{"a code of control characters", 409, `{"code":"\n\u0007","message":"m"}`, "http_409" + again},
		{"not_found with a control character", 503, `{"code":"not_\nfound","message":"m","retryable":true}`, "http_503" + again},
		{"a definitive code, a control character at its end", 409, `{"code":"team_names_unsupported\u0007","message":"m"}`, "http_409" + again},
		{"a code the bound would cut", 409, `{"code":"` + strings.Repeat("x", maxRecordText+1) + `","message":"m"}`, "http_409" + again},
		{"a code of spaces", 409, `{"code":"  ","message":"m"}`, "http_409" + again},
		{"no usable code, with a step of its own", 409, `{"code":" ","message":"m","next_action":"do this"}`,
			"http_409 (do this); the next start or resume tries again"},
		{"a code of its own", 429, `{"code":"rate_limited","message":"m","next_action":"wait"}`,
			"rate_limited (wait); the next start or resume tries again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			home := t.TempDir()
			e, _ := nameEngine(t, home, "claude", nil)
			e.Crew = &Crew{base: srv.URL, client: srv.Client()}
			if _, ok := e.ensureName(context.Background()); !ok {
				t.Fatal("no ensure was asked")
			}
			r := hubNameReport(home)
			if r.State != HubNamePending || len(r.Lines) != 1 || r.Lines[0] != "no hub name yet: "+tc.want {
				t.Fatalf("check says %s %q", r.State, r.Lines)
			}
		})
	}
	// No answer at all, and a refusal made without a code and a status.
	for _, err := range []error{&TransportError{Err: errors.New("timeout")}, &Refusal{}} {
		home := t.TempDir()
		e, _ := nameEngine(t, home, "claude", nil)
		e.Crew = &fakeNamer{err: err}
		e.ensureName(context.Background())
		if r := hubNameReport(home); len(r.Lines) != 1 || r.Lines[0] != "no hub name yet: no_answer"+again {
			t.Fatalf("check says %q", r.Lines)
		}
	}
}
