package gatecheck

// The gates read from aicrewd's store and the hub's board (aicrew task
// 01a2607b-34f3, part 2): G2 and G13 from what the store holds of the
// attempt, G7 from the forge's comments by the account the project's review
// gates record names, G8 and G9 from the task's review records through the
// hub's review.read (counted by package reviewcount), and G10 from the
// task's typed size.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/hubteams"
	"github.com/BlackVS/aicrew/internal/reviewcount"
)

// Attempt is what aicrewd's store holds of the attempt the check is for,
// and how the repository the hub binds to its project now (the team's live
// read) compares with the attempt's.
type Attempt struct {
	ID             string
	ServiceID      string
	TeamID         string
	TaskProject    string
	TaskID         string
	State          string
	Phase          string
	AcceptedResult int64
	// AcceptedHead is the head the accept named and the hub read on the
	// forge; "" when none was checked (store.Attempt.AcceptedHead).
	AcceptedHead string
	LatestResult int64
	Stop         string
	Branch       string
	// StepPending says a step of the attempt is in flight, as the store
	// says it (store.Attempt.StepPending).
	StepPending bool
	// BindingUnread says the team's live read did not answer; Unbound that
	// the hub binds no repository of the project to the team now;
	// BindingChanged that it binds another one than the attempt's, by kind,
	// URL or access (the comparison offer and claim make).
	BindingUnread  bool
	Unbound        bool
	BindingChanged bool
	// Authors are the aimem users no internal review may come from, and
	// Unmapped the workers among them with no verified aimem identity
	// (store.ReviewSubject).
	Authors  []string
	Unmapped []string
}

// ReviewGates is a project's review gates record as the hub's peer read
// gives it. Status is "set" or "not_set"; ExternalReview "required", "none"
// or "" for null; Reviewer the reviewer's forge login, "" for null.
// Repository says the same project entry carries a repository.
type ReviewGates struct {
	Status         string
	ExternalReview string
	Reviewer       string
	Repository     bool
}

// Board is the hub's peer reads the board gates need.
type Board interface {
	ReviewGates(ctx context.Context, teamID, project string) (ReviewGates, error)
	// TaskSize is task.read's size exactly as the hub sent it: nil when the
	// answer has no size key, the JSON null when no size is set.
	TaskSize(ctx context.Context, project, taskID string) (json.RawMessage, error)
	TaskReviews(ctx context.Context, teamID, project, taskID string) (hubteams.TaskReviews, error)
	RoleHolders(ctx context.Context, teamID string) (hubteams.RoleHolders, error)
}

// ErrNoPeerRead is a value the hub's peer reads do not carry: aimem's
// release that adds it is not in use, or aicrewd holds no credential for
// it.
var ErrNoPeerRead = errors.New("the hub's peer reads do not carry it")

// ErrNoTaskRead is a task size asked of a hub binding with no task.read
// credential: a binding of the six per-operation files (aicrew task
// 01a27602-e8f8). Its text is G10's sentence.
var ErrNoTaskRead = errors.New("the hub binding has no task.read credential: move it to one peer credential (aicrew hub add)")

// The store's attempt states and phases the gates name.
const (
	attemptRunning  = "running"
	phaseAccepted   = "accepted"
	phaseFinalized  = "finalized"
	verdictReady    = "READY_FOR_HUMAN_MERGE"
	notReadAttempt  = "not read: no attempt was given"
	gatesNotForm    = "the project's review gates record is not in a form the hub reads"
	sizeNotCarried  = "the hub's board read gives no typed size for the task"
	ownerRiskPrefix = "OWNER-RISK:"
)

