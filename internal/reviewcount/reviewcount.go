// Package reviewcount decides which internal reviews of a pull request's
// head count (docs/DESIGN-HOST-BOUNDARY.md, 12.2; aicrew task
// 01a2607b-34e1). Its input is aimem's per-task read of review records,
// with each writer's roles in the team as of that read, and what aicrewd
// itself knows: the head, the pull request, the team, the attempt and the
// set of its authors. It reads nothing and writes nothing; whoever calls it
// decides what follows from the answer.
//
// A record counts only when every one of these holds: it was written for
// this team; its writer is a hub user; the hub administrator has not
// changed it; it names this pull request and this head by its full SHA; it
// names this attempt or none; its writer holds the architect or reviewer
// role in this team as of the read; it is not an author's READY; and it is
// the writer's latest record for this team and head, whatever pull request
// text or attempt that latest record names and whatever its own outcome.
// So a later RETURN_TO_IMPLEMENTATION is never hidden by an earlier READY,
// not even when the return itself stops counting.
//
// Being an author only ever takes a READY away: an author's return,
// REVIEW_COULD_NOT_RUN or other verdict counts as any other writer's, and
// so does the owner-risk mark of an author's READY, which is not counted
// itself. The authors include workers named only by their launcher's
// report, which the hub does not control, so a larger author set can make
// the answer stricter and never let it pass.
package reviewcount

import (
	"slices"
	"strings"

	"github.com/BlackVS/aicrew/internal/hubteams"
)

// Reasons a record is not counted; Counted is a record that is.
const (
	Counted         = "counted"
	OtherTeam       = "other_team"
	NoUser          = "no_user"
	Author          = "author"
	Changed         = "changed"
	OtherPull       = "other_pull_request"
	OtherHead       = "other_head"
	OtherAttempt    = "other_attempt"
	NoRole          = "no_role"
	Superseded      = "superseded"
	verdictReady    = "READY_FOR_HUMAN_MERGE"
	roleArchitect   = "architect"
	roleReviewer    = "reviewer"
	stateFull       = "full"
	stateUnknown    = "unknown"
	stateReady      = "ready"
	stateBlocked    = "blocked"
	stateNone       = "none"
	maxCountedNames = 16
)

// StateNone is the state of an attempt with nothing counted.
const StateNone = stateNone

// Input is what aicrewd knows of the attempt: its team (the service and
// team IDs records are written for), its ID, its pull request and the head
// to count at, and the aimem user IDs of its authors: the worker of every
// attempt on this task or this pull request, in any team and any state.
type Input struct {
	ServiceID   string
	TeamID      string
	AttemptID   string
	PullRequest string
	Head        string
	Authors     []string
}

// Record is one record's outcome.
type Record struct {
	ID       string `json:"id"`
	Sequence int64  `json:"sequence"`
	Writer   string `json:"writer"`
	Verdict  string `json:"verdict"`
	Reason   string `json:"reason"`
}

// Summary is the answer for the head. State is ready (at least one counted
// READY and no counted blocking verdict), blocked (a counted
// RETURN_TO_IMPLEMENTATION or REVIEW_COULD_NOT_RUN), none (nothing counted),
// unknown (the read failed or the input is incomplete: nothing counted) or
// full (the task holds the most records aimem keeps and nothing counted
// blocks: no further record can be written, so not even a counted READY's
// writer could withdraw it with a later return). ReadyReviewer and
// ReadyArchitect name the writers of counted READY records holding each
// role; one user holding both appears in both, and is still one review.
// OwnerRisk is set when a counted READY, or an author's READY that is its
// writer's latest record at the head, carries an owner-risk line.
type Summary struct {
	State          string   `json:"state"`
	Reason         string   `json:"reason,omitempty"`
	ReadyReviewer  []string `json:"ready_reviewer,omitempty"`
	ReadyArchitect []string `json:"ready_architect,omitempty"`
	Blocking       []string `json:"blocking,omitempty"`
	OwnerRisk      bool     `json:"owner_risk,omitempty"`
	Full           bool     `json:"full,omitempty"`
}

// Result is the answer: the summary and every record's outcome.
type Result struct {
	Summary Summary  `json:"summary"`
	Records []Record `json:"records"`
}

// Unknown is the answer when nothing could be read or the input is
// incomplete: nothing counts, and reason says why.
func Unknown(reason string) Result {
	return Result{Summary: Summary{State: stateUnknown, Reason: reason}, Records: []Record{}}
}

