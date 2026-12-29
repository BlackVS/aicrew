package agent

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"
)

// putContact writes c as this version's launcher writes a line, without the
// writer's rules: also a combination that it never writes.
func putContact(t *testing.T, home string, c Contact) {
	t.Helper()
	c.Version = 1
	raw, err := c.file()
	if err != nil {
		t.Fatal(err)
	}
	rawContact(t, home, string(raw))
}

// shape names c's fields beside its outcome and request.
func shape(c Contact) string {
	var parts []string
	if c.Session != "" {
		parts = append(parts, "session")
	}
	if !c.Due.IsZero() {
		parts = append(parts, "due")
	}
	return strings.Join(append(parts, c.Code+c.Cause), " ")
}

// written is what the launcher writes, by outcome and request: 18 of the 28
// cells. a_code stands for every code that the launcher does not act on.
var written = map[string][]string{
	"entered entry":     {"session due "},
	"entered resume":    {"session due "},
	"refreshed refresh": {"session due "},
	"left leave":        {"session "},
	"ended resume":      {"session context_stale"},
	"ended leave":       {"session context_stale"},
	"refused entry":     {"a_code", "context_stale"},
	"refused resume":    {"session a_code"},
	"refused refresh":   {"session a_code"},
	"refused leave":     {"session a_code"},
	"retrying entry":    {"", "a_code", "context_stale"},
	"retrying resume":   {"session ", "session a_code", "session context_stale"},
	"retrying refresh":  {"session ", "session a_code"},
	"retrying leave":    {"session ", "session a_code", "session context_stale"},
	"local entry":       {"aimem_proof", "request", "session aimem_binding"},
	"local resume":      {"session aimem_proof", "session aimem_binding", "session request"},
	"local refresh":     {"session aimem_handle", "session request"},
	"local leave":       {"session request"},
}

// unreadable wants check to say that the record cannot be read, with its
// path and nothing of its content.
func unreadable(t *testing.T, home string, now time.Time) {
	t.Helper()
	r := entryReport(home, testDoc(t, "a1", "t1"), now)
	if r.Status != JoinEntryUnknown || r.Outcome != entryUnreadable || r.At != nil {
		t.Fatalf("check says %s/%s: %s", r.Status, r.Outcome, r.Line)
	}
	want := "the record of the last contact, " + contactPath(home) + ", cannot be read; to ask aicrewd, "
	if !strings.HasPrefix(r.Line, want) {
		t.Fatalf("the line is not the path alone: %s", r.Line)
	}
}

// Every combination of the record's fields, by outcome and request: one the
// launcher writes goes through its writer and is read back as it is; every
// other is not written, and is unreadable in a file of the launcher's form.
func TestContactCombinations(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 123456700, time.UTC)
	cells, seen := 0, 0
	for _, outcome := range []string{contactEntered, contactRefreshed, contactLeft, contactEnded, contactRefused, contactRetrying, contactLocal} {
		for _, request := range []string{askEntry, askResume, askRefresh, askLeave} {
			cell := outcome + " " + request
			cells++
			seen += len(written[cell])
			t.Run(cell, func(t *testing.T) {
				home, found := t.TempDir(), 0
				for _, session := range []string{"", "s1"} {
					for _, code := range []string{"", "a_code", "context_stale", "invalid_token"} {
						for _, cause := range []string{"", causeProof, causeBinding, causeHandle, causeRequest} {
							for _, due := range []time.Time{{}, now.Add(10 * time.Minute)} {
								c := Contact{Version: 1, At: now, Outcome: outcome, Request: request, Session: session, Code: code, Cause: cause, Due: due}
								if code != "" && cause != "" || !slices.Contains(written[cell], shape(c)) {
									putContact(t, home, c)
									unreadable(t, home, now)
									if err := saveContact(home, "", time.Time{}, func() time.Time { return now }, c); err == nil {
										t.Fatalf("written: %+v", c)
									}
									continue
								}
								found++
								e := (&entryStub{}).engine(t, home)
								e.Now = func() time.Time { return now }
								e.handleAt, e.handleEnd, e.tokenEnds = now, now.Add(15*time.Minute), now.Add(8*time.Hour)
								line := c
								line.Version, line.At, line.Due = 0, time.Time{}, time.Time{}
								e.contact(line)
								if e.lastUnrecorded != nil {
									t.Fatalf("%q is not written: %v", shape(c), e.lastUnrecorded)
								}
								if got := lastContact(t, home); got != c {
									t.Fatalf("read back %+v, want %+v", got, c)
								}
							}
						}
					}
				}
				if found != len(written[cell]) {
					t.Fatalf("%d combinations tried, want %d", found, len(written[cell]))
				}
			})
		}
	}
	if cells != 28 || len(written) != 18 || seen != 31 {
		t.Fatalf("%d cells, %d written, with %d combinations", cells, len(written), seen)
	}
}

