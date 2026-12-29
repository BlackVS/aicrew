package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// blockedCrew is an aicrewd whose requests are answered only when their
// context ends, as those of a step in progress are at the launcher's exit.
// asked gets one value for each request that arrived.
type blockedCrew struct{ asked chan string }

func (b blockedCrew) wait(ctx context.Context, what string) error {
	b.asked <- what
	<-ctx.Done()
	return &TransportError{Err: ctx.Err()}
}

func (b blockedCrew) BeginStep(ctx context.Context, _, _, path string, _ []byte) (Step, string, error) {
	return Step{}, "", b.wait(ctx, path)
}

func (b blockedCrew) SettleStep(ctx context.Context, _, _, _ string, _ StepReport) (Settlement, error) {
	return Settlement{}, b.wait(ctx, "settle")
}

func (b blockedCrew) LocalStep(ctx context.Context, _, _, path string, _ []byte) (json.RawMessage, error) {
	return nil, b.wait(ctx, path)
}

func (b blockedCrew) Inbox(ctx context.Context, _ string, _ int) (json.RawMessage, error) {
	return nil, b.wait(ctx, "inbox")
}

func (b blockedCrew) Read(ctx context.Context, _, path string) (json.RawMessage, error) {
	return nil, b.wait(ctx, path)
}

// closeServer is a step server of its own home over a blockedCrew.
func closeServer(t *testing.T) (*StepServer, blockedCrew) {
	t.Helper()
	home, err := os.MkdirTemp("", "ah")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	crew := blockedCrew{asked: make(chan string, 8)}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	d := &Driver{Home: home, Crew: crew, Session: &Engine{}, Log: log, Now: time.Now, Sleep: sleepCtx}
	srv, err := ServeSteps(home, d, crew, log)
	if err != nil {
		t.Fatal(err)
	}
	return srv, crew
}

// closes fails the test, by a message, when Close does not return before the
// guard. hangGuard is half of the ten minutes a connection has for its
// request, so a Close that waits for that deadline is never taken for one
// that returned.
func closes(t *testing.T, srv *StepServer) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- srv.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("close: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("Close did not return: it waits for a connection")
	}
}

func (s *StepServer) connected() int {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	return len(s.conns)
}

