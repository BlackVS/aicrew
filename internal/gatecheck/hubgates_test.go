package gatecheck

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/hubteams"
)

const (
	service  = "svc-1"
	team     = "team-1"
	attempt  = "att-1"
	taskID   = "task-1"
	pullURL  = "https://forge/pull/7"
	repoURL  = "https://forge/team/app.git"
	reviewer = "hands-bot"
	uRev     = "u-rev"
	uArch    = "u-arch"
	uDev     = "u-dev"
)

// fakeBoard is the hub's peer reads: one answer or error each.
type fakeBoard struct {
	gates      ReviewGates
	gatesErr   error
	size       json.RawMessage
	sizeErr    error
	reviews    []hubteams.Review
	reviewsErr error
	holders    []hubteams.RoleHolder
	holdersErr error
}

func (b *fakeBoard) ReviewGates(_ context.Context, teamID, p string) (ReviewGates, error) {
	if teamID != team || p != project {
		return ReviewGates{}, errors.New("another team or project")
	}
	return b.gates, b.gatesErr
}

func (b *fakeBoard) TaskSize(_ context.Context, p, id string) (json.RawMessage, error) {
	if p != project || id != taskID {
		return nil, errors.New("another task")
	}
	return b.size, b.sizeErr
}

func (b *fakeBoard) TaskReviews(_ context.Context, teamID, p, id string) (hubteams.TaskReviews, error) {
	if teamID != team || p != project || id != taskID {
		return hubteams.TaskReviews{}, errors.New("another task")
	}
	return hubteams.TaskReviews{ServiceID: service, TeamID: team, Project: project, TaskID: taskID, Reviews: b.reviews}, b.reviewsErr
}

func (b *fakeBoard) RoleHolders(_ context.Context, teamID string) (hubteams.RoleHolders, error) {
	return hubteams.RoleHolders{TeamID: teamID, Enabled: true, Holders: b.holders}, b.holdersErr
}

// rev is a review record of user with roles, at at.
func rev(seq int64, user, verdict, at string, roles ...string) hubteams.Review {
	if roles == nil {
		roles = []string{}
	}
	return hubteams.Review{ID: "r" + user, TaskID: taskID, TaskSequence: seq, Sequence: seq,
		Writer: hubteams.ReviewWriter{Kind: "user", UserID: user, Name: user},
		Team:   hubteams.ReviewTeam{ServiceID: service, TeamID: team}, Context: hubteams.ReviewContext{Mode: "personal"},
		At: time.Unix(seq, 0), Project: project, WriterRoles: roles,
		Record: hubteams.ReviewContent{PullRequest: pullURL, AttemptID: attempt, Subject: hubteams.ReviewSubject{Kind: "head", Value: at},
			Verdict: verdict, Level: "high"}}
}

// comment is a conversation comment of author.
// commentAt is a comment posted, and never edited, at the time given.
func commentAt(author, body, at string) map[string]any {
	c := comment(author, body)
	c["created_at"], c["updated_at"] = at, at
	return c
}

func comment(author, body string) map[string]any {
	return map[string]any{"id": 1, "body": body, "user": map[string]any{"login": author},
		"created_at": "2026-12-14T10:00:00Z", "updated_at": "2026-12-14T10:00:00Z"}
}

func externalReview(at, verdict string) string {
	return "[hands-bot review] reviewed at head " + at + "\n\nVERDICT\n" + verdict + "\n"
}

// hubEnv is an env where every gate passes: an accepted attempt on its
// branch, an external review READY at H from the record's reviewer, an M
// task with a reviewer's and an architect's READY at H.
func hubEnv(t *testing.T) (*env, *fakeBoard) {
	e := newEnv(t)
	e.reqHead = ""
	e.attempt = &Attempt{ID: attempt, ServiceID: service, TeamID: team, TaskProject: project, TaskID: taskID,
		State: "running", Phase: "accepted", AcceptedResult: 3, AcceptedHead: head, LatestResult: 3, Branch: "feat",
		Authors: []string{uDev}, Unmapped: []string{}}
	b := &fakeBoard{gates: ReviewGates{Status: "set", ExternalReview: "required", Reviewer: reviewer, Repository: true},
		size:    json.RawMessage(`"M"`),
		reviews: []hubteams.Review{rev(1, uRev, verdictReady, head, "reviewer"), rev(2, uArch, verdictReady, head, "architect")},
		holders: []hubteams.RoleHolder{{UserID: uRev, Role: "reviewer"}, {UserID: uArch, Role: "architect"}}}
	e.board = b
	e.f.comments = []map[string]any{comment(reviewer, externalReview(head, verdictReady))}
	return e, b
}

