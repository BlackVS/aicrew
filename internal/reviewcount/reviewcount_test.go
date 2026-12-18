package reviewcount

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/hubteams"
)

const (
	svc     = "aicrew-svc"
	team    = "team-1"
	attempt = "attempt-2"
	pull    = "https://forge.example/o/r/pulls/7"
	author  = "user-author"
	earlier = "user-earlier-author"
	rev     = "user-reviewer"
	arch    = "user-architect"
	other   = "user-other"
)

var (
	head  = strings.Repeat("ab", 20)
	older = strings.Repeat("cd", 20)
)

func input() Input {
	return Input{ServiceID: svc, TeamID: team, AttemptID: attempt, PullRequest: pull, Head: head,
		Authors: []string{author, earlier}}
}

// rec is a record by writer with roles, READY at the head, for this team,
// pull request and attempt; edit changes it.
func rec(seq int64, writer string, roles []string, edit func(*hubteams.Review)) hubteams.Review {
	r := hubteams.Review{ID: "r" + string(rune('a'+seq)), TaskID: "task", TaskSequence: seq, Sequence: seq,
		Writer: hubteams.ReviewWriter{Kind: "user", UserID: writer, TokenID: "tok-" + writer, Name: writer},
		Team:   hubteams.ReviewTeam{ServiceID: svc, TeamID: team}, Context: hubteams.ReviewContext{Mode: "personal"},
		At: time.Unix(1700000000+seq, 0), Changed: json.RawMessage("null"),
		Record: hubteams.ReviewContent{PullRequest: pull, Subject: hubteams.ReviewSubject{Kind: "head", Value: head},
			Verdict: "READY_FOR_HUMAN_MERGE", Level: "high", Body: "ok"},
		Project: "p", WriterRoles: roles}
	if edit != nil {
		edit(&r)
	}
	return r
}

func read(rs ...hubteams.Review) hubteams.TaskReviews {
	if rs == nil {
		rs = []hubteams.Review{}
	}
	return hubteams.TaskReviews{ServiceID: svc, TeamID: team, Project: "p", TaskID: "task", Reviews: rs}
}

var reviewer = []string{"reviewer"}

// TestRows is the table of task 01a2607b-34e1: each row's record, what it
// is answered, and the cheat it refuses.
func TestRows(t *testing.T) {
	cases := []struct {
		row    string
		rec    hubteams.Review
		reason string
	}{
		{"1: a reviewer, not the author", rec(1, rev, reviewer, nil), Counted},
		{"2: the architect", rec(1, arch, []string{"architect"}, nil), Counted},
		{"3: the author holding reviewer", rec(1, author, reviewer, nil), Author},
		{"4: the author without a role", rec(1, author, []string{}, nil), NoRole},
		{"5: a member without a role", rec(1, other, []string{}, nil), NoRole},
		{"7: a record written for another team", rec(1, rev, reviewer, func(r *hubteams.Review) { r.Team.TeamID = "team-2" }), OtherTeam},
		{"7: another service's team", rec(1, rev, reviewer, func(r *hubteams.Review) { r.Team.ServiceID = "other" }), OtherTeam},
		{"8: an older head", rec(1, rev, reviewer, func(r *hubteams.Review) { r.Record.Subject.Value = older }), OtherHead},
		{"8: an abbreviation of the head", rec(1, rev, reviewer, func(r *hubteams.Review) { r.Record.Subject.Value = head[:12] }), OtherHead},
		{"12: another pull request", rec(1, rev, reviewer, func(r *hubteams.Review) { r.Record.PullRequest = pull + "0" }), OtherPull},
		{"14: the role removed before the read", rec(1, rev, []string{}, nil), NoRole},
		{"15: changed by the hub administrator", rec(1, rev, reviewer, func(r *hubteams.Review) {
			r.Changed = json.RawMessage(`{"form":"edited"}`)
		}), Changed},
		{"16: no hub user", rec(1, "", reviewer, func(r *hubteams.Review) { r.Writer.Kind = "admin" }), NoUser},
		{"18: the author by a second token", rec(1, author, reviewer, func(r *hubteams.Review) { r.Writer.TokenID = "tok-2" }), Author},
		{"A: a worker of an earlier attempt", rec(1, earlier, reviewer, nil), Author},
		{"A: another attempt's id", rec(1, rev, reviewer, func(r *hubteams.Review) { r.Record.AttemptID = "attempt-1" }), OtherAttempt},
		{"A: this attempt's id", rec(1, rev, reviewer, func(r *hubteams.Review) { r.Record.AttemptID = attempt }), Counted},
	}
	for _, c := range cases {
		t.Run(c.row, func(t *testing.T) {
			res := Count(input(), read(c.rec))
			if len(res.Records) != 1 || res.Records[0].Reason != c.reason {
				t.Fatalf("got %+v, want %s", res.Records, c.reason)
			}
			if (res.Summary.State == stateReady) != (c.reason == Counted) {
				t.Fatalf("summary %+v for a record answered %s", res.Summary, c.reason)
			}
		})
	}
}

