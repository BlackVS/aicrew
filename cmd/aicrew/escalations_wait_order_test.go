package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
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

// withLook sets the look for a replace in flight, which only Windows has
// (seenReplacing), so that the tests below hold it on every platform.
func withLook(t *testing.T, look func(string) bool) {
	t.Helper()
	was := seenReplacing
	seenReplacing = look
	t.Cleanup(func() { seenReplacing = was })
}

// boundStep sets what each wait of a step may use for the test: its least
// number of tries and its least time.
func boundStep(t *testing.T, tries int, bound time.Duration) {
	t.Helper()
	wasTries, wasBound := seenInUseTries, seenInUseBound
	seenInUseTries, seenInUseBound = tries, bound
	t.Cleanup(func() { seenInUseTries, seenInUseBound = wasTries, wasBound })
}

// playReplace ends a replace as writeSeen does: the content goes into the
// temporary file, which is then renamed over the seen set.
func playReplace(seen string, f seenFile) error {
	b, _ := json.Marshal(f)
	if err := os.WriteFile(seen+".1234.tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(seen+".1234.tmp", seen)
}

// A read that waits for a replace when the context ends fails with the
// seen set's text around the context's error; the wait ends as a wait whose
// context ended does, not with that text.
//
// It runs in a synctest bubble: the clock moves only while every goroutine
// of the test waits, so the time measured is the context's 50 ms exactly,
// whatever the runner's speed.
func TestWaitReadEndsWithItsContext(t *testing.T) {
	withLook(t, replacing)
	seen := leftTemp(t)
	synctest.Test(t, func(t *testing.T) {
		list, _ := lister(openList())
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		var out, errb bytes.Buffer
		began := time.Now()
		code := waitEscalations(ctx, list, seen, true, time.Millisecond, &out, &errb)
		if took := time.Since(began); code != 1 || out.Len() != 0 || errb.String() != "aicrew: context deadline exceeded\n" ||
			took != 50*time.Millisecond {
			t.Fatalf("exit %d after %v, stdout %q, stderr %q", code, took, out.String(), errb.String())
		}
	})
}

// A seen set that is missing while another wait's replace is in flight (its
// temporary file is there) is read once the replace ends, never as an empty
// set (01a25731-cee3). The replace stays in flight across the reader's first
// two looks and ends inside its third, in the reader's own goroutine, so no
// rename runs beside a read. A reader that did not wait after a look that
// found the replace would stop after two looks with no set, and answer empty.
func TestSeenSetReadWaitsForAReplaceInFlight(t *testing.T) {
	seen := leftTemp(t)
	var looks []bool
	withLook(t, func(path string) bool {
		inFlight := replacing(path)
		looks = append(looks, inFlight)
		if len(looks) == 3 {
			if err := playReplace(seen, seenFile{Owner: "newer", Seen: []string{"ffffffff-0104"}}); err != nil {
				t.Fatal(err)
			}
		}
		return inFlight
	})
	got, err := readSeen(context.Background(), &seenStep{}, seen)
	if err != nil || got.Owner != "newer" || !slices.Equal(got.Seen, []string{"ffffffff-0104"}) ||
		!slices.Equal(looks, []bool{true, true, true}) {
		t.Fatalf("read during the replace: %+v, %v, looks %v", got, err, looks)
	}
}

// replace is one replace of the seen set by another wait, placed among the
// reader's steps: gap 0 is before its first read, gap 2i-1 the start of its
// look i and gap 2i the end of it, so a read lies between gaps 2i and 2i+1.
// While a replace is in flight the set is missing and the replace's
// temporary file is there, as a reader on Windows meets it; a replace
// around a look is one the look sees, and one around a read is a miss.
type replace struct{ start, end int }

// orderRun plays the replaces around one readSeen. It returns what the
// read answered, the states the set had from the read's start to its
// answer (a replace in flight is no state), and the number of looks.
func orderRun(t *testing.T, before *seenFile, reps []replace, contents []seenFile) (seenFile, []seenFile, int) {
	t.Helper()
	seen := filepath.Join(t.TempDir(), "seen.json")
	absent := seenFile{Seen: []string{}}
	states := []seenFile{absent}
	if before != nil {
		b, _ := json.Marshal(before)
		if err := os.WriteFile(seen, b, 0o600); err != nil {
			t.Fatal(err)
		}
		states = []seenFile{*before}
	}
	fire := func(gap int) {
		for i, r := range reps {
			tmp := fmt.Sprintf("%s.%d.tmp", seen, i)
			if r.start == gap {
				b, _ := json.Marshal(contents[i])
				if err := os.WriteFile(tmp, b, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(seen); err != nil && !errors.Is(err, fs.ErrNotExist) {
					t.Fatal(err)
				}
			}
			if r.end == gap {
				if err := os.Rename(tmp, seen); err != nil {
					t.Fatal(err)
				}
				states = append(states, contents[i])
			}
		}
	}
	looks := 0
	withLook(t, func(path string) bool {
		looks++
		fire(2*looks - 1)
		inFlight := replacing(path)
		fire(2 * looks)
		return inFlight
	})
	fire(0)
	from := len(states) - 1
	got, err := readSeen(context.Background(), &seenStep{}, seen)
	if err != nil {
		t.Fatalf("replaces %v: %v", reps, err)
	}
	return got, states[from:], looks
}

func sameSeen(a, b seenFile) bool { return a.Owner == b.Owner && slices.Equal(a.Seen, b.Seen) }

// Every order of another wait's claim and first update against the
// reader's steps (read, look, read, look, read): each replace starts and
// ends before, between or around them. The answer is a state the set had
// while the read ran, never an empty set while the set existed
// (01a25731-cee3, external reviews 1 and 2 of #323).
func TestSeenSetReadEveryOrderOfAClaimAndAnUpdate(t *testing.T) {
	older := seenFile{Owner: "older", Seen: []string{"ffffffff-0100"}}
	contents := []seenFile{
		{Owner: "b", Seen: []string{"ffffffff-0100"}},
		{Owner: "b", Seen: []string{"ffffffff-0100", "ffffffff-0106"}},
	}
	var orders [][]replace
	orders = append(orders, nil)
	for cs := 0; cs <= 5; cs++ {
		for ce := cs; ce <= 5; ce++ {
			orders = append(orders, []replace{{cs, ce}})
			for us := ce; us <= 5; us++ {
				for ue := us; ue <= 5; ue++ {
					orders = append(orders, []replace{{cs, ce}, {us, ue}})
				}
			}
		}
	}
	firstUse := 0
	for _, before := range []*seenFile{&older, nil} {
		for _, reps := range orders {
			name := fmt.Sprintf("existed=%v/%v", before != nil, reps)
			t.Run(name, func(t *testing.T) {
				got, states, looks := orderRun(t, before, reps, contents)
				if !slices.ContainsFunc(states, func(s seenFile) bool { return sameSeen(s, got) }) {
					t.Fatalf("read %+v; the set was %+v while the read ran", got, states)
				}
				if reps == nil && before == nil && looks != 2 {
					t.Fatalf("no replace: %d looks, want two that found nothing, so no pause", looks)
				}
				if before == nil && reps != nil && got.Owner == "" {
					firstUse++
					t.Logf("absent on first use: %v", reps)
				}
			})
		}
	}
	t.Logf("%d orders in each of two cases; on first use, %d answered absent because the set did not exist when the read began", len(orders), firstUse)
}

// The named limit: three replaces timed so that each read falls inside
// one and each look between two make a set that exists read as absent.
// The reader does not loop for it (the fault model allows one command's
// interruption, and these are three replaces timed to its looks).
func TestSeenSetReadThreeReplacesIsTheLimit(t *testing.T) {
	older := seenFile{Owner: "older", Seen: []string{"ffffffff-0100"}}
	contents := []seenFile{
		{Owner: "b", Seen: []string{"ffffffff-0100"}},
		{Owner: "b", Seen: []string{"ffffffff-0100", "ffffffff-0106"}},
		{Owner: "b", Seen: []string{"ffffffff-0100", "ffffffff-0106", "ffffffff-0107"}},
	}
	got, _, looks := orderRun(t, &older, []replace{{0, 1}, {2, 3}, {4, 5}}, contents)
	if got.Owner != "" || looks != 2 {
		t.Fatalf("the limit moved: %+v after %d looks", got, looks)
	}
}

// A look that still finds a replace when the bound has passed is followed by
// one last read, so a set that landed at the bound is read, not taken for
// an absent one.
func TestSeenSetReadAtTheBoundReadsOnceMore(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen.json")
	boundStep(t, 1, 0) // the first look is already at the bound
	looks := 0
	withLook(t, func(string) bool {
		looks++
		if err := playReplace(seen, seenFile{Owner: "b", Seen: []string{"ffffffff-0108"}}); err != nil {
			t.Error(err)
		}
		return true // the look saw the replace, which then landed
	})
	got, err := readSeen(context.Background(), &seenStep{}, seen)
	if err != nil || got.Owner != "b" || !slices.Equal(got.Seen, []string{"ffffffff-0108"}) || looks != 1 {
		t.Fatalf("read at the bound after %d looks: %+v, %v", looks, got, err)
	}
}

// A temporary file a killed wait left, beside no seen set: on Windows it
// holds a read for one bound; elsewhere the set is absent at once, as
// before. The wait then claims the set and tells the open escalation. In a
// synctest bubble the time measured is exact: the bound and at most one
// pause on Windows, none elsewhere.
func TestWaitAfterALeftTemporaryFile(t *testing.T) {
	seen := leftTemp(t)
	boundStep(t, 10, 300*time.Millisecond)
	synctest.Test(t, func(t *testing.T) {
		list, _ := lister(openList(esc("ffffffff-0103", "who is told?")))
		began := time.Now()
		code, out, errText := runWait(t, list, seen)
		took := time.Since(began)
		if code != 0 || errText != "" || strings.Count(out, "escalation ffffffff-0103") != 1 {
			t.Fatalf("exit %d after %v, stdout %q, stderr %q", code, took, out, errText)
		}
		if looked := runtime.GOOS == "windows"; looked && !withinOneBound(took) || !looked && took != 0 {
			t.Fatalf("claimed after %v (the bound is %v; Windows: %v)", took, seenInUseBound, looked)
		}
	})
	if got := seenOwner(t, seen); !slices.Equal(got.Seen, []string{"ffffffff-0103"}) {
		t.Fatalf("the seen set: %+v", got)
	}
}

// The look matches the temporary file's name in any case, as Windows names
// files, and nothing else.
func TestReplacingMatchesTheNameInAnyCase(t *testing.T) {
	for _, c := range []struct {
		file string
		want bool
	}{
		{"seen.json.1234.tmp", true},
		{"SEEN.JSON.1234.TMP", true},
		{"seen.json.tmp", false},
		{"seen.jsonx.1234.tmp", false},
		{"other.json.1234.tmp", false},
		{"seen.json.1234.tmp.old", false},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, c.file), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := replacing(filepath.Join(dir, "seen.json")); got != c.want {
			t.Errorf("%s beside seen.json: replacing %v, want %v", c.file, got, c.want)
		}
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
	boundStep(t, 50, time.Second)
	t.Cleanup(func() { seenInUse = inUse })
	synctest.Test(t, func(t *testing.T) {
		list, _ := lister(openList())
		var out, errb bytes.Buffer
		began := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()
		code := waitEscalations(ctx, list, seen, true, time.Millisecond, &out, &errb)
		took := time.Since(began)
		if code != 1 || out.Len() != 0 || !strings.HasPrefix(errb.String(), "aicrew: the seen set "+seen+": read ") {
			t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
		}
		if !withinOneBound(took) {
			t.Fatalf("ended after %v; one bound is %v", took, seenInUseBound)
		}
	})
}

// withinOneBound reports whether a retry measured in a synctest bubble took
// one bound: the bound itself, and at most the one pause in which it passed.
func withinOneBound(took time.Duration) bool {
	return took >= seenInUseBound && took <= seenInUseBound+seenInUsePause
}

// endless is a number of tries no bound of the tests below comes near: a step
// that goes past it is let go, so it fails with its counts and does not hang.
const endless = 5000

// refuseFor makes the step's replaces fail as in use, each after took on the
// bubble's clock, and counts them.
func refuseFor(t *testing.T, took time.Duration) *int {
	t.Helper()
	renames := 0
	rename, inUse := renameSeen, seenInUse
	renameSeen = func(string, string) error {
		renames++
		time.Sleep(took)
		if renames > endless {
			return errors.New("the step has no end")
		}
		return errRefused
	}
	seenInUse = func(err error) bool { return errors.Is(err, errRefused) || inUse(err) }
	t.Cleanup(func() { renameSeen, seenInUse = rename, inUse })
	return &renames
}

// A step that stays refused is tried at least seenInUseTries times and for
// at least seenInUseBound, whichever ends later, with the product's own
// numbers. In the bubble a try takes exactly the time the row gives it, so a
// slow machine is one row: with tries longer than the whole time bound the
// least number is still made, and no more.
func TestSeenStepTriesTheLeastNumberHoweverSlow(t *testing.T) {
	for _, c := range []struct {
		took  time.Duration
		tries int
	}{
		{0, 201}, // the time ends last: 2 s in pauses of 10 ms, and the first try
		{444 * time.Millisecond, 50},
		{3 * time.Second, 50},
	} {
		t.Run(c.took.String(), func(t *testing.T) {
			seen := filepath.Join(t.TempDir(), "seen.json")
			if err := writeSeen(seen, seenFile{Owner: "older"}); err != nil {
				t.Fatal(err)
			}
			renames := refuseFor(t, c.took)
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				err := claimSeen(context.Background(), seen, "newest")
				took := time.Since(began)
				want := time.Duration(c.tries)*c.took + time.Duration(c.tries-1)*seenInUsePause
				if !errors.Is(err, errRefused) || *renames != c.tries || took != want {
					t.Fatalf("%d tries in %v, %v; want %d in %v and the refusal", *renames, took, err, c.tries, want)
				}
			})
		})
	}
}