func wantAnswer(t *testing.T, a Answer, word string) {
	t.Helper()
	if a.Answer != word {
		t.Fatalf("answer %q, want %q: %+v", a.Answer, word, a.Results)
	}
}

// Every gate passes, and the answer is merge, naming the repository, the
// pull request and H once.
func TestWholeAnswerMerge(t *testing.T) {
	e, _ := hubEnv(t)
	a := e.check(t)
	want(t, a, GateAttempt, Pass, `accepted result 3 of attempt att-1 at `+head+`, pull request 7 on its branch "feat"`)
	want(t, a, GateExternal, Pass, `external review READY from "hands-bot" at `+head)
	want(t, a, GateInternal, Pass, "not a gate: the project counts its external review")
	want(t, a, GateArchitect, Pass, "architect review READY at "+head+" from u-arch")
	want(t, a, GateSize, Pass, "size M: an architect review is required")
	want(t, a, GateStop, Pass, "no stop of attempt att-1 is requested")
	want(t, a, GateState, Pass, "pull request 7 is open at "+head)
	wantAnswer(t, a, Merge)
	if a.Head != head || a.Repository != path || a.Number != 7 {
		t.Fatalf("answer names %s %s %d", a.Head, a.Repository, a.Number)
	}
	seen := map[string]bool{}
	for i, r := range a.Results {
		if r.Gate != Order[i] || seen[r.Gate] {
			t.Fatalf("result %d is %q", i, r.Gate)
		}
		seen[r.Gate] = true
	}
}

// The answer's word: person wins over unknown and fail, unknown over fail.
func TestAnswerPrecedence(t *testing.T) {
	e, b := hubEnv(t)
	e.attempt.Stop = "requested"      // person
	b.sizeErr = ErrNoPeerRead         // unknown (G10)
	e.f.comments = []map[string]any{} // fail (G7)
	wantAnswer(t, e.check(t), Person)
	e, b = hubEnv(t)
	b.sizeErr = ErrNoPeerRead
	b.gatesErr = ErrNoPeerRead
	e.attempt.LatestResult = 4 // fail (G2)
	wantAnswer(t, e.check(t), Unknown)
	e, _ = hubEnv(t)
	e.f.comments = []map[string]any{}
	wantAnswer(t, e.check(t), Fail)
}

