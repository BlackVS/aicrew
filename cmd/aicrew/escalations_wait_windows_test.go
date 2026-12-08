//go:build windows

package main

import (
	"bytes"
	"context"
	"fmt"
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
// ended does, at once, not after the bound with the file's error.
func TestWaitRetryEndsWithItsContext(t *testing.T) {
	seen := readOnlySeen(t)
	seenInUseBound = time.Minute
	t.Cleanup(func() { seenInUseBound = 2 * time.Second })
	list, _ := lister(openList())
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	var out, errb bytes.Buffer
	began := time.Now()
	code := waitEscalations(ctx, list, seen, true, time.Millisecond, &out, &errb)
	if took := time.Since(began); code != 1 || out.Len() != 0 || errb.String() != "aicrew: context canceled\n" || took > 10*time.Second {
		t.Fatalf("exit %d after %v, stdout %q, stderr %q", code, took, out.String(), errb.String())
	}
}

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

// Windows may refuse to open a file while it is being replaced, so the
// older wait's read waits for the newest wait's claim to end instead of
// ending with exit 1 (it then ends with exit 3, as a wait left behind does).
// Two writers replace the seen set in a loop while the test reads it: every
// read succeeds, replaces land during the reads, and the reads see both
// writers' marks. Plain reads beside them only count the opens this host
// refused, which says whether the retry was exercised here.
func TestSeenSetReadWaitsForAWriter(t *testing.T) {
	ctx := context.Background()
	seen := filepath.Join(t.TempDir(), "seen.json")
	if err := writeSeen(seen, seenFile{Owner: "seed", Seen: []string{}}); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var writers sync.WaitGroup
	var replaced atomic.Int64
	for w := range 2 {
		writers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				// A refused replace is expected while a read holds the file.
				if writeSeen(seen, seenFile{Owner: fmt.Sprintf("w%d", w), Seen: []string{}}) == nil {
					replaced.Add(1)
				}
			}
		})
	}
	// Registered after TempDir, so it runs first: the writers have stopped
	// before the directory is removed.
	t.Cleanup(func() { close(stop); writers.Wait() })

	const reads = 2000
	deadline := time.Now().Add(eventLimit)
	refused, missing := 0, 0
	owners := map[string]int{}
	before := replaced.Load()
	for i := range reads {
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d reads within %v", i, reads, eventLimit)
		}
		got, err := readSeen(ctx, seen)
		if err == nil && got.Owner == "" {
			// On Windows a replace leaves a moment in which the file is
			// missing to a reader, also on main; that is the follow-up on
			// files replaced by rename while read, not this test's subject.
			missing++
			continue
		}
		if err != nil || (got.Owner != "seed" && got.Owner != "w0" && got.Owner != "w1") {
			t.Fatalf("read %d while the set is replaced: owner %q, %v", i, got.Owner, err)
		}
		owners[got.Owner]++
		if _, err := os.ReadFile(seen); err != nil {
			refused++
		}
	}
	during := replaced.Load() - before
	if during == 0 || owners["w0"] == 0 || owners["w1"] == 0 {
		t.Fatalf("%d replaces during the reads, owners read %v: the reads did not run against replacing", during, owners)
	}
	t.Logf("raw reads refused during replacing: %d of %d (%d replaces, owners read %v, %d reads found no file)",
		refused, reads, during, owners, missing)
}
