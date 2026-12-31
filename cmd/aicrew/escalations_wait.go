package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BlackVS/aicrew/internal/architect"
	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/opapi"
)

// aicrew escalations wait: the architect session is told of an escalation
// without a command run by hand (docs/DESIGN-CONTROL-PLANE.md, section
// 7.7, D21 to D24). It reads the open escalations on the existing list
// route every interval and returns with those this directory has not been
// told of. The seen set is a local file: answered escalations leave it on
// each complete read of every team, and the only state that ends an
// escalation is aicrewd's recorded answer.

const (
	// waitDefaultInterval and waitMinInterval are D21's 60 and 15 seconds,
	// in units of waitUnit.
	waitDefaultInterval = 60
	waitMinInterval     = 15
	// waitMaxFailures is how many failed reads in a row end the wait.
	waitMaxFailures = 5
	// waitListBound is the list route's bound (ListEscalations, newest
	// first): a list this long may leave older open escalations out.
	waitListBound = 200
)

// waitUnit is the interval's unit; tests shorten it.
var waitUnit = time.Second

// seenInUseTries and seenInUseBound bound each of the two waits of a step on
// the seen set, for a refusal and for a replace in flight: Windows only. A
// wait ends only after at least that many tries and at least that time, so a
// slow machine makes as many tries as the number says. The most tries seen in
// ordinary contention was 13, so the number makes a false end unlikely, not
// impossible. Tests change them.
var (
	seenInUseTries = 50
	seenInUseBound = 2 * time.Second
)

// seenInUsePause is the pause between two such tries.
const seenInUsePause = 10 * time.Millisecond

// renameSeen and seenInUse are os.Rename and fileInUse; tests replace them
// to refuse one replace on every platform.
var (
	renameSeen = os.Rename
	seenInUse  = fileInUse
)

// waitSuperseded is the exit code of a wait whose seen set a newer wait in
// the same directory took over.
const waitSuperseded = 3

// seenFile is the seen set as written: the IDs this directory was told of
// and that were still open at the last read, and the wait that owns the
// set. Only the directory's newest wait records anything: a wait left
// running by an ended session finds another owner on its next read and
// ends, so it never takes an escalation from the session that is there.
type seenFile struct {
	Owner string   `json:"owner,omitempty"`
	Seen  []string `json:"seen"`
}

// runEscalationsWait is aicrew escalations wait: 0 when it returns with new
// escalations, 1 when the reads failed waitMaxFailures times in a row or
// the seen set cannot be kept, 2 on a usage error, 3 when a newer wait in
// the same directory took the seen set over.
func runEscalationsWait(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("aicrew escalations wait", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cn := addConn(fs)
	team := fs.String("team", "", "the team's ID; every team the credential reads without it")
	interval := fs.Int("interval", waitDefaultInterval, "seconds between two reads, at least 15")
	seenPath := fs.String("seen", "", "the seen set's file")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || *interval < waitMinInterval {
		fmt.Fprint(stderr, escalationsUsage)
		return 2
	}
	if *seenPath = orEnv(seenPath, "AICREW_ESCALATIONS_SEEN"); *seenPath == "" {
		*seenPath = filepath.FromSlash(architect.SeenFile)
	}
	cl, ok := cn.connect(stderr)
	if !ok {
		return 1
	}
	q := url.Values{"open": {"1"}}
	if *team != "" {
		q.Set("team", *team)
	}
	list := func(ctx context.Context) ([]opapi.Escalation, error) {
		var open []opapi.Escalation
		err := cl.Get(ctx, opapi.EscalationsPath, q, &open)
		return open, err
	}
	return waitEscalations(ctx, list, *seenPath, *team == "", time.Duration(*interval)*waitUnit, stdout, stderr)
}

// waitEscalations takes the seen set over, then reads the open escalations
// until one is outside the set, records the new ones and prints them,
// oldest first. It ends without recording anything once a newer wait owns
// the set. everyTeam says the list is not narrowed to one team: only such a
// list, when complete, shows which seen escalations were answered.
func waitEscalations(ctx context.Context, list func(context.Context) ([]opapi.Escalation, error),
	seenPath string, everyTeam bool, every time.Duration, stdout, stderr io.Writer) int {
	var mark [16]byte
	if _, err := rand.Read(mark[:]); err != nil {
		return failed(stderr, err)
	}
	owner := hex.EncodeToString(mark[:])
	if err := claimSeen(ctx, seenPath, owner); err != nil {
		return seenFailed(ctx, stderr, err)
	}
	failures := 0
	for {
		open, err := list(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return failed(stderr, ctx.Err())
			}
			failures++
			if failures >= waitMaxFailures {
				return failed(stderr, fmt.Errorf("the open escalations could not be read %d times in a row: %w", failures, err))
			}
		} else {
			failures = 0
			// Each try reads the set and checks the owner again: a refused
			// replace is never repeated on a check older than the refusal,
			// so it cannot undo a newer wait's claim.
			var fresh []opapi.Escalation
			superseded := false
			err := retryInUse(ctx, func(st *seenStep) error {
				cur, err := readSeen(ctx, st, seenPath)
				if err != nil {
					return err
				}
				if superseded = cur.Owner != owner; superseded {
					return nil
				}
				var kept []string
				kept, fresh = splitSeen(open, cur.Seen, everyTeam && len(open) < waitListBound)
				if len(fresh) == 0 && len(kept) == len(cur.Seen) {
					return nil
				}
				next := kept
				for _, e := range fresh {
					next = append(next, e.ID)
				}
				return writeSeen(seenPath, seenFile{Owner: owner, Seen: next})
			})
			if err != nil {
				return seenFailed(ctx, stderr, err)
			}
			if superseded {
				fmt.Fprintln(stderr, "aicrew: a newer escalations wait took this directory's seen set; this one ends and records nothing")
				return waitSuperseded
			}
			if len(fresh) > 0 {
				for _, e := range fresh {
					fmt.Fprintln(stdout, escalationLine(e))
				}
				return 0
			}
		}
		select {
		case <-ctx.Done():
			return failed(stderr, ctx.Err())
		case <-time.After(every):
		}
	}
}