// Row 10: only a writer's latest record at the head counts, both ways.
func TestLatestPerWriter(t *testing.T) {
	ret := func(r *hubteams.Review) { r.Record.Verdict = "RETURN_TO_IMPLEMENTATION" }
	res := Count(input(), read(rec(1, rev, reviewer, nil), rec(2, rev, reviewer, ret)))
	if res.Summary.State != stateBlocked || res.Records[0].Reason != Superseded || res.Records[1].Reason != Counted {
		t.Fatalf("a later RETURN: %+v", res)
	}
	res = Count(input(), read(rec(1, rev, reviewer, ret), rec(2, rev, reviewer, nil)))
	if res.Summary.State != stateReady || res.Records[0].Reason != Superseded {
		t.Fatalf("a later READY: %+v", res)
	}
	// A later record at another head supersedes nothing at this head.
	res = Count(input(), read(rec(1, rev, reviewer, nil), rec(2, rev, reviewer, func(r *hubteams.Review) {
		r.Record.Subject.Value = older
		r.Record.Verdict = "RETURN_TO_IMPLEMENTATION"
	})))
	if res.Summary.State != stateReady {
		t.Fatalf("a later record at an older head: %+v", res)
	}
}

// Row 15 and row A: a later record of the same writer at the head that does
// not count itself (changed by the hub's administrator, naming another
// attempt) still supersedes the writer's earlier READY: the return it was
// never brings the READY back.
func TestLaterRecordThatDoesNotCountSupersedes(t *testing.T) {
	ret := func(edit func(*hubteams.Review)) func(*hubteams.Review) {
		return func(r *hubteams.Review) { r.Record.Verdict = "RETURN_TO_IMPLEMENTATION"; edit(r) }
	}
	for name, later := range map[string]func(*hubteams.Review){
		"a changed return":                ret(func(r *hubteams.Review) { r.Changed = json.RawMessage(`{"form":"redacted"}`) }),
		"a return naming another attempt": ret(func(r *hubteams.Review) { r.Record.AttemptID = "attempt-1" }),
		"a changed READY":                 func(r *hubteams.Review) { r.Changed = json.RawMessage(`{"form":"edited"}`) },
	} {
		res := Count(input(), read(rec(1, rev, reviewer, nil), rec(2, rev, reviewer, later)))
		if res.Summary.State != stateNone || res.Records[0].Reason != Superseded {
			t.Errorf("%s: %+v", name, res)
		}
	}
	// The pull request spelled otherwise: a later RETURN at the head still
	// supersedes the READY, and a later READY spelled otherwise supersedes
	// the RETURN but does not count itself.
	other := func(v string) func(*hubteams.Review) {
		return func(r *hubteams.Review) { r.Record.PullRequest = pull + "/"; r.Record.Verdict = v }
	}
	res := Count(input(), read(rec(1, rev, reviewer, nil), rec(2, rev, reviewer, other("RETURN_TO_IMPLEMENTATION"))))
	if res.Summary.State != stateNone || res.Records[0].Reason != Superseded || res.Records[1].Reason != OtherPull {
		t.Fatalf("READY, then a RETURN spelled otherwise: %+v", res)
	}
	res = Count(input(), read(rec(1, rev, reviewer, other("RETURN_TO_IMPLEMENTATION")), rec(2, rev, reviewer, other("READY_FOR_HUMAN_MERGE"))))
	if res.Summary.State != stateNone {
		t.Fatalf("a RETURN, then a READY, both spelled otherwise: %+v", res)
	}
	res = Count(input(), read(rec(1, rev, reviewer, func(r *hubteams.Review) { r.Record.Verdict = "RETURN_TO_IMPLEMENTATION" }),
		rec(2, rev, reviewer, other("READY_FOR_HUMAN_MERGE"))))
	if res.Summary.State != stateNone || res.Records[0].Reason != Superseded {
		t.Fatalf("a RETURN, then a READY spelled otherwise: %+v", res)
	}
	// A later record at another head supersedes nothing at this head.
	res = Count(input(), read(rec(1, rev, reviewer, nil), rec(2, rev, reviewer, func(r *hubteams.Review) {
		r.Record.Subject.Value = older
		r.Record.Verdict = "RETURN_TO_IMPLEMENTATION"
	})))
	if res.Summary.State != stateReady {
		t.Fatalf("a later record at another head: %+v", res)
	}
}

