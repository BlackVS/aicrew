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

// A read that is still retried when the context ends fails with the seen
// set's text around the context's error; the wait ends as a wait whose
// context ended does, not with that text.
func TestWaitReadRetryEndsWithItsContext(t *testing.T) {
	inUse := seenInUse
	seenInUse = func(err error) bool { return errors.Is(err, fs.ErrNotExist) } // a missing set stands for a refused one
	t.Cleanup(func() { seenInUse = inUse })
	seen := filepath.Join(t.TempDir(), "seen.json")
	list, _ := lister(openList())
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	var out, errb bytes.Buffer
	code := waitEscalations(ctx, list, seen, true, time.Millisecond, &out, &errb)
	if code != 1 || out.Len() != 0 || errb.String() != "aicrew: context deadline exceeded\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
}