// splitSeen returns the seen IDs to keep, and the open escalations not seen
// yet, oldest first (the route answers newest first). A seen ID absent from
// the list is dropped only when the list is complete: a list cut at the
// route's bound leaves out older open escalations, so absence there does
// not mean answered.
func splitSeen(open []opapi.Escalation, seen []string, complete bool) (kept []string, fresh []opapi.Escalation) {
	isOpen := map[string]bool{}
	for _, e := range open {
		isOpen[e.ID] = true
	}
	kept = []string{}
	for _, id := range seen {
		if isOpen[id] || !complete {
			kept = append(kept, id)
		}
	}
	for i := len(open) - 1; i >= 0; i-- {
		if !slices.Contains(kept, open[i].ID) {
			fresh = append(fresh, open[i])
		}
	}
	return kept, fresh
}

// escalationLine is one escalation on one line, its text without terminal
// escapes or line breaks: the coordinator wrote it.
func escalationLine(e opapi.Escalation) string {
	id := e.ID
	if len(id) > 13 {
		id = id[:13]
	}
	line := fmt.Sprintf("escalation %s team %s task %s/%s %s %s: %s",
		id, e.TeamID, e.Task.ProjectID, e.Task.TaskID, e.Category, e.Urgency, e.Question)
	return strings.Join(strings.Fields(forge.CleanText(line)), " ")
}

// seenFailed ends the wait on an error of the seen set, or, when the
// context ended during a retry, as a wait whose context ended does.
func seenFailed(ctx context.Context, stderr io.Writer, err error) int {
	if ctx.Err() != nil {
		return failed(stderr, ctx.Err())
	}
	return failed(stderr, err)
}

// claimSeen marks the seen set as owner's, keeping what it holds. Each try
// reads the set again: a refused replace is never repeated on a read older
// than the refusal.
func claimSeen(ctx context.Context, path, owner string) error {
	return retryInUse(ctx, func(st *seenStep) error {
		claim, err := readSeen(ctx, st, path)
		if err != nil {
			return err
		}
		claim.Owner = owner
		return writeSeen(path, claim)
	})
}

// seenBudget is what one wait may use: its tries, and its time from the
// first of them.
type seenBudget struct {
	first time.Time
	tries int
}

// use counts one try and reports whether the budget is spent with it.
func (b *seenBudget) use() bool {
	if b.tries++; b.tries == 1 {
		b.first = time.Now()
	}
	return b.tries >= seenInUseTries && time.Since(b.first) >= seenInUseBound
}