// The record's values and spellings: one change each to a file that is read.
func TestContactSpellings(t *testing.T) {
	at := time.Date(2026, 12, 27, 10, 0, 0, 500_000_000, time.UTC)
	home := t.TempDir()
	file := func(c Contact) string {
		c.Version, c.At = 1, at
		raw, err := c.file()
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	in := file(Contact{Outcome: contactEntered, Request: askEntry, Session: "s1", Due: at.Add(10 * time.Minute)})
	refused := file(Contact{Outcome: contactRefused, Request: askEntry, Code: "secret_word"})
	proof := file(Contact{Outcome: contactLocal, Request: askEntry, Cause: causeProof})
	due := func(d time.Duration) string {
		return file(Contact{Outcome: contactEntered, Request: askEntry, Session: "s1", Due: at.Add(d)})
	}
	for _, tc := range []struct {
		name           string
		file, old, new string
	}{
		{"another version", in, `"version": 1`, `"version": 2`},
		{"no version", in, "  \"version\": 1,\n", ""},
		{"a version in quotes", in, `"version": 1`, `"version": "1"`},
		{"a version with a fraction", in, `"version": 1`, `"version": 1.0`},
		{"no time", refused, "  \"at\": \"2026-12-27T10:00:00.5Z\",\n", ""},
		{"an empty time", refused, `"2026-12-27T10:00:00.5Z"`, `""`},
		{"a zero time", refused, `2026-12-27T10:00:00.5Z`, `0001-01-01T00:00:00Z`},
		{"not a time", refused, `2026-12-27T10:00:00.5Z`, `yesterday`},
		{"a time with an offset", refused, `2026-12-27T10:00:00.5Z`, `2026-12-27T12:00:00.5+02:00`},
		{"a time with a zero offset", refused, `2026-12-27T10:00:00.5Z`, `2026-12-27T10:00:00.5+00:00`},
		{"a time with a longer fraction", refused, `10:00:00.5Z`, `10:00:00.500Z`},
		{"no next contact", in, ",\n  \"due\": \"2026-12-27T10:10:00.5Z\"", ""},
		{"a next contact with an offset", in, `2026-12-27T10:10:00.5Z`, `2026-12-27T12:10:00.5+02:00`},
		{"an empty next contact", in, `"2026-12-27T10:10:00.5Z"`, `""`},
		{"an unknown outcome", refused, `"refused"`, `"lost"`},
		{"an outcome in another case", refused, `"refused"`, `"Refused"`},
		{"an empty outcome", refused, `"refused"`, `""`},
		{"no outcome", refused, "  \"outcome\": \"refused\",\n", ""},
		{"an unknown request", refused, `"entry"`, `"walk"`},
		{"an empty request", refused, `"entry"`, `""`},
		{"no request", refused, `"request": "entry",` + "\n  ", ""},
		{"an unknown cause", proof, causeProof, "aimem_other"},
		{"an empty cause", proof, causeProof, ""},
		{"no cause", proof, ",\n  \"cause\": \"aimem_proof\"", ""},
		{"a session in another form", in, `"s1"`, `"s 1"`},
		{"a session that is too long", in, `"s1"`, `"` + strings.Repeat("s", 65) + `"`},
		{"an empty session", in, `"s1"`, `""`},
		{"an empty session where none belongs", refused, `"entry",`, `"entry",` + "\n  \"session\": \"\","},
		{"a code in another form", refused, "secret_word", "Secret word"},
		{"a code that is too long", refused, "secret_word", strings.Repeat("a", 65)},
		{"an empty code", refused, "secret_word", ""},
		{"an escaped code", refused, "secret_word", `secret\u005fword`},
		{"an empty code where none belongs", in, `"s1",`, `"s1",` + "\n  \"code\": \"\","},
		{"a field twice", refused, `"code"`, `"code": "secret_word",` + "\n  " + `"code"`},
		{"an unknown field", refused, `"code"`, `"more": "secret_word",` + "\n  " + `"code"`},
		{"a field name in another case", refused, `"code"`, `"Code"`},
		{"a null field", refused, `"code"`, `"cause": null,` + "\n  " + `"code"`},
		{"another order", refused, `"outcome": "refused",` + "\n  " + `"request": "entry"`, `"request": "entry",` + "\n  " + `"outcome": "refused"`},
		{"another space", refused, `"code": `, `"code":  `},
		{"line ends of Windows", refused, "\n", "\r\n"},
		{"no line feed at the end", refused, "}\n", "}"},
		{"a second line feed at the end", refused, "}\n", "}\n\n"},
		{"a second object", refused, "}\n", "}\n{}\n"},
		{"a byte order mark", refused, "{", "\ufeff{"},
		{"cut", refused, "}\n", ""},
		{"null", refused, refused, "null\n"},
		{"empty", refused, refused, ""},
		{"over the file's bound", refused, "}\n", "}" + strings.Repeat(" ", maxContactFile) + "\n"},
		{"the next contact at the bound's end, less a nanosecond", due(refreshFloor - time.Nanosecond), "", ""},
		{"the next contact over a day ahead, by a nanosecond", due(maxDue + time.Nanosecond), "", ""},
		{"the next contact at the same time", due(0), "", ""},
		{"the next contact before", due(-time.Minute), "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := tc.file
			if tc.old != "" {
				rawContact(t, home, raw)
				if _, _, _, found, err := readContact(home); err != nil || !found {
					t.Fatalf("before the change: %v", err)
				}
				if raw = strings.ReplaceAll(raw, tc.old, tc.new); raw == tc.file {
					t.Fatal("nothing is changed")
				}
			}
			rawContact(t, home, raw)
			unreadable(t, home, at.Add(time.Minute))
			// The next write replaces it.
			next := Contact{At: at.Add(time.Second), Outcome: contactLeft, Request: askLeave, Session: "s1"}
			if err := saveContact(home, "", time.Time{}, func() time.Time { return next.At }, next); err != nil {
				t.Fatal(err)
			}
			if got := lastContact(t, home); got.Outcome != contactLeft {
				t.Fatalf("after the next write: %+v", got)
			}
		})
	}
	for name, d := range map[string]time.Duration{"90 seconds ahead": 90 * time.Second, "a day ahead": 24 * time.Hour} {
		rawContact(t, home, due(d))
		if c := lastContact(t, home); c.Due.Sub(c.At) != d {
			t.Errorf("%s: read %+v", name, c)
		}
	}
	// A code that aicrewd sent in another form is stored as one of this form.
	rawContact(t, home, file(Contact{Outcome: contactRefused, Request: askEntry, Code: malformedCode}))
	if c := lastContact(t, home); c.Code != malformedCode {
		t.Errorf("read %+v", c)
	}
}

