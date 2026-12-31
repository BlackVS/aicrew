package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/optoken"
)

// hangGuard is the one time limit of this package's tests: only a hang
// reaches it.
const hangGuard = 300 * time.Second

func esc(id, question string) opapi.Escalation {
	return opapi.Escalation{ID: id, TeamID: "team-1", Category: "scope", Urgency: "now", Question: question,
		Task: opapi.EscalationTask{ProjectID: "aicrew", TaskID: "task-" + id}}
}

// lister answers each read from reads in turn, repeating the last one.
func lister(reads ...func() ([]opapi.Escalation, error)) (func(context.Context) ([]opapi.Escalation, error), *int) {
	n := 0
	return func(context.Context) ([]opapi.Escalation, error) {
		i := min(n, len(reads)-1)
		n++
		return reads[i]()
	}, &n
}

func openList(es ...opapi.Escalation) func() ([]opapi.Escalation, error) {
	return func() ([]opapi.Escalation, error) { return es, nil }
}

func runWait(t *testing.T, list func(context.Context) ([]opapi.Escalation, error), seen string) (int, string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	var out, errb bytes.Buffer
	code := waitEscalations(ctx, list, seen, true, time.Millisecond, &out, &errb)
	return code, out.String(), errb.String()
}

// A new escalation returns at once, a seen one never again, and the next
// new one returns while the seen one stays open; lines are oldest first.
func TestWaitTellsEachEscalationOnce(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "state", "escalations-seen.json")
	a, b, c := esc("aaaaaaaa-0001-7000-8000-000000000001", "first?"), esc("bbbbbbbb-0002", "second?"), esc("cccccccc-0003", "third?")

	list, _ := lister(openList(b, a)) // newest first, as the route answers
	code, out, errs := runWait(t, list, seen)
	if code != 0 || out != "escalation aaaaaaaa-0001 team team-1 task aicrew/task-aaaaaaaa-0001-7000-8000-000000000001 scope now: first?\n"+
		"escalation bbbbbbbb-0002 team team-1 task aicrew/task-bbbbbbbb-0002 scope now: second?\n" {
		t.Fatalf("first wait: %d %q %q", code, out, errs)
	}
	if fi, err := os.Stat(seen); err != nil || fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatalf("the seen set: %v %v", fi, err)
	}

	// Both seen and still open: the wait keeps reading until c appears.
	list, reads := lister(openList(b, a), openList(b, a), openList(c, b, a))
	code, out, _ = runWait(t, list, seen)
	if code != 0 || *reads != 3 || !strings.HasPrefix(out, "escalation cccccccc-0003 ") || strings.Count(out, "\n") != 1 {
		t.Fatalf("second wait: %d after %d reads, %q", code, *reads, out)
	}
}

// An answered escalation leaves the seen set; the set never holds an ID
// the route no longer lists as open.
func TestWaitDropsAnsweredFromSeen(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen.json")
	if err := writeSeenIDs(seen, []string{"old-answered", "still-open"}); err != nil {
		t.Fatal(err)
	}
	list, _ := lister(openList(esc("new-one", "q"), esc("still-open", "q")))
	if code, out, _ := runWait(t, list, seen); code != 0 || !strings.Contains(out, "new-one") || strings.Contains(out, "still-open") {
		t.Fatalf("wait: %d %q", code, out)
	}
	got, err := readSeenIDs(seen)
	if err != nil || strings.Join(got, ",") != "still-open,new-one" {
		t.Fatalf("seen set: %v %v", got, err)
	}
}

