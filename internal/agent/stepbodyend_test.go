package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/bodykeys"
)

// unreadBodies are an offer's body in which something that could end the
// walk of its keys stands before a repeated task, or that is no single
// object. good is the body without either.
func unreadBodies(good string) map[string]string {
	in := func(more string) string { return `{` + more + `,` + good[1:] }
	twice := func(more string) string { return in(more + `,"task":{"task_id":"other"}`) }
	deep := func(n int) string { return `"x":` + strings.Repeat("[", n) + strings.Repeat("]", n) }
	return map[string]string{
		"1 a second object":                 `{"task":{"task_id":"other"}} ` + good,
		"1 a second object, after":          good + ` {"task":{"task_id":"other"}}`,
		"1 text after":                      good + ` and more`,
		"2 nested past the bound, repeat":   twice(deep(10001)),
		"2 nested past the bound":           in(deep(10001)),
		"2 nested below the bound, repeat":  twice(deep(9000)),
		"3 keys of two bad bytes":           in("\"t\xffsk\":{\"task_id\":\"a\"},\"t\xfesk\":{\"task_id\":\"b\"}"),
		"3 a bad byte beside task":          in("\"t\xffsk\":{\"task_id\":\"a\"}"),
		"4 a byte order mark":               "\ufeff" + good,
		"4 a byte order mark, repeat":       "\ufeff" + twice(`"x":1`),
		"4 a raw NUL in a key, repeat":      twice("\"x\x00\":1"),
		"4 an escaped NUL in a key":         in(`"x\u0000":1`),
		"5 a number of 400 digits, repeat":  twice(`"x":` + strings.Repeat("9", 400)),
		"5 minus zero, repeat":              twice(`"x":-0`),
		"5 the revision -0, then its value": in(`"expected_revision":-0`),
		"6 a list of the body":              `[` + good + `]`,
		"6 a list with a repeat":            `[` + twice(`"x":1`) + `]`,
		"6 a string":                        `"task"`,
		"cut":                               good[:len(good)-1],
		"only spaces":                       "  ",
	}
}

// Whatever ends the walk of a body's keys, no body whose keys were not all
// seen goes on: the launcher refuses each, handed over directly and as a raw
// line on its socket, and reads, records and sends nothing.
func TestAnOfferWhoseKeysAreNotAllReadGoesNowhere(t *testing.T) {
	srv, _ := closeServer(t)
	defer closes(t, srv)
	crew := &silentCrew{}
	srv.driver.Crew, srv.driver.Aimem, srv.local = crew, crew, crew
	good := stepBodies["offer"]
	idle := func(name string) {
		t.Helper()
		if sent := crew.take(); len(sent) != 0 {
			t.Errorf("%s: the launcher sent %.200q", name, sent)
		}
		if p, err := srv.driver.Pending(); err != nil || len(p) != 0 {
			t.Errorf("%s: recorded %v %v", name, p, err)
		}
	}
	for name, body := range unreadBodies(good) {
		ans := srv.Do(context.Background(), StepCall{Op: "offer", Body: json.RawMessage(body)})
		if ans.OK || ans.Status != StepRefused || ans.Error == nil || ans.Error.Code != "invalid_request" {
			t.Errorf("%s: %+v", name, ans)
			continue
		}
		if !json.Valid([]byte(body)) && ans.Error.Message != "The request is malformed." {
			t.Errorf("%s: %q, want the plain refusal", name, ans.Error.Message)
		}
		idle(name)
		conn := dialStep(t, srv)
		conn.SetDeadline(time.Now().Add(hangGuard))
		go io.WriteString(conn, `{"version":1,"op":"offer","body":`+body+"}\n")
		line, err := bufio.NewReader(conn).ReadBytes('\n')
		ans = StepAnswer{}
		if err != nil || json.Unmarshal(line, &ans) != nil || ans.OK || ans.Status != StepRefused || ans.Error.Code != "invalid_request" {
			t.Errorf("%s, on the socket: %v %s", name, err, line)
			continue
		}
		idle(name)
	}
	// A request past the size bound is not read to its end, with a repeated
	// field or without one.
	long := `"x":"` + strings.Repeat("a", maxStepRequest) + `",` + good[1:]
	for name, body := range map[string]string{"past the bound": `{` + long, "past the bound, repeat": `{"task":{},` + long} {
		conn := dialStep(t, srv)
		conn.SetDeadline(time.Now().Add(hangGuard))
		go io.WriteString(conn, `{"version":1,"op":"offer","body":`+body+"}\n")
		// The launcher closes with a part of the request unread, so a system
		// may reset the connection instead of handing over the answer.
		var ans StepAnswer
		if err := json.NewDecoder(conn).Decode(&ans); errors.Is(err, os.ErrDeadlineExceeded) || (err == nil &&
			(ans.Status != StepRefused || ans.Error == nil || ans.Error.Message != "The request could not be read.")) {
			t.Errorf("%s: %+v %v", name, ans, err)
		}
		idle(name)
	}
	if ans, refused := RefuseBody("offer", []byte(good)); refused {
		t.Fatalf("the plain body: %+v", ans)
	}
	if ans, _ := RefuseBody("offer", []byte(good+` {}`)); ans.Error == nil || ans.Error.Message == bodykeys.Message {
		t.Fatalf("a second value: %+v", ans)
	}
}