func dialStep(t *testing.T, srv *StepServer) net.Conn {
	t.Helper()
	conn, err := net.Dial("unix", StepSocket(srv.home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// Close returns while a peer still holds an unfinished request, whether it
// sent a part of it or nothing, and the peer reads that nothing was done. A
// part that the launcher had not read yet when it closed makes some systems
// reset the connection: that peer reads the connection's end instead.
func TestCloseEndsAnUnfinishedRequest(t *testing.T) {
	for name, part := range map[string]string{"a part of the line": `{"version":1,"op":"cl`, "nothing": ""} {
		t.Run(name, func(t *testing.T) {
			srv, crew := closeServer(t)
			conn := dialStep(t, srv)
			if _, err := io.WriteString(conn, part); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the connection to be served", func() bool { return srv.connected() == 1 })
			closes(t, srv)
			if len(crew.asked) != 0 {
				t.Fatal("an unfinished request reached aicrewd")
			}
			conn.SetDeadline(time.Now().Add(hangGuard))
			var ans StepAnswer
			err := json.NewDecoder(conn).Decode(&ans)
			if err != nil && part != "" && !errors.Is(err, os.ErrDeadlineExceeded) {
				return
			}
			if err != nil || ans.OK || ans.Status != StepFailed || ans.Error == nil ||
				ans.Error.Code != "unavailable" || !ans.Error.Retryable || !strings.Contains(ans.Error.Message, "nothing of it was done") {
				t.Fatalf("the peer's answer: %+v %v", ans, err)
			}
		})
	}
}

// A step in progress at Close stays recorded, and its caller is answered; so
// is a second caller that waits for the step lock.
func TestCloseAnswersTheStepInProgress(t *testing.T) {
	srv, crew := closeServer(t)
	answers := make(chan StepAnswer, 2)
	call := func(c StepCall) {
		ans, err := CallStep(context.Background(), srv.home, c)
		if err != nil {
			ans = StepAnswer{Status: "no answer: " + err.Error()}
		}
		answers <- ans
	}
	go call(StepCall{Op: "work", AttemptID: "att-1", TaskID: "task-1", Body: json.RawMessage(`{"intent":"resume"}`)})
	if path := <-crew.asked; path != attemptsPath+"/att-1/work" {
		t.Fatalf("aicrewd was asked %s", path)
	}
	go call(StepCall{Op: "attempts"})
	waitFor(t, "the second caller to wait", func() bool { return srv.connected() == 2 })
	closes(t, srv)
	for range 2 {
		if ans := <-answers; ans.Status != StepFailed || ans.Error == nil || ans.Error.Code != "unavailable" {
			t.Fatalf("an interrupted caller's answer: %+v", ans)
		}
	}
	if p, err := srv.driver.Pending(); err != nil || len(p) != 1 || p[0].Request.Path != attemptsPath+"/att-1/work" || p[0].Phase != PhaseBegin {
		t.Fatalf("the interrupted step's record: %v %v", p, err)
	}
}

// The wake-up's wait, which sets a later deadline of its own, ends at Close
// as "stopping".
func TestCloseEndsTheInboxWait(t *testing.T) {
	srv, crew := closeServer(t)
	got := make(chan StepAnswer, 1)
	go func() {
		ans, _ := CallStep(context.Background(), srv.home, StepCall{Op: "wait-inbox", Body: json.RawMessage(`{"seconds":3600}`)})
		got <- ans
	}()
	<-crew.asked
	closes(t, srv)
	if ans := <-got; !ans.OK || !strings.Contains(string(ans.Result), `"stopping"`) {
		t.Fatalf("the wait's answer: %+v", ans)
	}
}

// A peer that does not read its answer does not hold Close: the write ends
// at its own deadline. A pipe keeps nothing for its peer, so the write waits
// for it whatever the answer's size is.
func TestCloseEndsAnAnswerNobodyReads(t *testing.T) {
	srv, _ := closeServer(t)
	peer, conn := net.Pipe()
	defer peer.Close()
	peer.SetDeadline(time.Now().Add(hangGuard))
	srv.wg.Go(func() { srv.serve(conn) })
	if _, err := io.WriteString(peer, `{"version":1,"op":"pending"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	// The answer's first byte: the write has begun, and nothing more is read.
	if _, err := io.ReadFull(peer, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	closes(t, srv)
}

// deadlines is a connection that keeps the deadlines set on it, in order.
type deadlines struct {
	net.Conn
	mu          sync.Mutex
	read, write []time.Time
}

func (d *deadlines) SetDeadline(t time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.read, d.write = append(d.read, t), append(d.write, t)
	return d.Conn.SetDeadline(t)
}

func (d *deadlines) SetReadDeadline(t time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.read = append(d.read, t)
	return d.Conn.SetReadDeadline(t)
}

func (d *deadlines) SetWriteDeadline(t time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.write = append(d.write, t)
	return d.Conn.SetWriteDeadline(t)
}

// A connection that is served only after Close began, and one whose request
// asks for a longer wait then, get no time to send and only closingWrite to
// be answered; an answer written later has that time anew.
func TestNoDeadlineOutlivesClose(t *testing.T) {
	srv, _ := closeServer(t)
	closes(t, srv)
	peer, conn := net.Pipe()
	defer peer.Close()
	peer.SetDeadline(time.Now().Add(hangGuard))
	d := &deadlines{Conn: conn}
	served := make(chan struct{})
	go func() { srv.serve(d); close(served) }()
	var ans StepAnswer
	if err := json.NewDecoder(peer).Decode(&ans); err != nil || ans.Status != StepFailed {
		t.Fatalf("a connection served after Close: %+v %v", ans, err)
	}
	<-served
	srv.limit(d, time.Hour)
	latest := time.Now().Add(closingWrite)
	for _, at := range d.read {
		if at.After(time.Now()) {
			t.Fatalf("a read may go on until %s after Close", at)
		}
	}
	for i, at := range d.write {
		if at.After(latest) || (i > 0 && at.Before(d.write[i-1])) {
			t.Fatalf("the write deadlines after Close: %v", d.write)
		}
	}
	if len(d.write) != 3 {
		t.Fatalf("%d write deadlines, want one at the start, one for the answer and one for the longer wait", len(d.write))
	}
	if n := srv.connected(); n != 0 {
		t.Fatalf("%d connections are still tracked", n)
	}
}