// setForward is t on a clock that was set forward by d since the times read
// before it: the wall clock's time is d ahead, and the process's running
// time, which Go keeps beside it, is not.
func setForward(t *testing.T, at time.Time, d time.Duration) time.Time {
	t.Helper()
	was, to := at, at.Add(d)
	(*struct {
		wall uint64
		ext  int64
		loc  *time.Location
	})(unsafe.Pointer(&to)).ext -= int64(d)
	if to.Sub(was) != 0 || !to.Round(0).Equal(was.Round(0).Add(d)) {
		t.Fatalf("Go's time has another layout: %s after %s", to.Sub(was), was)
	}
	return to
}

// The host's clock is set, forward or back, between aicrewd's answer and the
// write of it. The line has the new clock's time, and the next contact is as
// far from it as the launcher waits.
func TestContactOverASetClock(t *testing.T) {
	for _, step := range []time.Duration{time.Hour, 48 * time.Hour, -time.Hour, -48 * time.Hour, 0} {
		t.Run(step.String(), func(t *testing.T) {
			answered := time.Now()
			e := (&entryStub{}).engine(t, t.TempDir())
			e.handleAt, e.handleEnd, e.tokenEnds = answered, answered.Add(15*time.Minute), answered.Add(8*time.Hour)
			now := setForward(t, answered, step)
			e.Now = func() time.Time { return now }
			e.contact(Contact{Outcome: contactEntered, Request: askEntry, Session: "s1"})
			if e.lastUnrecorded != nil {
				t.Fatal(e.lastUnrecorded)
			}
			got := lastContact(t, e.Cfg.Home)
			if !got.At.Equal(answered.Round(0).Add(step)) || got.Due.Sub(got.At) != 10*time.Minute {
				t.Fatalf("recorded %s, the next contact %s; the clock was set from %s", got.At, got.Due, answered)
			}
		})
	}
}

// A leave that aicrewd answers with context_stale ends the session, as at a
// resume: the launcher's leave and join's.
func TestContactOfALeaveOfAnEndedSession(t *testing.T) {
	for name, leave := range map[string]func(*Engine) error{
		"the launcher's": func(e *Engine) error { return e.Leave(context.Background()) },
		"join's":         func(e *Engine) error { return joinLeave(e)(context.Background()) },
	} {
		t.Run(name, func(t *testing.T) {
			c := setupCrew(t)
			e := c.engine(t)
			if err := e.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			e.Crew = &failingCrew{Crew: e.Crew.(*Crew), at: "leave", errs: []error{&Refusal{Status: 403, Code: "context_stale"}}}
			if err := leave(e); codeOf(err) != "context_stale" {
				t.Fatalf("the leave: %v", err)
			}
			if got := lastContact(t, c.cfg.Home); got.Outcome != contactEnded || got.Request != askLeave || got.Session != e.SessionID() {
				t.Fatalf("recorded %+v", got)
			}
			c.says(t, JoinNotInSession, contactEnded)
		})
	}
}

// A record's path that is not a regular file is not read, also a link to a
// file that is a record.
func TestContactNotARegularFile(t *testing.T) {
	at := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	t.Run("a directory", func(t *testing.T) {
		home := t.TempDir()
		if err := os.MkdirAll(contactPath(home), 0o700); err != nil {
			t.Fatal(err)
		}
		unreadable(t, home, at)
	})
	t.Run("a link to a record", func(t *testing.T) {
		home, other := t.TempDir(), t.TempDir()
		putContact(t, other, Contact{At: at, Outcome: contactLeft, Request: askLeave, Session: "s1"})
		if err := os.MkdirAll(filepath.Dir(contactPath(home)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(contactPath(other), contactPath(home)); err != nil {
			t.Skip("this account cannot make a symbolic link:", err)
		}
		unreadable(t, home, at)
	})
}
