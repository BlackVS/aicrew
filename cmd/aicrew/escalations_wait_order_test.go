package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var errRefused = errors.New("refused: another wait has the seen set open")

// refuseUpdate makes the wait's second replace (its first update, after
// the claim) fail as in use, once, after running during(); every other
// replace is os.Rename. It works on every platform.
func refuseUpdate(t *testing.T, during func()) *int {
	t.Helper()
	renames := 0
	rename, inUse := renameSeen, seenInUse
	renameSeen = func(from, to string) error {
		renames++
		if renames == 2 {
			during()
			return errRefused
		}
		return os.Rename(from, to)
	}
	seenInUse = func(err error) bool { return errors.Is(err, errRefused) || inUse(err) }
	t.Cleanup(func() { renameSeen, seenInUse = rename, inUse })
	return &renames
}

func seenOwner(t *testing.T, path string) seenFile {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f seenFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func noTemporaryFiles(t *testing.T, dir string) {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if err != nil || len(left) > 0 {
		t.Fatalf("temporary files left behind: %v %v", left, err)
	}
}

// A newer wait claims the seen set while this wait's update is refused:
// the retry reads the set again, finds the newer owner and ends as a wait
// left behind does. It never renames over the claim.
func TestWaitUpdateRefusedThenSupersededEndsAndTakesNothing(t *testing.T) {
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen.json")
	newer := seenFile{Owner: "newer", Seen: []string{}}
	renames := refuseUpdate(t, func() {
		b, _ := json.Marshal(newer)
		if err := os.WriteFile(seen, b, 0o600); err != nil {
			t.Error(err)
		}
	})
	list, _ := lister(openList(esc("ffffffff-0101", "who is told?")))
	code, out, errText := runWait(t, list, seen)
	if code != waitSuperseded || out != "" ||
		errText != "aicrew: a newer escalations wait took this directory's seen set; this one ends and records nothing\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errText)
	}
	if *renames != 2 {
		t.Fatalf("%d replaces, want the claim and the refused update only", *renames)
	}
	if got := seenOwner(t, seen); got.Owner != "newer" || len(got.Seen) != 0 {
		t.Fatalf("the newer claim was changed: %+v", got)
	}
	noTemporaryFiles(t, dir)
}

// The refusal passes and the owner is unchanged: the retry's update lands
// and the escalation is told once.
func TestWaitUpdateRefusedThenLandsTellsOnce(t *testing.T) {
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen.json")
	renames := refuseUpdate(t, func() {})
	list, _ := lister(openList(esc("ffffffff-0102", "who is told?")))
	code, out, errText := runWait(t, list, seen)
	if code != 0 || errText != "" || strings.Count(out, "escalation ffffffff-0102") != 1 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errText)
	}
	if *renames != 3 {
		t.Fatalf("%d replaces, want the claim, the refused update and its retry", *renames)
	}
	if got := seenOwner(t, seen); got.Owner == "" || got.Owner == "newer" || !slices.Equal(got.Seen, []string{"ffffffff-0102"}) {
		t.Fatalf("the seen set after the update: %+v", got)
	}
	noTemporaryFiles(t, dir)
}

// leftTemp leaves a temporary file of writeSeen beside a seen set that does
// not exist, as a wait killed during its replace leaves it.
func leftTemp(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "home [1]") // a pattern character in the path
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(dir, "seen.json")
	if err := os.WriteFile(seen+".1234.tmp", []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	return seen
}

// A read that waits for a replace when the context ends fails with the
// seen set's text around the context's error; the wait ends as a wait whose
// context ended does, not with that text.
func TestWaitReadEndsWithItsContext(t *testing.T) {
	seen := leftTemp(t)
	list, _ := lister(openList())
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	var out, errb bytes.Buffer
	began := time.Now()
	code := waitEscalations(ctx, list, seen, true, time.Millisecond, &out, &errb)
	if took := time.Since(began); code != 1 || out.Len() != 0 || errb.String() != "aicrew: context deadline exceeded\n" ||
		took >= seenInUseBound/2 {
		t.Fatalf("exit %d after %v, stdout %q, stderr %q", code, took, out.String(), errb.String())
	}
}

// A seen set that is missing while another wait's replace is in flight (its
// temporary file is there) is read once the replace ends, never as an empty
// set (01a25731-cee3). The replace is played by hand, so this holds on
// every platform.
func TestSeenSetReadWaitsForAReplaceInFlight(t *testing.T) {
	seen := leftTemp(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(50 * time.Millisecond)
		b, _ := json.Marshal(seenFile{Owner: "newer", Seen: []string{"ffffffff-0104"}})
		if err := os.WriteFile(seen, b, 0o600); err != nil {
			t.Error(err)
		}
		if err := os.Remove(seen + ".1234.tmp"); err != nil {
			t.Error(err)
		}
	}()
	t.Cleanup(func() { <-done })
	got, err := readSeen(context.Background(), seen)
	if err != nil || got.Owner != "newer" || !slices.Equal(got.Seen, []string{"ffffffff-0104"}) {
		t.Fatalf("read during the replace: %+v, %v", got, err)
	}
}

// A temporary file a killed wait left, beside no seen set, holds a read for
// one bound; the set is then absent, and the wait claims it and tells the
// open escalation.
func TestWaitAfterALeftTemporaryFile(t *testing.T) {
	seen := leftTemp(t)
	seenInUseBound = 300 * time.Millisecond
	t.Cleanup(func() { seenInUseBound = 2 * time.Second })
	list, _ := lister(openList(esc("ffffffff-0103", "who is told?")))
	began := time.Now()
	code, out, errText := runWait(t, list, seen)
	if took := time.Since(began); code != 0 || errText != "" || strings.Count(out, "escalation ffffffff-0103") != 1 || took < seenInUseBound {
		t.Fatalf("exit %d after %v, stdout %q, stderr %q", code, took, out, errText)
	}
	if got := seenOwner(t, seen); !slices.Equal(got.Seen, []string{"ffffffff-0103"}) {
		t.Fatalf("the seen set: %+v", got)
	}
}

// A read that stays refused ends the wait after one bound, with exit 1 and
// the read's error: the step's retry is the only one (01a25731-cee3). A
// directory in the set's place makes the read fail; the seam takes that
// failure for a refusal, on every platform.
func TestWaitOnAReadThatStaysRefused(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen.json")
	if err := os.Mkdir(seen, 0o700); err != nil {
		t.Fatal(err)
	}
	inUse := seenInUse
	seenInUse = func(err error) bool {
		var pe *fs.PathError
		return errors.As(err, &pe) && pe.Op == "read" || inUse(err)
	}
	seenInUseBound = time.Second
	t.Cleanup(func() { seenInUse, seenInUseBound = inUse, 2*time.Second })
	list, _ := lister(openList())
	var out, errb bytes.Buffer
	began := time.Now()
	code := waitEscalations(context.Background(), list, seen, true, time.Millisecond, &out, &errb)
	took := time.Since(began)
	if code != 1 || out.Len() != 0 || !strings.HasPrefix(errb.String(), "aicrew: the seen set "+seen+": read ") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	if took < seenInUseBound || took >= seenInUseBound*3/2 {
		t.Fatalf("ended after %v; one bound is %v", took, seenInUseBound)
	}
}