// A list at the route's bound may leave older open escalations out, so a
// seen ID absent from it stays in the set: it is not taken as answered and
// is not told again when it comes back into the list.
func TestWaitKeepsSeenBeyondTheBound(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen.json")
	if err := writeSeenIDs(seen, []string{"oldest-open"}); err != nil {
		t.Fatal(err)
	}
	full := make([]opapi.Escalation, waitListBound)
	for i := range full {
		full[i] = esc(fmt.Sprintf("newer-%03d", i), "q")
	}
	list, _ := lister(openList(full...))
	if code, out, _ := runWait(t, list, seen); code != 0 || strings.Count(out, "\n") != waitListBound || strings.Contains(out, "oldest-open") {
		t.Fatalf("wait: %d, %d lines", code, strings.Count(out, "\n"))
	}
	got, err := readSeenIDs(seen)
	if err != nil || len(got) != waitListBound+1 || got[0] != "oldest-open" {
		t.Fatalf("seen set: %d entries, first %v, %v", len(got), got[:1], err)
	}

	// The newest are answered; the oldest is listed again and not retold.
	list, reads := lister(openList(esc("oldest-open", "q")), openList(esc("later", "q"), esc("oldest-open", "q")))
	if code, out, _ := runWait(t, list, seen); code != 0 || *reads != 2 || !strings.HasPrefix(out, "escalation later ") || strings.Count(out, "\n") != 1 {
		t.Fatalf("second wait: %d after %d reads, %q", code, *reads, out)
	}
	if got, _ := readSeenIDs(seen); strings.Join(got, ",") != "oldest-open,later" {
		t.Fatalf("seen set after the answers: %v", got)
	}
}

// Failed reads are retried; five in a row end the wait with the error, and
// a success between them resets the count.
func TestWaitEndsAfterFiveFailures(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen.json")
	fail := func() ([]opapi.Escalation, error) { return nil, errors.New("connection refused") }

	list, reads := lister(fail, fail, fail, fail, fail)
	code, out, errs := runWait(t, list, seen)
	if code != 1 || *reads != 5 || out != "" || !strings.Contains(errs, "could not be read 5 times in a row: connection refused") {
		t.Fatalf("five failures: %d after %d reads, %q %q", code, *reads, out, errs)
	}

	list, reads = lister(fail, fail, fail, fail, openList(), fail, fail, fail, fail, openList(esc("late", "q")))
	if code, out, _ := runWait(t, list, seen); code != 0 || *reads != 10 || !strings.Contains(out, "late") {
		t.Fatalf("reset by a success: %d after %d reads, %q", code, *reads, out)
	}
}

// The coordinator's text is printed on one line, without terminal escapes.
func TestWaitLineIsClean(t *testing.T) {
	line := escalationLine(esc("dddddddd-0004", "merge\x1b[31m now?\nyes\tno"))
	if line != "escalation dddddddd-0004 team team-1 task aicrew/task-dddddddd-0004 scope now: merge now? yes no" {
		t.Fatalf("line: %q", line)
	}
	// Every field the coordinator gave is cleaned, not only the question.
	e := esc("eeeeeeee-0005", "q")
	e.Task.TaskID = "t-1\x1b]0;title\x07\nnext"
	if line := escalationLine(e); strings.ContainsAny(line, "\x1b\x07\n") {
		t.Fatalf("line: %q", line)
	}
}

// A seen set that is not JSON is refused with how to recover, never
// overwritten.
func TestWaitRefusesABrokenSeenSet(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen.json")
	os.WriteFile(seen, []byte("{not json"), 0o600)
	list, _ := lister(openList(esc("x", "q")))
	if code, out, errs := runWait(t, list, seen); code != 1 || out != "" || !strings.Contains(errs, "remove it to be told of every open escalation again") {
		t.Fatalf("broken set: %d %q %q", code, out, errs)
	}
	if b, _ := os.ReadFile(seen); string(b) != "{not json" {
		t.Fatalf("the broken set was changed: %q", b)
	}
}

// Through aicrewd: the flags are checked, and with a refused credential
// the wait ends after five reads instead of waiting for ever.
func TestEscalationsWaitCommand(t *testing.T) {
	serve(t)
	waitUnit = time.Millisecond
	t.Cleanup(func() { waitUnit = time.Second })
	call := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := run(context.Background(), args, &out, &errb)
		return code, out.String(), errb.String()
	}
	for _, args := range [][]string{{"escalations", "wait", "--interval", "14"}, {"escalations", "wait", "extra"},
		{"escalations", "wait", "--open"}} {
		if code, _, _ := call(args...); code != 2 {
			t.Fatalf("%v: exit %d, want 2", args, code)
		}
	}
	seen := filepath.Join(t.TempDir(), "seen.json")
	bad := filepath.Join(t.TempDir(), "bad.token")
	tok, err := optoken.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := optoken.Write(bad, tok); err != nil { // owner-only, and not the service's
		t.Fatal(err)
	}
	t.Setenv("AICREW_OPERATOR_TOKEN_FILE", bad)
	code, out, errs := call("escalations", "wait", "--interval", "15", "--seen", seen)
	if code != 1 || out != "" || !strings.Contains(errs, "5 times in a row") {
		t.Fatalf("refused credential: %d %q %q", code, out, errs)
	}
	if ids, err := readSeenIDs(seen); err != nil || len(ids) != 0 {
		t.Fatalf("a failed wait recorded %v %v", ids, err)
	}
}