// Count decides each record of read at in.Head. An input without a team,
// pull request or full head, or a read of another team, is unknown.
func Count(in Input, read hubteams.TaskReviews) Result {
	switch {
	case in.ServiceID == "" || in.TeamID == "" || in.AttemptID == "":
		return Unknown("no_team_or_attempt")
	case in.PullRequest == "":
		return Unknown("no_pull_request")
	case !isFullHead(in.Head):
		return Unknown("no_head")
	case read.ServiceID != in.ServiceID || read.TeamID != in.TeamID:
		return Unknown("read_of_another_team")
	}
	if len(in.Authors) == 0 {
		// An open attempt always has its own worker among its authors.
		return Unknown("no_authors")
	}
	authors := map[string]bool{}
	for _, a := range in.Authors {
		if a == "" {
			return Unknown("author_unmapped")
		}
		authors[a] = true
	}
	out := Result{Records: make([]Record, 0, len(read.Reviews))}
	// last is each writer's last record of this team at this head, whatever
	// pull request text or attempt it names and whatever its own reason: a
	// head names the content, so the writer's later word on it replaces the
	// earlier one. A later return that does not count itself (changed by
	// the hub's admin, naming another attempt, the pull request spelled
	// otherwise) never brings an earlier READY back.
	last := map[string]int{}
	for i, r := range read.Reviews {
		if sameHead(in, r) {
			last[r.Writer.UserID] = i
		}
	}
	// latest is each writer's counted record, by index.
	latest := map[string]int{}
	authorRisk := false
	for i, r := range read.Reviews {
		rec := Record{ID: r.ID, Sequence: r.TaskSequence, Writer: r.Writer.UserID, Verdict: r.Record.Verdict}
		rec.Reason = eligibility(in, authors, r)
		if (rec.Reason == Counted || rec.Reason == Author) && last[r.Writer.UserID] != i {
			rec.Reason = Superseded
		}
		if rec.Reason == Author && r.Record.OwnerRisk != nil {
			authorRisk = true
		}
		if rec.Reason == Counted {
			latest[r.Writer.UserID] = i
		}
		out.Records = append(out.Records, rec)
	}
	s := Summary{Full: len(read.Reviews) >= hubteams.MaxTaskReviews, OwnerRisk: authorRisk}
	for _, i := range sortedValues(latest) {
		r := read.Reviews[i]
		w := r.Writer.UserID
		if r.Record.Verdict != verdictReady {
			s.Blocking = appendName(s.Blocking, w)
			continue
		}
		if slices.Contains(r.WriterRoles, roleReviewer) {
			s.ReadyReviewer = appendName(s.ReadyReviewer, w)
		}
		if slices.Contains(r.WriterRoles, roleArchitect) {
			s.ReadyArchitect = appendName(s.ReadyArchitect, w)
		}
		if r.Record.OwnerRisk != nil {
			s.OwnerRisk = true
		}
	}
	// A full task comes before a READY: no writer can add a record to it,
	// so a reviewer could not supersede its READY with a later return.
	switch {
	case len(s.Blocking) > 0:
		s.State = stateBlocked
	case s.Full:
		s.State, s.Reason = stateFull, "task_full"
	case len(s.ReadyReviewer) > 0 || len(s.ReadyArchitect) > 0:
		s.State = stateReady
	default:
		s.State = stateNone
	}
	out.Summary = s
	return out
}

// sameHead reports whether r is a hub user's record of this team at this
// head: the records among which a writer's latest supersedes the rest.
func sameHead(in Input, r hubteams.Review) bool {
	return r.Team.ServiceID == in.ServiceID && r.Team.TeamID == in.TeamID && r.Writer.Kind == "user" &&
		r.Writer.UserID != "" && r.Record.Subject.Kind == "head" && r.Record.Subject.Value == in.Head
}

// scope is "" for a record of this team, by a hub user, for this pull
// request and head, or the reason it is not one.
func scope(in Input, r hubteams.Review) string {
	switch {
	case r.Team.ServiceID != in.ServiceID || r.Team.TeamID != in.TeamID:
		return OtherTeam
	case r.Writer.Kind != "user" || r.Writer.UserID == "":
		return NoUser
	case r.Record.PullRequest != in.PullRequest:
		return OtherPull
	case r.Record.Subject.Kind != "head" || r.Record.Subject.Value != in.Head:
		return OtherHead
	}
	return ""
}

// eligibility is Counted, or the first reason r does not count.
func eligibility(in Input, authors map[string]bool, r hubteams.Review) string {
	if reason := scope(in, r); reason != "" {
		return reason
	}
	switch {
	case r.IsChanged():
		return Changed
	case r.Record.AttemptID != "" && r.Record.AttemptID != in.AttemptID:
		return OtherAttempt
	case !slices.Contains(r.WriterRoles, roleReviewer) && !slices.Contains(r.WriterRoles, roleArchitect):
		return NoRole
	case authors[r.Writer.UserID] && r.Record.Verdict == verdictReady:
		return Author
	}
	return Counted
}

func isFullHead(h string) bool {
	if len(h) != 40 && len(h) != 64 {
		return false
	}
	return strings.Trim(h, "0123456789abcdef") == ""
}

func sortedValues(m map[string]int) []int {
	out := make([]int, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}

func appendName(list []string, name string) []string {
	if len(list) >= maxCountedNames || slices.Contains(list, name) {
		return list
	}
	return append(list, name)
}