// Row 16: every writer kind but a hub user is no_user; aimem 0.21.0 stamps
// user or admin, and refuses an admin's write.
func TestWriterKinds(t *testing.T) {
	for _, kind := range []string{"admin", "recovery", "credential", ""} {
		res := Count(input(), read(rec(1, rev, reviewer, func(r *hubteams.Review) { r.Writer.Kind = kind })))
		if res.Records[0].Reason != NoUser || res.Summary.State != stateNone {
			t.Errorf("kind %q: %+v", kind, res)
		}
	}
}

// Row 19: a counted blocking verdict blocks even beside a READY of another
// writer.
func TestBlockingVerdicts(t *testing.T) {
	for _, v := range []string{"RETURN_TO_IMPLEMENTATION", "REVIEW_COULD_NOT_RUN"} {
		res := Count(input(), read(rec(1, arch, []string{"architect"}, nil),
			rec(2, rev, reviewer, func(r *hubteams.Review) { r.Record.Verdict = v })))
		if res.Summary.State != stateBlocked || len(res.Summary.Blocking) != 1 || res.Summary.Blocking[0] != rev {
			t.Fatalf("%s: %+v", v, res.Summary)
		}
	}
}

// One user holding both roles is named under both, and stays one writer.
func TestBothRoles(t *testing.T) {
	res := Count(input(), read(rec(1, rev, []string{"architect", "reviewer"}, nil)))
	s := res.Summary
	if s.State != stateReady || len(s.ReadyReviewer) != 1 || len(s.ReadyArchitect) != 1 || s.ReadyReviewer[0] != s.ReadyArchitect[0] {
		t.Fatalf("%+v", s)
	}
}

func TestOwnerRisk(t *testing.T) {
	res := Count(input(), read(rec(1, rev, reviewer, func(r *hubteams.Review) {
		r.Record.OwnerRisk = &hubteams.ReviewOwnerRisk{Line: "OWNER-RISK: x"}
	})))
	if !res.Summary.OwnerRisk {
		t.Fatalf("%+v", res.Summary)
	}
}

// Row C: a full task with nothing counted at the head is "full".
func TestFull(t *testing.T) {
	var rs []hubteams.Review
	for i := int64(1); i <= hubteams.MaxTaskReviews; i++ {
		rs = append(rs, rec(i, author, reviewer, nil))
	}
	res := Count(input(), read(rs...))
	if res.Summary.State != stateFull || !res.Summary.Full || res.Summary.Reason != "task_full" {
		t.Fatalf("%+v", res.Summary)
	}
	// A counted READY on a full task is still full: its writer could not
	// supersede it with a later return.
	rs[len(rs)-1] = rec(hubteams.MaxTaskReviews, rev, reviewer, nil)
	if res := Count(input(), read(rs...)); res.Summary.State != stateFull || len(res.Summary.ReadyReviewer) != 1 {
		t.Fatalf("a full task with a counted READY: %+v", res.Summary)
	}
	rs[len(rs)-1] = rec(hubteams.MaxTaskReviews, rev, reviewer, func(r *hubteams.Review) { r.Record.Verdict = "RETURN_TO_IMPLEMENTATION" })
	if res := Count(input(), read(rs...)); res.Summary.State != stateBlocked {
		t.Fatalf("a full task with a counted RETURN: %+v", res.Summary)
	}
}

