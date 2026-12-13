package filelock

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// A second lock of the same file, even from this process, waits for the
// first to be released; ctx ends a wait.
func TestLockExcludes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.lock")
	unlock, err := Lock(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := Lock(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a held lock was taken again: %v", err)
	}
	got := make(chan func(), 1)
	go func() {
		u, err := Lock(context.Background(), path)
		if err != nil {
			t.Error(err)
		}
		got <- u
	}()
	select {
	case <-got:
		t.Fatal("the lock was taken while held")
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	select {
	case u := <-got:
		u()
	case <-time.After(hangGuard):
		t.Fatal("the waiting lock was never granted")
	}
	// Another file is independent.
	u, err := Lock(context.Background(), filepath.Join(t.TempDir(), "other.lock"))
	if err != nil {
		t.Fatal(err)
	}
	u()
}

// TryLock takes a free lock at once and answers ErrBusy for a held one,
// whether Lock or TryLock holds it.
func TestTryLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "serve.lock")
	unlock, err := TryLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryLock(path); !errors.Is(err, ErrBusy) {
		t.Fatalf("a held lock: %v, want ErrBusy", err)
	}
	unlock()
	u, err := Lock(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryLock(path); !errors.Is(err, ErrBusy) {
		t.Fatalf("a lock Lock holds: %v, want ErrBusy", err)
	}
	u()
	u, err = TryLock(path)
	if err != nil {
		t.Fatalf("a released lock: %v", err)
	}
	u()
}

// hangGuard is the one time limit of this package's tests: only a hang
// reaches it.
const hangGuard = 300 * time.Second