// G2 and G13: what aicrewd's store holds of the attempt.
func TestStoredGates(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(a *Attempt)
		gate   string
		value  string
		text   string
	}{
		{"closed", func(a *Attempt) { a.State = "closed" }, GateAttempt, Fail, "attempt att-1 is no longer open: it is closed"},
		{"finalized", func(a *Attempt) { a.Phase = "finalized" }, GateAttempt, Fail, "attempt att-1 is no longer open: its accepted result is finalized"},
		{"submitted", func(a *Attempt) { a.Phase = "submitted" }, GateAttempt, Fail, "attempt att-1 has no accepted result: its phase is submitted"},
		{"working", func(a *Attempt) { a.Phase = "working" }, GateAttempt, Fail, "attempt att-1 has no accepted result: its phase is working"},
		{"a later result", func(a *Attempt) { a.LatestResult = 4 }, GateAttempt, Fail,
			"a result of attempt att-1 was submitted after the accepted one: the coordinator reviews it first"},
		{"no accepted result", func(a *Attempt) { a.AcceptedResult, a.LatestResult = 0, 0 }, GateAttempt, Fail,
			"a result of attempt att-1 was submitted after the accepted one: the coordinator reviews it first"},
		{"a step in flight", func(a *Attempt) { a.StepPending = true }, GateAttempt, Unknown,
			"a step of attempt att-1 is in flight; the gate reads it once it settles"},
		{"no binding now", func(a *Attempt) { a.Unbound = true }, GateAttempt, Person, "the hub binds no repository of project aicrew to the attempt's team now"},
		{"the binding unread", func(a *Attempt) { a.BindingUnread = true }, GateAttempt, Unknown,
			"the hub's binding of project aicrew could not be read"},
		{"another binding now", func(a *Attempt) { a.BindingChanged = true }, GateAttempt, Person,
			"attempt att-1's repository is not the one the hub binds to project aicrew now"},
		{"another branch", func(a *Attempt) { a.Branch = "feat-2" }, GateAttempt, Person,
			`pull request 7's head branch is "feat", not attempt att-1's branch "feat-2"`},
		{"an accept with no head checked", func(a *Attempt) { a.AcceptedHead = "" }, GateAttempt, Person,
			"the accept of attempt att-1 names no head the hub checked: it was recorded before the hub read accepted heads, " +
				"or without a forge identity for project aicrew"},
		{"the pull request moved past the accept", func(a *Attempt) { a.AcceptedHead = other }, GateAttempt, Fail,
			"pull request 7 is at " + head + ", not at the head the coordinator accepted (" + other + "): the coordinator reviews it again"},
		{"a stop requested", func(a *Attempt) { a.Stop = "requested" }, GateStop, Person, "a stop of attempt att-1 is requested: it is never merged"},
		{"a stop confirmed", func(a *Attempt) { a.Stop = "confirmed" }, GateStop, Person, "a stop of attempt att-1 is confirmed: it is never merged"},
		{"an unknown stop", func(a *Attempt) { a.Stop = "Requested" }, GateStop, Unknown, "the stop state of attempt att-1 is not one the hub reads"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, _ := hubEnv(t)
			c.change(e.attempt)
			a := e.check(t)
			want(t, a, c.gate, c.value, c.text)
			if a.Answer == Merge {
				t.Fatal("merge")
			}
		})
	}
	t.Run("no pull request known, the binding changed", func(t *testing.T) {
		e, _ := hubEnv(t)
		e.number = 0
		e.attempt.BindingChanged = true
		a := e.check(t)
		want(t, a, GateAttempt, Person, "attempt att-1's repository is not the one the hub binds to project aicrew now")
		want(t, a, GateExternal, Unknown, notReadNoPull)
		wantAnswer(t, a, Person)
	})
	t.Run("no pull request known", func(t *testing.T) {
		e, _ := hubEnv(t)
		e.number = 0
		a := e.check(t)
		want(t, a, GateAttempt, Fail, "no pull request is known for attempt att-1 yet")
		want(t, a, GateStop, Pass, "no stop of attempt att-1 is requested")
		for _, g := range []string{GateIdentity, GatePull, GateState, GateExternal, GateInternal, GateOneHead} {
			want(t, a, g, Unknown, notReadNoPull)
		}
		if e.f.reads != 0 || a.Head != "" {
			t.Fatalf("the forge was read: %d, %q", e.f.reads, a.Head)
		}
	})
	t.Run("no attempt", func(t *testing.T) {
		e := newEnv(t)
		a := e.check(t)
		for _, g := range []string{GateAttempt, GateExternal, GateInternal, GateArchitect, GateSize, GateStop} {
			want(t, a, g, Unknown, notReadAttempt)
		}
		wantAnswer(t, a, Unknown)
	})
	t.Run("a refused identity leaves the store's gates judged", func(t *testing.T) {
		e, _ := hubEnv(t)
		e.attempt.Stop = "requested"
		e.ids = fakeIDs{err: errors.New("down")}
		a := e.check(t)
		want(t, a, GateStop, Person, "a stop of attempt att-1 is requested: it is never merged")
		want(t, a, GateAttempt, Unknown, notReadIdentity)
	})
}