// Row B and an incomplete input: nothing counts.
func TestUnknown(t *testing.T) {
	good := read(rec(1, rev, reviewer, nil))
	for name, in := range map[string]Input{
		"no head":            func() Input { i := input(); i.Head = ""; return i }(),
		"abbreviated head":   func() Input { i := input(); i.Head = head[:12]; return i }(),
		"uppercase head":     func() Input { i := input(); i.Head = strings.ToUpper(head); return i }(),
		"no pull request":    func() Input { i := input(); i.PullRequest = ""; return i }(),
		"no team":            func() Input { i := input(); i.TeamID = ""; return i }(),
		"no attempt":         func() Input { i := input(); i.AttemptID = ""; return i }(),
		"an unmapped author": func() Input { i := input(); i.Authors = append(i.Authors, ""); return i }(),
		"no author":          func() Input { i := input(); i.Authors = nil; return i }(),
	} {
		if res := Count(in, good); res.Summary.State != stateUnknown || len(res.Records) != 0 {
			t.Errorf("%s: %+v", name, res)
		}
	}
	other := good
	other.TeamID = "team-2"
	if res := Count(input(), other); res.Summary.State != stateUnknown {
		t.Errorf("a read of another team: %+v", res)
	}
	if res := Unknown("peer_forbidden"); res.Summary.State != stateUnknown || res.Summary.Reason != "peer_forbidden" {
		t.Errorf("%+v", res)
	}
	if res := Count(input(), read()); res.Summary.State != stateNone {
		t.Errorf("no records: %+v", res)
	}
}

// The rule of return 4 (docs/DESIGN-HOST-BOUNDARY.md, 12.2): being an
// author takes only a READY away. Every other record of an author counts as
// any other writer's, and so does the owner-risk mark of an author's READY.
func TestAuthorTakesOnlyReady(t *testing.T) {
	ret := func(r *hubteams.Review) { r.Record.Verdict = "RETURN_TO_IMPLEMENTATION" }
	cnr := func(r *hubteams.Review) { r.Record.Verdict = "REVIEW_COULD_NOT_RUN" }
	risk := func(r *hubteams.Review) { r.Record.OwnerRisk = &hubteams.ReviewOwnerRisk{Line: "OWNER-RISK: x"} }
	changedRisk := func(r *hubteams.Review) { risk(r); r.Changed = json.RawMessage(`{"form":"edited"}`) }
	cases := []struct {
		name    string
		recs    []hubteams.Review
		state   string
		reasons []string
		risk    bool
	}{
		{"an author's READY", []hubteams.Review{rec(1, author, reviewer, nil)}, stateNone, []string{Author}, false},
		{"an author's RETURN", []hubteams.Review{rec(1, author, reviewer, ret)}, stateBlocked, []string{Counted}, false},
		{"an author's REVIEW_COULD_NOT_RUN", []hubteams.Review{rec(1, author, reviewer, cnr)}, stateBlocked, []string{Counted}, false},
		{"an author's READY with an owner-risk mark", []hubteams.Review{rec(1, author, reviewer, risk)}, stateNone, []string{Author}, true},
		{"an author's RETURN beside another's READY", []hubteams.Review{rec(1, author, reviewer, ret), rec(2, rev, reviewer, nil)},
			stateBlocked, []string{Counted, Counted}, false},
		{"an author's marked READY beside another's READY", []hubteams.Review{rec(1, author, reviewer, risk), rec(2, rev, reviewer, nil)},
			stateReady, []string{Author, Counted}, true},
		{"an author's RETURN, then its own READY", []hubteams.Review{rec(1, author, reviewer, ret), rec(2, author, reviewer, nil)},
			stateNone, []string{Superseded, Author}, false},
		{"an author's READY, then its own RETURN", []hubteams.Review{rec(1, author, reviewer, nil), rec(2, author, reviewer, ret)},
			stateBlocked, []string{Superseded, Counted}, false},
		{"an author's marked READY, then its own READY", []hubteams.Review{rec(1, author, reviewer, risk), rec(2, author, reviewer, nil)},
			stateNone, []string{Superseded, Author}, false},
		{"an author's marked READY changed by the administrator", []hubteams.Review{rec(1, author, reviewer, changedRisk)},
			stateNone, []string{Changed}, false},
		{"an author's RETURN without a role", []hubteams.Review{rec(1, author, []string{}, ret)}, stateNone, []string{NoRole}, false},
		{"an author's RETURN for another pull request", []hubteams.Review{rec(1, author, reviewer, func(r *hubteams.Review) {
			ret(r)
			r.Record.PullRequest = pull + "0"
		})}, stateNone, []string{OtherPull}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := Count(input(), read(c.recs...))
			if res.Summary.State != c.state || res.Summary.OwnerRisk != c.risk || len(res.Records) != len(c.reasons) {
				t.Fatalf("got %+v", res)
			}
			for i, want := range c.reasons {
				if res.Records[i].Reason != want {
					t.Fatalf("record %d: got %+v, want %s", i, res.Records[i], want)
				}
			}
		})
	}
}
