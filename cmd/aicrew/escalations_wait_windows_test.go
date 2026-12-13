//go:build windows

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// readOnlySeen is a seen set Windows refuses to replace for good, as a
// read-only file or an ACL makes it: the refusal never ends.
func readOnlySeen(t *testing.T) string {
	t.Helper()
	seen := filepath.Join(t.TempDir(), "seen.json")
	if err := writeSeen(seen, seenFile{Owner: "older", Seen: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(seen, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(seen, 0o600) })
	return seen
}

// A seen set that stays refused still ends the wait as before, with exit 1
// and the same error, once the bound has passed: not at once, and not never.
func TestWaitOnASeenSetThatStaysDenied(t *testing.T) {
	seen := readOnlySeen(t)
	seenInUseBound = 300 * time.Millisecond
	t.Cleanup(func() { seenInUseBound = 2 * time.Second })
	list, _ := lister(openList())
	var out, errb bytes.Buffer
	began := time.Now()
	code := waitEscalations(context.Background(), list, seen, true, time.Millisecond, &out, &errb)
	took := time.Since(began)
	if code != 1 || out.Len() != 0 || !strings.HasPrefix(errb.String(), "aicrew: the seen set "+seen+": rename ") ||
		!strings.HasSuffix(errb.String(), "Access is denied.\n") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	if took < seenInUseBound || took > seenInUseBound+5*time.Second {
		t.Fatalf("ended after %v, the bound is %v", took, seenInUseBound)
	}
}

// A wait whose context ends while it retries ends as a wait whose context
// ended does, at once, not after the bound with the file's error. The
// context ends at the first refusal the retry sees; a retry that went on
// would try the replace again, and the test counts those tries.
func TestWaitRetryEndsWithItsContext(t *testing.T) {
	seen := readOnlySeen(t)
	seenInUseBound = time.Minute
	inUse, rename := seenInUse, renameSeen
	t.Cleanup(func() { seenInUse, renameSeen, seenInUseBound = inUse, rename, 2*time.Second })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var cancelled atomic.Bool
	var after atomic.Int64
	seenInUse = func(err error) bool {
		refused := inUse(err)
		if refused && cancelled.CompareAndSwap(false, true) {
			cancel()
		}
		return refused
	}
	renameSeen = func(from, to string) error {
		if cancelled.Load() {
			after.Add(1)
		}
		return rename(from, to)
	}
	list, _ := lister(openList())
	var out, errb bytes.Buffer
	code := waitEscalations(ctx, list, seen, true, time.Millisecond, &out, &errb)
	if code != 1 || out.Len() != 0 || errb.String() != "aicrew: context canceled\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	if !cancelled.Load() || after.Load() > retriesAfterCancel {
		t.Fatalf("cancelled at a refusal: %v; replaces tried after the cancel: %d, at most %d", cancelled.Load(), after.Load(), retriesAfterCancel)
	}
}

// retriesAfterCancel bounds the replaces a correct wait may still try after
// its context ended: for every pause of the goroutine longer than the retry's
// pause, the retry's select may pick its timer once more; a retry that
// ignores the cancel tries thousands (5196 measured over its one-minute bound).
const retriesAfterCancel = 100

// hold is how long the tests below keep the seen set open.
const hold = 100 * time.Millisecond

// holdFor closes the file after hold, and the cleanup waits for it, so the
// test never ends with the file still open. It returns when the hold began.
func holdFor(t *testing.T, release func()) time.Time {
	t.Helper()
	closed := make(chan struct{})
	began := time.Now()
	go func() {
		time.Sleep(hold)
		release()
		close(closed)
	}()
	t.Cleanup(func() { <-closed })
	return began
}

// waited fails the test unless op took at least the hold: it waited for the
// file instead of passing it.
func waited(t *testing.T, began time.Time, what string) {
	t.Helper()
	if took := time.Since(began); took < hold {
		t.Fatalf("%s returned after %v, while the file was still held (%v)", what, took, hold)
	}
}

