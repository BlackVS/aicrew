package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

// testCmdDeadline bounds one subprocess a test helper starts. A git that
// does not return then fails its own test, by name, instead of holding the
// package until go test's 10-minute limit panics.
const testCmdDeadline = hangGuard

// hangGuard is the one time limit of this package's tests: only a hang
// reaches it.
const hangGuard = 300 * time.Second

// storeDSN opens aicrewd's store from a test, a fixture or a fake. A lock
// another connection holds is waited for up to the hang guard: the driver's
// default fails at once, and a fixed wait fails on a slow runner.
func storeDSN(path string, pragmas ...string) string {
	dsn := fmt.Sprintf("%s?_pragma=busy_timeout(%d)", path, hangGuard.Milliseconds())
	for _, p := range pragmas {
		dsn += "&_pragma=" + p
	}
	return dsn
}

// boundedCmd is exec.Command with a deadline. Run the command, then call
// done: a command the deadline stopped fails t, naming the command and the
// deadline. WaitDelay closes the pipes a killed command's own children
// still hold, so Wait returns.
func boundedCmd(t testing.TB, deadline time.Duration, name string, args ...string) (*exec.Cmd, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 5 * time.Second
	return cmd, func() {
		t.Helper()
		stopped := errors.Is(ctx.Err(), context.DeadlineExceeded)
		cancel()
		if stopped {
			t.Fatalf("%s %s did not return within %s", name, strings.Join(args, " "), deadline)
		}
	}
}

// gitCmd is a test's git, bounded by testCmdDeadline.
func gitCmd(t testing.TB, args ...string) (*exec.Cmd, func()) {
	t.Helper()
	return boundedCmd(t, testCmdDeadline, "git", args...)
}

// neverReturnsMain is the stand-in for a git that does not return
// (TestBoundedCmdFailsTheTestByName). It sleeps: a bare select{} would
// be ended by the runtime's deadlock check.
func neverReturnsMain() int {
	for {
		time.Sleep(time.Hour)
	}
}

// fatalRecorder is a testing.TB whose Fatalf records the message and ends
// the goroutine, as t.Fatalf does.
type fatalRecorder struct {
	testing.TB
	msg string
}

func (r *fatalRecorder) Helper() {}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.msg = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// A command that never returns fails the test that started it within the
// deadline, with the command's name in the message.
func TestBoundedCmdFailsTheTestByName(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := &fatalRecorder{TB: t}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		cmd, done := boundedCmd(r, 500*time.Millisecond, self, "never-returns")
		_ = cmd.Run()
		done()
	}()
	select {
	case <-finished:
	case <-time.After(hangGuard):
		t.Fatal("the bounded command did not end")
	}
	want := "never-returns did not return within 500ms"
	if !strings.Contains(r.msg, want) || !strings.Contains(r.msg, self) {
		t.Fatalf("the failure says %q, want the command and %q", r.msg, want)
	}
	// A command that returns in time does not fail.
	ok := &fatalRecorder{TB: t}
	cmd, done := boundedCmd(ok, hangGuard, self, "-test.run=^$")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the test binary with no test: %v %s", err, out)
	}
	done()
	if ok.msg != "" {
		t.Fatalf("a command that returned failed: %s", ok.msg)
	}
}