// stored is G13 and the parts of G2 that need no forge read.
func (k *check) stored() {
	a := k.r.Attempt
	if a == nil {
		for _, g := range []string{GateAttempt, GateExternal, GateInternal, GateArchitect, GateSize, GateStop} {
			k.a.set(g, Unknown, notReadAttempt)
		}
		return
	}
	switch a.Stop {
	case "":
		k.a.set(GateStop, Pass, "no stop of attempt %s is requested", a.ID)
	case "requested", "confirmed":
		k.a.set(GateStop, Person, "a stop of attempt %s is %s: it is never merged", a.ID, a.Stop)
	default:
		k.a.set(GateStop, Unknown, "the stop state of attempt %s is not one the hub reads", a.ID)
	}
	switch {
	case a.State != attemptRunning:
		k.a.set(GateAttempt, Fail, "attempt %s is no longer open: it is %s", a.ID, a.State)
	case a.StepPending:
		k.a.set(GateAttempt, Unknown, "a step of attempt %s is in flight; the gate reads it once it settles", a.ID)
	case a.Phase == phaseFinalized:
		k.a.set(GateAttempt, Fail, "attempt %s is no longer open: its accepted result is finalized", a.ID)
	case a.Phase != phaseAccepted:
		k.a.set(GateAttempt, Fail, "attempt %s has no accepted result: its phase is %s", a.ID, a.Phase)
	case a.AcceptedResult < 1 || a.LatestResult != a.AcceptedResult:
		k.a.set(GateAttempt, Fail, "a result of attempt %s was submitted after the accepted one: the coordinator reviews it first", a.ID)
	case a.BindingUnread:
		k.a.set(GateAttempt, Unknown, "the hub's binding of project %s could not be read", k.r.ProjectID)
	case a.Unbound:
		k.a.set(GateAttempt, Person, "the hub binds no repository of project %s to the attempt's team now", k.r.ProjectID)
	case a.BindingChanged:
		k.a.set(GateAttempt, Person, "attempt %s's repository is not the one the hub binds to project %s now", a.ID, k.r.ProjectID)
	}
}

// acceptNoHead is G2 for an accept that named no head the hub checked.
const acceptNoHead = "the accept of attempt %s names no head the hub checked: it was recorded before " +
	"the hub read accepted heads, or without a forge identity for project %s"

// branch is the rest of G2: the pull request is on the attempt's branch.
func (k *check) branch() {
	a := k.r.Attempt
	if a == nil || k.a.has(GateAttempt) {
		return
	}
	if k.pull.Head != a.Branch {
		k.a.set(GateAttempt, Person, "pull request %d's head branch is %s, not attempt %s's branch %s",
			k.r.Number, shown(k.pull.Head), a.ID, shown(a.Branch))
		return
	}
	switch {
	case a.AcceptedHead == "":
		k.a.set(GateAttempt, Person, acceptNoHead, a.ID, k.r.ProjectID)
	case k.pull.HeadCommit != a.AcceptedHead:
		k.a.set(GateAttempt, Fail, "pull request %d is at %s, not at the head the coordinator accepted (%s): "+
			"the coordinator reviews it again", k.r.Number, k.pull.HeadCommit, a.AcceptedHead)
	default:
		k.a.set(GateAttempt, Pass, "accepted result %d of attempt %s at %s, pull request %d on its branch %s",
			a.AcceptedResult, a.ID, a.AcceptedHead, k.r.Number, shown(a.Branch))
	}
}

// boardGates is G7 to G10 at H.
func (k *check) boardGates(ctx context.Context) {
	a := k.r.Attempt
	if a == nil {
		return
	}
	if k.Board == nil {
		for _, g := range []string{GateExternal, GateInternal, GateArchitect, GateSize} {
			k.a.set(g, Unknown, "the hub's peer reads are not configured")
		}
		return
	}
	external := k.external(ctx)
	size := k.size(ctx, a)
	k.internal(ctx, a, external, size)
}

// gatesState is what G7 learned of the record: whether the project
// requires an external review, does not, or is not known to.
type gatesState int

const (
	gatesUnknown gatesState = iota
	gatesRequired
	gatesNone
)