// Windows refuses to replace a file another wait has open for reading, so
// the newest wait's claim waits for the read to end instead of ending with
// exit 1 and leaving the older wait to run on (01a2559d-2df1).
func TestSeenSetWriteWaitsForAReader(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen.json")
	if err := writeSeen(seen, seenFile{Owner: "older", Seen: []string{}}); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(seen) // as the older wait's readSeen holds it
	if err != nil {
		t.Fatal(err)
	}
	began := holdFor(t, func() { f.Close() })
	if err := claimSeen(context.Background(), seen, "newest"); err != nil {
		t.Fatalf("the claim while another wait reads: %v", err)
	}
	waited(t, began, "the claim")
	if got, err := readSeen(context.Background(), seen); err != nil || got.Owner != "newest" {
		t.Fatalf("owner %q, %v", got.Owner, err)
	}
}

// Windows may refuse to open a file while it is being replaced, or find it
// missing for a moment, so a wait's read waits for the other wait's replace
// to end: it never ends with exit 1, and never reads a set that exists as
// an empty one (01a25731-cee3). Each of a counted number of trials is one
// wait's claim and its first update (two real replaces, as claimSeen and
// the update write them) while the test reads the set as another wait does
// (readSeen inside retryInUse) until that writer ends: every read returns
// the mark the set had before the trial or the trial's own, never an empty
// one. A read so meets at most two replaces, within the reader's limit
// (three in a row, TestSeenSetReadThreeReplacesIsTheLimit), so the test
// cannot fail on an answer the reader is allowed to give (01a2574d-4a39,
// criterion 7). Plain reads beside them only count what this host refused
// or found missing.
func TestSeenSetReadWaitsForAWriter(t *testing.T) {
	ctx := context.Background()
	seen := filepath.Join(t.TempDir(), "seen.json")
	if err := writeSeen(seen, seenFile{Owner: "seed", Seen: []string{}}); err != nil {
		t.Fatal(err)
	}
	const trials = 300
	deadline := time.Now().Add(hangGuard)
	reads, refused, missing := 0, 0, 0
	prev := "seed"
	for i := range trials {
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d trials within %v", i, trials, hangGuard)
		}
		owner := fmt.Sprintf("w%d", i)
		var replaced atomic.Int64
		var writer sync.WaitGroup
		var werr error
		ended := make(chan struct{})
		writer.Go(func() {
			defer close(ended)
			if werr = claimSeen(ctx, seen, owner); werr != nil {
				return
			}
			replaced.Add(1)
			werr = retryInUse(ctx, func() error {
				f, err := readSeen(ctx, seen)
				if err != nil {
					return err
				}
				f.Seen = append(f.Seen, owner)
				return writeSeen(seen, f)
			})
			if werr == nil {
				replaced.Add(1)
			}
		})
		for done := false; !done; {
			select {
			case <-ended:
				done = true // one read after the writer's end
			default:
			}
			var got seenFile
			err := retryInUse(ctx, func() (err error) {
				got, err = readSeen(ctx, seen)
				return err
			})
			reads++
			if err != nil || (got.Owner != prev && got.Owner != owner) {
				writer.Wait()
				t.Fatalf("trial %d, read %d: owner %q, %v (before the trial %q, the trial's %q)", i, reads, got.Owner, err, prev, owner)
			}
			switch _, err := os.ReadFile(seen); {
			case errors.Is(err, fs.ErrNotExist):
				missing++
			case err != nil:
				refused++
			}
		}
		writer.Wait()
		if werr != nil || replaced.Load() != 2 {
			t.Fatalf("trial %d: %d of 2 replaces, %v", i, replaced.Load(), werr)
		}
		prev = owner
	}
	t.Logf("%d trials, %d reads; plain reads: %d refused, %d found no file", trials, reads, refused, missing)
}