// H comes from the hub's read when the request names none, and every board
// gate is judged at it; a head that moves before the last read is G14's.
func TestHeadFromTheForge(t *testing.T) {
	e, _ := hubEnv(t)
	e.f.heads = []string{head, other}
	a := e.check(t)
	want(t, a, GateState, Pass, "pull request 7 is open at "+head)
	want(t, a, GateOneHead, Unknown, "the head moved during the check, from "+head+" to \""+other+"\"")
	wantAnswer(t, a, Unknown)
	t.Run("a draft names the head it is at", func(t *testing.T) {
		e, _ := hubEnv(t)
		e.f.pull["draft"] = true
		a := e.check(t)
		want(t, a, GateState, Fail, "pull request 7 is a draft")
		if a.Head != head {
			t.Fatalf("head %q, want %s", a.Head, head)
		}
	})
	t.Run("not a full SHA", func(t *testing.T) {
		e, _ := hubEnv(t)
		e.f.heads = []string{"abc"}
		a := e.check(t)
		want(t, a, GateState, Unknown, "the forge gave pull request 7 no full head commit")
		want(t, a, GateExternal, Unknown, notReadPull)
		if a.Head != "" {
			t.Fatalf("head %q", a.Head)
		}
	})
}

// G7: the record and the comments, by every state.
func TestExternalReview(t *testing.T) {
	for _, c := range []struct {
		name     string
		gates    ReviewGates
		gatesErr error
		comments []map[string]any
		value    string
		text     string
	}{
		{name: "no peer read", gatesErr: ErrNoPeerRead, value: Unknown,
			text: "the project's review gates record cannot be read through the hub's peer read"},
		{name: "read refused", gatesErr: errors.New("hub_unavailable"), value: Unknown,
			text: `the project's review gates record could not be read: "hub_unavailable"`},
		{name: "not set", gates: ReviewGates{Status: "not_set"}, value: Unknown, text: "the project's review gates record is not set"},
		{name: "not set with a value", gates: ReviewGates{Status: "not_set", ExternalReview: "none"}, value: Unknown, text: gatesNotForm},
		{name: "another status", gates: ReviewGates{Status: "Set", ExternalReview: "none"}, value: Unknown, text: gatesNotForm},
		{name: "set with null", gates: ReviewGates{Status: "set"}, value: Unknown, text: gatesNotForm},
		{name: "required without reviewer", gates: ReviewGates{Status: "set", ExternalReview: "required", Repository: true}, value: Unknown, text: gatesNotForm},
		{name: "none with reviewer", gates: ReviewGates{Status: "set", ExternalReview: "none", Reviewer: reviewer}, value: Unknown, text: gatesNotForm},
		{name: "another spelling", gates: ReviewGates{Status: "set", ExternalReview: "Required", Reviewer: reviewer, Repository: true}, value: Unknown, text: gatesNotForm},
		{name: "none", gates: ReviewGates{Status: "set", ExternalReview: "none"}, value: Pass, text: "not a gate: the project requires no external review"},
		{name: "no repository", gates: ReviewGates{Status: "set", ExternalReview: "required", Reviewer: reviewer}, value: Unknown,
			text: "the review gates record requires an external review, and the project has no repository"},
		{name: "the reviewer opened it", gates: ReviewGates{Status: "set", ExternalReview: "required", Reviewer: "DEV", Repository: true}, value: Person,
			text: `the external reviewer's account "DEV" opened pull request 7`},
		{name: "no review", comments: []map[string]any{comment("dev", "a note")}, value: Fail,
			text: `no external review from "hands-bot" names the head ` + head},
		{name: "the format from another account", comments: []map[string]any{comment("dev", externalReview(head, verdictReady))}, value: Fail,
			text: `no external review from "hands-bot" names the head ` + head + " (review comments by other accounts are never counted)"},
		{name: "an older head", comments: []map[string]any{comment(reviewer, externalReview(other, verdictReady))}, value: Fail,
			text: `the external review from "hands-bot" names the older head "` + other + `"; a re-review at ` + head + " is needed"},
		{name: "an abbreviation", comments: []map[string]any{comment(reviewer, externalReview(head[:12], verdictReady))}, value: Fail,
			text: `the external review from "hands-bot" names the head by the abbreviation "` + head[:12] + `"; it must name the full SHA ` + head},
		{name: "return", comments: []map[string]any{comment(reviewer, externalReview(head, "RETURN_TO_IMPLEMENTATION"))}, value: Fail,
			text: `the external review from "hands-bot" at ` + head + ` is "RETURN_TO_IMPLEMENTATION"`},
		{name: "could not run", comments: []map[string]any{comment(reviewer, externalReview(head, "REVIEW_COULD_NOT_RUN"))}, value: Fail,
			text: `the external review from "hands-bot" at ` + head + ` is "REVIEW_COULD_NOT_RUN"`},
		{name: "a later return, listed after", comments: []map[string]any{commentAt(reviewer, externalReview(head, verdictReady), "2026-12-14T10:00:00Z"),
			commentAt(reviewer, externalReview(head, "RETURN_TO_IMPLEMENTATION"), "2026-12-14T11:00:00Z")}, value: Fail,
			text: `the external review from "hands-bot" at ` + head + ` is "RETURN_TO_IMPLEMENTATION"`},
		{name: "a later return, listed first", comments: []map[string]any{commentAt(reviewer, externalReview(head, "RETURN_TO_IMPLEMENTATION"), "2026-12-14T11:00:00Z"),
			commentAt(reviewer, externalReview(head, verdictReady), "2026-12-14T10:00:00Z")}, value: Fail,
			text: `the external review from "hands-bot" at ` + head + ` is "RETURN_TO_IMPLEMENTATION"`},
		{name: "a later ready, listed after", comments: []map[string]any{commentAt(reviewer, externalReview(head, "RETURN_TO_IMPLEMENTATION"), "2026-12-14T10:00:00Z"),
			commentAt(reviewer, externalReview(head, verdictReady), "2026-12-14T11:00:00Z")}, value: Pass, text: `external review READY from "hands-bot" at ` + head},
		{name: "a later ready, listed first", comments: []map[string]any{commentAt(reviewer, externalReview(head, verdictReady), "2026-12-14T11:00:00+01:00"),
			commentAt(reviewer, externalReview(head, "RETURN_TO_IMPLEMENTATION"), "2026-12-14T09:59:59Z")}, value: Pass, text: `external review READY from "hands-bot" at ` + head},
		{name: "one time, two verdicts", comments: []map[string]any{commentAt(reviewer, externalReview(head, verdictReady), "2026-12-14T11:00:00Z"),
			commentAt(reviewer, externalReview(head, "RETURN_TO_IMPLEMENTATION"), "2026-12-14T12:00:00+01:00")}, value: Unknown,
			text: `the latest review comments from "hands-bot" at ` + head + " carry one time and different verdicts"},
		{name: "one time, then a later one", comments: []map[string]any{commentAt(reviewer, externalReview(head, verdictReady), "2026-12-14T11:00:00Z"),
			commentAt(reviewer, externalReview(head, "RETURN_TO_IMPLEMENTATION"), "2026-12-14T11:00:00Z"),
			commentAt(reviewer, externalReview(head, verdictReady), "2026-12-14T11:00:01.5Z")}, value: Pass, text: `external review READY from "hands-bot" at ` + head},
		{name: "one time, one verdict, the owner-risk line listed first", comments: []map[string]any{
			commentAt(reviewer, externalReview(head, verdictReady)+"OWNER-RISK: x\n", "2026-12-14T11:00:00Z"),
			commentAt(reviewer, externalReview(head, verdictReady), "2026-12-14T11:00:00Z")}, value: Person,
			text: `the external review from "hands-bot" at ` + head + " carries an owner-risk line: a person merges"},
		{name: "one time, one verdict, the owner-risk line listed after", comments: []map[string]any{
			commentAt(reviewer, externalReview(head, verdictReady), "2026-12-14T11:00:00Z"),
			commentAt(reviewer, externalReview(head, verdictReady)+"OWNER-RISK: x\n", "2026-12-14T11:00:00Z")}, value: Person,
			text: `the external review from "hands-bot" at ` + head + " carries an owner-risk line: a person merges"},
		{name: "a time that does not parse", comments: []map[string]any{commentAt(reviewer, externalReview(head, verdictReady), "2026-12-14 10:00:00")},
			value: Unknown, text: `the time of a review comment from "hands-bot" at ` + head + " could not be read"},
		{name: "owner risk", comments: []map[string]any{comment(reviewer, externalReview(head, verdictReady)+"OWNER-RISK: the cache\n")}, value: Person,
			text: `the external review from "hands-bot" at ` + head + " carries an owner-risk line: a person merges"},
		{name: "the reviewer in another case", comments: []map[string]any{comment("Hands-Bot", externalReview(head, verdictReady))}, value: Pass,
			text: `external review READY from "hands-bot" at ` + head},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, b := hubEnv(t)
			if c.gates.Status != "" || c.gatesErr != nil {
				b.gates, b.gatesErr = c.gates, c.gatesErr
			}
			if c.comments != nil {
				e.f.comments = c.comments
			}
			a := e.check(t)
			want(t, a, GateExternal, c.value, c.text)
			if c.value != Pass && a.Answer == Merge {
				t.Fatal("merge")
			}
		})
	}
	t.Run("edited", func(t *testing.T) {
		e, _ := hubEnv(t)
		cm := comment(reviewer, externalReview(head, verdictReady))
		cm["updated_at"] = "2026-12-14T10:05:00Z"
		e.f.comments = []map[string]any{cm}
		want(t, e.check(t), GateExternal, Fail, `a review comment from "hands-bot" at `+head+" was edited after it was posted, so it is not counted")
	})
	for _, key := range []string{"updated_at", "created_at", "body", "user"} {
		t.Run("no "+key, func(t *testing.T) {
			e, _ := hubEnv(t)
			cm := comment(reviewer, externalReview(head, verdictReady))
			delete(cm, key)
			e.f.comments = []map[string]any{cm}
			want(t, e.check(t), GateExternal, Unknown, "the comments of pull request 7 could not be read")
		})
	}
	t.Run("the comments refused", func(t *testing.T) {
		e, _ := hubEnv(t)
		e.f.codes = map[string]int{"/api/v3/repos/" + path + "/issues/7/comments": 403}
		want(t, e.check(t), GateExternal, Unknown, "the comments of pull request 7 could not be read")
	})
}