// seenStep holds the two budgets of one step on the seen set. Neither is
// renewed by the other, so a step that meets both waits ends after their sum:
// a look inside a later run of the step does not begin a new wait.
type seenStep struct {
	refusals seenBudget // runs of the step that were refused
	looks    seenBudget // looks that found a replace in flight
	refused  error      // the last refusal
	there    bool       // this step has found the set, and no run has called it absent since
}

// retryInUse runs op again, until the budget for refusals is spent, while it
// fails because another wait has the seen set open (fileInUse: Windows only).
// It stops early when ctx ends. op does its own reads and checks: a retry
// repeats them, never only the step that was refused. It is the only retry
// of a refusal, so a step that stays refused ends after one bound.
func retryInUse(ctx context.Context, op func(*seenStep) error) error {
	st := &seenStep{}
	for {
		err := op(st)
		if !seenInUse(err) || st.refusals.use() {
			return err
		}
		st.refused = err
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(seenInUsePause):
		}
	}
}

// readSeen reads the seen set. A refused read fails, for the caller's
// retryInUse. Where seenReplacing is set (Windows), another wait's replace
// leaves a moment in which the set is missing to a reader while that wait's
// temporary file is there (writeSeen). There a missing set is absent only
// when a read misses after each of two looks that found no replace in
// flight: every look is followed by a read, so the answer always comes from
// a read. A look that finds a replace waits for it, until the step's budget
// for looks is spent and one last read is made, so a temporary file a killed
// wait left behind costs that bound once in a step. A later run of the step
// makes its one look and does not wait again. A set that this step has found
// is absent only to a run that made all the looks itself: to any other, which
// had fewer or none left, another wait may be replacing it now, and the run
// counts as refused. Elsewhere a rename is atomic, and a missing set is
// absent at once.
func readSeen(ctx context.Context, st *seenStep, path string) (seenFile, error) {
	f := seenFile{Seen: []string{}}
	b, err := os.ReadFile(path)
	whole, last := st.looks.tries == 0, false // whole: this run has all the looks
	for quiet := 0; errors.Is(err, fs.ErrNotExist) && seenReplacing != nil && quiet < 2 && !last; b, err = os.ReadFile(path) {
		if !seenReplacing(path) {
			quiet++
			continue
		}
		if last = st.looks.use(); last {
			continue
		}
		select {
		case <-ctx.Done():
			return f, fmt.Errorf("the seen set %s: %w", path, ctx.Err())
		case <-time.After(seenInUsePause):
		}
	}
	if errors.Is(err, fs.ErrNotExist) {
		if last && !whole && st.there {
			return f, st.refused
		}
		st.there = false
		return f, nil
	}
	st.there = true
	if err != nil {
		return f, fmt.Errorf("the seen set %s: %w", path, err)
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return f, fmt.Errorf("the seen set %s is not readable (remove it to be told of every open escalation again): %w", path, err)
	}
	if f.Seen == nil {
		f.Seen = []string{}
	}
	return f, nil
}

// replacing says whether a replace of the seen set at path is in flight:
// writeSeen's temporary file (path + ".*.tmp") is there. The directory is
// listed, not globbed, so a home whose path holds a pattern character is
// read the same, and the name is matched in any case, as Windows names it.
func replacing(path string) bool {
	entries, _ := os.ReadDir(filepath.Dir(path))
	prefix := filepath.Base(path) + "."
	for _, e := range entries {
		if n := e.Name(); len(n) > len(prefix)+len(".tmp") && strings.EqualFold(n[:len(prefix)], prefix) &&
			strings.EqualFold(n[len(n)-len(".tmp"):], ".tmp") {
			return true
		}
	}
	return false
}

// writeSeen replaces the seen set whole, owner-only, through a temporary
// file of its own, so two waits writing at once never mix their contents.
// A replace Windows refuses removes the temporary file and fails; the
// caller retries from its own read (retryInUse).
func writeSeen(path string, f seenFile) error {
	b, _ := json.MarshalIndent(f, "", "  ")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("the seen set %s: %w", path, err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("the seen set %s: %w", path, err)
	}
	_, werr := tmp.Write(append(b, '\n'))
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = renameSeen(tmp.Name(), path)
	}
	if werr != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("the seen set %s: %w", path, werr)
	}
	return nil
}