// Two waits on one seen set: a wait left running by an ended session and
// the new session's wait. Only the newest records anything. The older one
// ends on its next read (exit 3) without taking the next escalation, and
// the newest is told of it. The test waits on these events, each for at
// most hangGuard, which only a hang reaches; a missed one fails with what
// each started wait returned.
func TestWaitLeftBehindEndsAndTakesNothing(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "state", "seen.json")
	var mu sync.Mutex
	var open []opapi.Escalation
	list := func(context.Context) ([]opapi.Escalation, error) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(open), nil
	}
	owner := func() string {
		f, _ := readSeen(context.Background(), newStep(), seen)
		return f.Owner
	}
	type result struct {
		code      int
		out, errs string
	}
	type wait struct {
		name string
		done chan result
		got  *result
	}
	var waits []*wait
	// returned says what each started wait returned, or that it runs.
	returned := func() string {
		var b strings.Builder
		for _, w := range waits {
			if w.got == nil {
				select {
				case r := <-w.done:
					w.got = &r
				default:
				}
			}
			if w.got == nil {
				fmt.Fprintf(&b, "\n  %s: still running", w.name)
			} else {
				fmt.Fprintf(&b, "\n  %s: exit %d, stdout %q, stderr %q", w.name, w.got.code, w.got.out, w.got.errs)
			}
		}
		return b.String()
	}
	start := func(name string) *wait {
		w := &wait{name: name, done: make(chan result, 1)}
		waits = append(waits, w)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go func() {
			var out, errb bytes.Buffer
			code := waitEscalations(ctx, list, seen, true, 5*time.Millisecond, &out, &errb)
			w.done <- result{code, out.String(), errb.String()}
		}()
		return w
	}
	settle := func(event string, ok func() bool) {
		deadline := time.Now().Add(hangGuard)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("%s did not happen within %v; the seen set's owner is %q%s", event, hangGuard, owner(), returned())
			}
			time.Sleep(time.Millisecond)
		}
	}
	end := func(w *wait) result {
		if w.got == nil {
			select {
			case r := <-w.done:
				w.got = &r
			case <-time.After(hangGuard):
				t.Fatalf("%s did not end within %v%s", w.name, hangGuard, returned())
			}
		}
		return *w.got
	}

	old := start("the wait left behind")
	settle("the first wait's claim", func() bool { return owner() != "" })
	first := owner()
	newest := start("the newest wait")
	settle("the newest wait's claim", func() bool { return owner() != first })

	left := end(old) // ends on its next read, before anything is raised
	if left.code != waitSuperseded || left.out != "" || !strings.Contains(left.errs, "newer escalations wait") {
		t.Fatalf("the wait left behind: %+v", left)
	}
	mu.Lock()
	open = []opapi.Escalation{esc("ffffffff-0006", "who is told?")}
	mu.Unlock()
	got := end(newest)
	if got.code != 0 || !strings.HasPrefix(got.out, "escalation ffffffff-0006 ") {
		t.Fatalf("the newest wait: %+v", got)
	}
	if ids, _ := readSeenIDs(seen); !slices.Equal(ids, []string{"ffffffff-0006"}) {
		t.Fatalf("seen set: %v", ids)
	}
}

// newStep is the budget of a step that begins now, as retryInUse gives it to
// one: for a read of the seen set outside a step.
func newStep() *seenStep { return &seenStep{began: time.Now()} }

// readSeenIDs and writeSeenIDs are the seen set's IDs, without its owner.
func readSeenIDs(path string) ([]string, error) {
	f, err := readSeen(context.Background(), newStep(), path)
	return f.Seen, err
}

func writeSeenIDs(path string, ids []string) error {
	return writeSeen(path, seenFile{Seen: ids})
}