// external is G7.
func (k *check) external(ctx context.Context) gatesState {
	r := k.r
	g, err := k.Board.ReviewGates(ctx, r.Attempt.TeamID, r.ProjectID)
	switch {
	case errors.Is(err, ErrNoPeerRead):
		k.a.set(GateExternal, Unknown, "the project's review gates record cannot be read through the hub's peer read")
		return gatesUnknown
	case err != nil:
		k.a.set(GateExternal, Unknown, "the project's review gates record could not be read: %s", shown(err.Error()))
		return gatesUnknown
	}
	switch {
	case g.Status == "not_set" && g.ExternalReview == "" && g.Reviewer == "":
		k.a.set(GateExternal, Unknown, "the project's review gates record is not set")
		return gatesUnknown
	case g.Status != "set":
		k.a.set(GateExternal, Unknown, gatesNotForm)
		return gatesUnknown
	case g.ExternalReview == "none" && g.Reviewer == "":
		k.a.set(GateExternal, Pass, "not a gate: the project requires no external review")
		return gatesNone
	case g.ExternalReview != "required" || g.Reviewer == "":
		k.a.set(GateExternal, Unknown, gatesNotForm)
		return gatesUnknown
	case !g.Repository:
		k.a.set(GateExternal, Unknown, "the review gates record requires an external review, and the project has no repository")
		return gatesRequired
	case strings.EqualFold(g.Reviewer, k.pull.Author):
		k.a.set(GateExternal, Person, "the external reviewer's account %s opened pull request %d", shown(g.Reviewer), r.Number)
		return gatesRequired
	}
	comments, err := k.Client.HubComments(ctx, r.Host, r.Forge, k.use.Token, r.Path, r.Number)
	if err != nil {
		k.a.set(GateExternal, Unknown, "the comments of pull request %d could not be read", r.Number)
		return gatesRequired
	}
	value, text := judgeExternal(g.Reviewer, comments, r.Head)
	k.a.set(GateExternal, value, "%s", text)
	return gatesRequired
}

// judgeExternal is G7's cell for the reviewer's comments at head: the
// reviewer's latest review comment that names head by its full SHA
// decides, latest by its created_at and never by the list's order; an
// edited review comment of the reviewer at head fails; a time that does not
// parse, or two latest comments with one time and different verdicts, is
// unknown; a review comment by any other account is never counted.
func judgeExternal(reviewer string, comments []forge.HubComment, head string) (string, string) {
	var latest *forge.ReviewHeader
	var latestAt time.Time
	var latestBody, older, short string
	edited, badTime, tie, others := false, false, false, 0
	for _, c := range comments {
		h, _, _ := forge.ReadReview(c.Body, head)
		if h == nil {
			continue
		}
		if !strings.EqualFold(c.Author, reviewer) {
			others++
			continue
		}
		switch {
		case h.Head == head:
			if c.UpdatedAt != c.CreatedAt {
				edited = true
			}
			at, err := time.Parse(time.RFC3339, c.CreatedAt)
			switch {
			case err != nil:
				badTime = true
			case latest == nil || at.After(latestAt):
				latest, latestAt, latestBody, tie = h, at, c.Body, false
			case at.Equal(latestAt) && h.Verdict != latest.Verdict:
				tie = true
			case at.Equal(latestAt) && ownerRisk(c.Body):
				latestBody = c.Body
			}
		case strings.HasPrefix(head, h.Head):
			short = h.Head
		default:
			older = h.Head
		}
	}
	note := ""
	if others > 0 {
		note = " (review comments by other accounts are never counted)"
	}
	rv := shown(reviewer)
	switch {
	case edited:
		return Fail, "a review comment from " + rv + " at " + head + " was edited after it was posted, so it is not counted"
	case badTime:
		return Unknown, "the time of a review comment from " + rv + " at " + head + " could not be read"
	case tie:
		return Unknown, "the latest review comments from " + rv + " at " + head + " carry one time and different verdicts"
	case latest == nil && short != "":
		return Fail, "the external review from " + rv + " names the head by the abbreviation " + shown(short) + "; it must name the full SHA " + head
	case latest == nil && older != "":
		return Fail, "the external review from " + rv + " names the older head " + shown(older) + "; a re-review at " + head + " is needed"
	case latest == nil:
		return Fail, "no external review from " + rv + " names the head " + head + note
	case latest.Verdict == verdictReady && ownerRisk(latestBody):
		return Person, "the external review from " + rv + " at " + head + " carries an owner-risk line: a person merges"
	case latest.Verdict == verdictReady:
		return Pass, "external review READY from " + rv + " at " + head
	case latest.Verdict == "":
		return Fail, "the external review from " + rv + " at " + head + " names no verdict"
	}
	return Fail, "the external review from " + rv + " at " + head + " is " + shown(latest.Verdict)
}