// The same for a set that is missing while a temporary file stays: the least
// number of looks is made, then the set is taken as absent and claimed.
func TestSeenStepLooksTheLeastNumberHoweverSlow(t *testing.T) {
	seen := leftTemp(t)
	looks := 0
	withLook(t, func(string) bool {
		looks++
		time.Sleep(3 * time.Second)
		return looks <= endless
	})
	synctest.Test(t, func(t *testing.T) {
		if err := claimSeen(context.Background(), seen, "newest"); err != nil || looks != 50 {
			t.Fatalf("%d looks, %v; want 50 and no error", looks, err)
		}
	})
	if got := seenOwner(t, seen); got.Owner != "newest" {
		t.Fatalf("the seen set: %+v", got)
	}
}

// A step that meets both waits, a set missing beside a temporary file that
// stays and a replace that is refused, spends each budget once: the looks
// wait once, however many runs of the step they are in, and the refusals
// have their own number whatever the looks used. The step so ends after the
// sum of the two, never after 50 looks in each of 50 runs.
//
// Each row removes the set after a number of refusals, as a wait killed
// during its replace leaves it.
func TestSeenStepSpendsEachBudgetOnce(t *testing.T) {
	const try = 444 * time.Millisecond // of a look and of a replace
	for _, c := range []struct {
		name                   string
		missingAfter           int // refusals before the set goes missing
		refused                int // replaces refused before one lands; 0: all
		wantRenames, wantLooks int
	}{
		{"missing from the start", 0, 0, 50, 50 + 49},
		{"missing after ten refusals", 10, 0, 50, 50 + 39},
		{"missing at the last run", 49, 0, 50, 50},
		{"missing from the start, one brief refusal", 0, 1, 2, 50 + 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			seen := leftTemp(t)
			if c.missingAfter > 0 {
				if err := writeSeen(seen, seenFile{Owner: "older"}); err != nil {
					t.Fatal(err)
				}
			}
			renames, looks := refuseFor(t, try), 0
			refuse := renameSeen
			renameSeen = func(from, to string) error {
				if c.refused > 0 && *renames == c.refused {
					*renames++
					time.Sleep(try)
					return os.Rename(from, to)
				}
				err := refuse(from, to)
				if *renames == c.missingAfter {
					os.Remove(seen)
				}
				return err
			}
			withLook(t, func(string) bool {
				looks++
				time.Sleep(try)
				return looks <= endless
			})
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				err := claimSeen(context.Background(), seen, "newest")
				took := time.Since(began)
				if (c.refused == 0) != errors.Is(err, errRefused) || c.refused > 0 && err != nil ||
					*renames != c.wantRenames || looks != c.wantLooks {
					t.Fatalf("%d replaces and %d looks in %v, %v; want %d and %d",
						*renames, looks, took, err, c.wantRenames, c.wantLooks)
				}
				// The pauses: one before each look of the wait but the first,
				// and one before each run of the step but the first.
				if want := time.Duration(looks+*renames)*try + time.Duration(49+*renames-1)*seenInUsePause; took != want {
					t.Fatalf("ended after %v, want %v", took, want)
				}
			})
			if c.refused > 0 {
				if got := seenOwner(t, seen); got.Owner != "newest" {
					t.Fatalf("the seen set: %+v", got)
				}
			}
		})
	}
}