// G8 and G9 from the task's review records counted at H, and G10.
func TestInternalReviews(t *testing.T) {
	none := ReviewGates{Status: "set", ExternalReview: "none"}
	for _, c := range []struct {
		name     string
		gates    *ReviewGates
		size     string
		sizeRaw  string // the size's JSON as sent; "absent" is no key
		sizeErr  error
		reviews  []hubteams.Review
		holders  []hubteams.RoleHolder
		unmapped []string
		gate     string
		value    string
		text     string
	}{
		{name: "counted with no external reviewer", gates: &none, gate: GateInternal, value: Pass, text: "internal review READY at " + head + " from u-arch, u-rev"},
		{name: "an architect and a reviewer", gates: &none, gate: GateArchitect, value: Pass, text: "architect review READY at " + head + " from u-arch"},
		{name: "one user with both roles", gates: &none, reviews: []hubteams.Review{rev(1, uArch, verdictReady, head, "architect", "reviewer")},
			gate: GateArchitect, value: Fail,
			text: "the task is M, and its only counted reviews at " + head + " are one user's: one user holding both roles gives one review, not two"},
		{name: "one user with both roles, external required", reviews: []hubteams.Review{rev(1, uArch, verdictReady, head, "architect", "reviewer")},
			gate: GateArchitect, value: Pass, text: "architect review READY at " + head + " from u-arch"},
		{name: "the author's review", gates: &none, reviews: []hubteams.Review{rev(1, uDev, verdictReady, head, "reviewer")},
			gate: GateInternal, value: Fail, text: "no internal review is counted at " + head},
		{name: "an older head", gates: &none, reviews: []hubteams.Review{rev(1, uRev, verdictReady, other, "reviewer")},
			gate: GateInternal, value: Fail, text: "no internal review is counted at " + head},
		{name: "no role", gates: &none, reviews: []hubteams.Review{rev(1, uRev, verdictReady, head)},
			gate: GateInternal, value: Fail, text: "no internal review is counted at " + head},
		{name: "no holder outside the authors", gates: &none, reviews: []hubteams.Review{},
			holders: []hubteams.RoleHolder{{UserID: uDev, Role: "reviewer"}}, gate: GateInternal, value: Person,
			text: "no holder of the reviewer or architect role in the team is outside the authors: a person merges"},
		{name: "a return", reviews: []hubteams.Review{rev(1, uRev, verdictReady, head, "reviewer"), rev(2, uRev, "RETURN_TO_IMPLEMENTATION", head, "reviewer")},
			gate: GateInternal, value: Fail, text: `the internal review from u-rev at ` + head + ` is "RETURN_TO_IMPLEMENTATION"`},
		{name: "a return blocks G9 too", reviews: []hubteams.Review{rev(1, uArch, verdictReady, head, "architect"), rev(2, uRev, "RETURN_TO_IMPLEMENTATION", head, "reviewer")},
			gate: GateArchitect, value: Fail, text: `the internal review from u-rev at ` + head + ` is "RETURN_TO_IMPLEMENTATION"`},
		{name: "unmapped author", unmapped: []string{"agent-9"}, gate: GateInternal, value: Unknown,
			text: "an author of the pull request has no verified aimem identity, so no internal review can be counted"},
		{name: "size S needs no architect", size: "S", reviews: []hubteams.Review{rev(1, uRev, verdictReady, head, "reviewer")},
			gate: GateArchitect, value: Pass, text: "not a gate: the task's size is S"},
		{name: "size XL needs one", size: "XL", reviews: []hubteams.Review{rev(1, uRev, verdictReady, head, "reviewer")},
			gate: GateArchitect, value: Fail, text: "the task is XL: an architect review at " + head + " is required"},
		{name: "size not carried", sizeErr: ErrNoPeerRead, reviews: []hubteams.Review{rev(1, uRev, verdictReady, head, "reviewer")},
			gate: GateArchitect, value: Unknown, text: "the task's size is not known, and no architect review is counted at " + head},
		{name: "size not carried, architect present", sizeErr: ErrNoPeerRead, gate: GateArchitect, value: Pass,
			text: "architect review READY at " + head + " from u-arch"},
		{name: "G10 not carried", sizeErr: ErrNoPeerRead, gate: GateSize, value: Unknown, text: sizeNotCarried},
		{name: "G10 not set", size: "-", gate: GateSize, value: Unknown, text: "the task has no size set"},
		{name: "G10 refused", sizeErr: errors.New("task_not_found"), gate: GateSize, value: Unknown, text: `the task's size could not be read: "task_not_found"`},
		{name: "G10 another spelling", size: "m", gate: GateSize, value: Unknown, text: `the task's size "m" is not one of XS, S, M, L, XL`},
		{name: "G10 XS", size: "XS", gate: GateSize, value: Pass, text: "size XS"},
		{name: "G10 S", size: "S", gate: GateSize, value: Pass, text: "size S"},
		{name: "G10 M", size: "M", gate: GateSize, value: Pass, text: "size M: an architect review is required"},
		{name: "G10 L", size: "L", gate: GateSize, value: Pass, text: "size L: an architect review is required"},
		{name: "G10 XL", size: "XL", gate: GateSize, value: Pass, text: "size XL: an architect review is required"},
		{name: "G10 size key absent", sizeRaw: "absent", gate: GateSize, value: Unknown, text: sizeNotCarried},
		{name: "G10 no task.read", sizeErr: ErrNoTaskRead, gate: GateSize, value: Unknown,
			text: "the hub binding has no task.read credential: move it to one peer credential (aicrew hub add)"},
		{name: "G10 leading space", size: " M", gate: GateSize, value: Unknown, text: `the task's size " M" is not one of XS, S, M, L, XL`},
		{name: "G10 trailing space", size: "M ", gate: GateSize, value: Unknown, text: `the task's size "M " is not one of XS, S, M, L, XL`},
		{name: "G10 empty string", sizeRaw: `""`, gate: GateSize, value: Unknown, text: `the task's size "" is not one of XS, S, M, L, XL`},
		{name: "G10 XXL", size: "XXL", gate: GateSize, value: Unknown, text: `the task's size "XXL" is not one of XS, S, M, L, XL`},
		{name: "G10 medium", size: "medium", gate: GateSize, value: Unknown, text: `the task's size "medium" is not one of XS, S, M, L, XL`},
		{name: "G10 long string cut", size: strings.Repeat("M", 200), gate: GateSize, value: Unknown,
			text: `the task's size "MMMMMMMMMMMMMMMM" (cut) is not one of XS, S, M, L, XL`},
		{name: "G10 control character", size: "M\n", gate: GateSize, value: Unknown, text: `the task's size "M\n" is not one of XS, S, M, L, XL`},
		{name: "G10 a number", sizeRaw: "3", gate: GateSize, value: Unknown, text: "the task's size is a number, not one of XS, S, M, L, XL"},
		{name: "G10 a number out of float64's range", sizeRaw: "1e400", gate: GateSize, value: Unknown, text: "the task's size is a number, not one of XS, S, M, L, XL"},
		{name: "G10 an object", sizeRaw: `{"size":"M"}`, gate: GateSize, value: Unknown, text: "the task's size is an object, not one of XS, S, M, L, XL"},
		{name: "G10 a list", sizeRaw: `["M"]`, gate: GateSize, value: Unknown, text: "the task's size is a list, not one of XS, S, M, L, XL"},
		{name: "G10 true", sizeRaw: "true", gate: GateSize, value: Unknown, text: "the task's size is true, not one of XS, S, M, L, XL"},
		{name: "G10 false", sizeRaw: "false", gate: GateSize, value: Unknown, text: "the task's size is false, not one of XS, S, M, L, XL"},
		{name: "G10 not JSON", sizeRaw: "{", gate: GateSize, value: Unknown, text: "the task's size is not JSON the hub's read gives"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, b := hubEnv(t)
			if c.gates != nil {
				b.gates = *c.gates
			}
			switch {
			case c.sizeRaw == "absent":
				b.size = nil
			case c.sizeRaw != "":
				b.size = json.RawMessage(c.sizeRaw)
			case c.size == "":
			case c.size == "-":
				b.size = json.RawMessage("null")
			default:
				b.size = json.RawMessage(strconv.Quote(c.size))
			}
			b.sizeErr = c.sizeErr
			if c.reviews != nil {
				b.reviews = c.reviews
			}
			if c.holders != nil {
				b.holders = c.holders
			}
			if c.unmapped != nil {
				e.attempt.Unmapped = c.unmapped
			}
			a := e.check(t)
			want(t, a, c.gate, c.value, c.text)
			if c.value != Pass && a.Answer == Merge {
				t.Fatal("merge")
			}
		})
	}
	t.Run("owner risk", func(t *testing.T) {
		e, b := hubEnv(t)
		r := rev(1, uRev, verdictReady, head, "reviewer")
		r.Record.OwnerRisk = &hubteams.ReviewOwnerRisk{Line: "OWNER-RISK: x"}
		b.reviews = []hubteams.Review{r, rev(2, uArch, verdictReady, head, "architect")}
		a := e.check(t)
		want(t, a, GateInternal, Person, "a counted internal review at "+head+" carries an owner-risk mark: a person merges")
		wantAnswer(t, a, Person)
	})
	t.Run("the records refused", func(t *testing.T) {
		e, b := hubEnv(t)
		b.reviewsErr = errors.New("hub_unavailable")
		want(t, e.check(t), GateInternal, Unknown, `the task's review records could not be read: "hub_unavailable"`)
	})
	t.Run("the role holders refused", func(t *testing.T) {
		e, b := hubEnv(t)
		b.gates = none
		b.reviews = []hubteams.Review{}
		b.holdersErr = errors.New("hub_unavailable")
		want(t, e.check(t), GateInternal, Unknown, "no internal review is counted at "+head+", and the team's role holders could not be read")
	})
	t.Run("a record of another pull request", func(t *testing.T) {
		e, b := hubEnv(t)
		b.gates = none
		r := rev(1, uRev, verdictReady, head, "reviewer")
		r.Record.PullRequest = strings.Replace(pullURL, "/7", "/8", 1)
		b.reviews = []hubteams.Review{r}
		want(t, e.check(t), GateInternal, Fail, "no internal review is counted at "+head)
	})
	t.Run("no board", func(t *testing.T) {
		e, _ := hubEnv(t)
		e.board = nil
		a := e.check(t)
		for _, g := range []string{GateExternal, GateInternal, GateArchitect, GateSize} {
			want(t, a, g, Unknown, "the hub's peer reads are not configured")
		}
	})
}