// ownerRisk says a review body holds an owner-risk line.
func ownerRisk(body string) bool {
	for _, l := range strings.Split(forge.CleanText(body), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), ownerRiskPrefix) {
			return true
		}
	}
	return false
}

// The task sizes; M and up need the architect's review.
var (
	smallSizes = []string{"XS", "S"}
	largeSizes = []string{"M", "L", "XL"}
)

// maxSizeShown bounds a size value that is repeated back.
const maxSizeShown = 16

// size is G10; it answers the size, or "" when it is not known. The value
// is read from task.read's answer as sent: a string of one of the five
// sizes, exactly; null is no size; anything else is repeated back only as
// a quoted string cut to maxSizeShown characters, or by its kind.
func (k *check) size(ctx context.Context, a *Attempt) string {
	raw, err := k.Board.TaskSize(ctx, a.TaskProject, a.TaskID)
	if err != nil {
		switch {
		case errors.Is(err, ErrNoPeerRead):
			k.a.set(GateSize, Unknown, sizeNotCarried)
		case errors.Is(err, ErrNoTaskRead):
			k.a.set(GateSize, Unknown, "%s", ErrNoTaskRead.Error())
		default:
			k.a.set(GateSize, Unknown, "the task's size could not be read: %s", shown(err.Error()))
		}
		return ""
	}
	var v any
	if raw == nil {
		k.a.set(GateSize, Unknown, sizeNotCarried)
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		k.a.set(GateSize, Unknown, "the task's size is not JSON the hub's read gives")
		return ""
	}
	s, isString := v.(string)
	switch {
	case v == nil:
		k.a.set(GateSize, Unknown, "the task has no size set")
	case !isString:
		k.a.set(GateSize, Unknown, "the task's size is %s, not one of XS, S, M, L, XL", kindOf(v))
	case slices.Contains(smallSizes, s):
		k.a.set(GateSize, Pass, "size %s", s)
		return s
	case slices.Contains(largeSizes, s):
		k.a.set(GateSize, Pass, "size %s: an architect review is required", s)
		return s
	default:
		k.a.set(GateSize, Unknown, "the task's size %s is not one of XS, S, M, L, XL", shownCut(s, maxSizeShown))
	}
	return ""
}

// kindOf names a decoded JSON value that is not a string, never showing it.
func kindOf(v any) string {
	switch v := v.(type) {
	case bool:
		return strconv.FormatBool(v)
	case json.Number:
		return "a number"
	case map[string]any:
		return "an object"
	case []any:
		return "a list"
	}
	return "a value of another kind"
}

// shownCut quotes s cut to n characters, marking a cut.
func shownCut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return strconv.Quote(s)
	}
	return strconv.Quote(string(r[:n])) + " (cut)"
}