// A set this step found after its wait for a left temporary file, and that
// then goes missing during another wait's replace, is not taken as absent,
// although the budget for looks is spent: the run counts as refused, and the
// next one reads the set that landed. A set taken as absent there would be
// replaced by an empty one, and its escalations told twice.
func TestSeenStepKeepsASetReplacedAfterTheLooksAreSpent(t *testing.T) {
	seen := leftTemp(t)
	other := seenFile{Owner: "other", Seen: []string{"ffffffff-0110"}}
	renames, looks := 0, 0
	rename, inUse := renameSeen, seenInUse
	t.Cleanup(func() { renameSeen, seenInUse = rename, inUse })
	seenInUse = func(err error) bool { return errors.Is(err, errRefused) || inUse(err) }
	renameSeen = func(from, to string) error {
		switch renames++; renames {
		case 1: // the other wait claims the set and has it open
			b, _ := json.Marshal(other)
			if err := os.WriteFile(seen, b, 0o600); err != nil {
				t.Error(err)
			}
			return errRefused
		case 2: // the other wait's next replace begins
			if err := os.Remove(seen); err != nil {
				t.Error(err)
			}
			return errRefused
		}
		return os.Rename(from, to)
	}
	withLook(t, func(string) bool {
		looks++
		if looks == 203 { // the second run that finds the set missing: the replace lands
			if err := playReplace(seen, other); err != nil {
				t.Error(err)
			}
		}
		return looks <= endless
	})
	synctest.Test(t, func(t *testing.T) {
		err := claimSeen(context.Background(), seen, "newest")
		if err != nil || renames != 3 || looks != 203 {
			t.Fatalf("%d replaces and %d looks, %v; want 3 and 203, and no error", renames, looks, err)
		}
	})
	if got := seenOwner(t, seen); got.Owner != "newest" || !slices.Equal(got.Seen, other.Seen) {
		t.Fatalf("the seen set after the claim: %+v, want the other wait's escalations kept", got)
	}
}