// internal is G8 and G9, from one read of the task's review records counted
// at H.
func (k *check) internal(ctx context.Context, a *Attempt, external gatesState, size string) {
	both := func(value, format string, args ...any) {
		k.a.set(GateInternal, value, format, args...)
		k.a.set(GateArchitect, value, format, args...)
	}
	if len(a.Unmapped) > 0 {
		both(Unknown, "an author of the pull request has no verified aimem identity, so no internal review can be counted")
		return
	}
	read, err := k.Board.TaskReviews(ctx, a.TeamID, a.TaskProject, a.TaskID)
	if err != nil {
		both(Unknown, "the task's review records could not be read: %s", shown(err.Error()))
		return
	}
	res := reviewcount.Count(reviewcount.Input{ServiceID: a.ServiceID, TeamID: a.TeamID, AttemptID: a.ID,
		PullRequest: k.pull.URL, Head: k.r.Head, Authors: a.Authors}, read)
	sum := res.Summary
	switch sum.State {
	case "unknown":
		both(Unknown, "the internal reviews could not be counted: %s", shown(sum.Reason))
		return
	case "full":
		both(Person, "the task holds the most review records aimem keeps, so no later return could be written: a person merges")
		return
	case "blocked":
		for _, rec := range res.Records {
			if rec.Reason == reviewcount.Counted && rec.Verdict != verdictReady {
				both(Fail, "the internal review from %s at %s is %s", rec.Writer, k.r.Head, shown(rec.Verdict))
				return
			}
		}
		both(Fail, "an internal review at %s blocks", k.r.Head)
		return
	}
	if sum.OwnerRisk {
		both(Person, "a counted internal review at %s carries an owner-risk mark: a person merges", k.r.Head)
		return
	}
	ready := append(slices.Clone(sum.ReadyReviewer), sum.ReadyArchitect...)
	slices.Sort(ready)
	ready = slices.Compact(ready)
	switch {
	case external == gatesRequired:
		k.a.set(GateInternal, Pass, "not a gate: the project counts its external review")
	case len(ready) > 0:
		k.a.set(GateInternal, Pass, "internal review READY at %s from %s", k.r.Head, strings.Join(ready, ", "))
	default:
		k.internalNone(ctx, a)
	}
	k.architect(sum, ready, external, size)
}

// internalNone is G8 when nothing counted: person when no holder of the
// reviewer or architect role is outside the authors, else fail.
func (k *check) internalNone(ctx context.Context, a *Attempt) {
	h, err := k.Board.RoleHolders(ctx, a.TeamID)
	if err != nil {
		k.a.set(GateInternal, Unknown, "no internal review is counted at %s, and the team's role holders could not be read", k.r.Head)
		return
	}
	for _, x := range h.Holders {
		if (x.Role == "reviewer" || x.Role == "architect") && !slices.Contains(a.Authors, x.UserID) {
			k.a.set(GateInternal, Fail, "no internal review is counted at %s", k.r.Head)
			return
		}
	}
	k.a.set(GateInternal, Person, "no holder of the reviewer or architect role in the team is outside the authors: a person merges")
}

// architect is G9. An architect's READY counts when the architect is not
// the only writer counted for G8 where G8 is a gate: one user holding both
// roles gives one review, not two.
func (k *check) architect(sum reviewcount.Summary, ready []string, external gatesState, size string) {
	head := k.r.Head
	for _, arch := range sum.ReadyArchitect {
		if external == gatesRequired {
			k.a.set(GateArchitect, Pass, "architect review READY at %s from %s", head, arch)
			return
		}
		for _, other := range ready {
			if other != arch {
				k.a.set(GateArchitect, Pass, "architect review READY at %s from %s", head, arch)
				return
			}
		}
	}
	switch {
	case slices.Contains(smallSizes, size):
		k.a.set(GateArchitect, Pass, "not a gate: the task's size is %s", size)
	case size == "":
		k.a.set(GateArchitect, Unknown, "the task's size is not known, and no architect review is counted at %s", head)
	case len(sum.ReadyArchitect) > 0:
		k.a.set(GateArchitect, Fail, "the task is %s, and its only counted reviews at %s are one user's: one user holding both roles gives one review, not two", size, head)
	default:
		k.a.set(GateArchitect, Fail, "the task is %s: an architect review at %s is required", size, head)
	}
}