// The same when the set is found just before the looks are spent: the run
// that meets the next replace has only a few looks left, or one, so it does
// not take the set as absent either. The other wait's first replace lands in
// a look near the end of the budget (201 looks on this clock), its second one
// begins with the refusal of the claim and takes four looks.
func TestSeenStepKeepsASetFoundNearTheEndOfTheLooks(t *testing.T) {
	for _, found := range []int{150, 197, 198, 199, 200} {
		t.Run(fmt.Sprint(found), func(t *testing.T) {
			seen := leftTemp(t)
			other := seenFile{Owner: "other", Seen: []string{"ffffffff-0111"}}
			renames, looks := 0, 0
			rename, inUse := renameSeen, seenInUse
			t.Cleanup(func() { renameSeen, seenInUse = rename, inUse })
			seenInUse = func(err error) bool { return errors.Is(err, errRefused) || inUse(err) }
			renameSeen = func(from, to string) error {
				if renames++; renames > 1 {
					return os.Rename(from, to)
				}
				if err := os.Remove(seen); err != nil {
					t.Error(err)
				}
				return errRefused
			}
			withLook(t, func(string) bool {
				looks++
				if looks == found || looks == found+4 {
					if err := playReplace(seen, other); err != nil {
						t.Error(err)
					}
				}
				return looks <= endless
			})
			synctest.Test(t, func(t *testing.T) {
				err := claimSeen(context.Background(), seen, "newest")
				if err != nil || renames != 2 || looks != found+4 {
					t.Errorf("%d replaces and %d looks, %v; want 2 and %d, and no error", renames, looks, err, found+4)
				}
			})
			if got := seenOwner(t, seen); got.Owner != "newest" || !slices.Equal(got.Seen, other.Seen) {
				t.Fatalf("the seen set after the claim: %+v, want the other wait's escalations kept", got)
			}
		})
	}
}
