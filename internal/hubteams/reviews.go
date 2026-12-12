package hubteams

// The review records of a task and the role holders of a team (aimem
// 0.21.0; aicrew task 01a2607b-34e1): what aicrewd reads to decide which
// internal review a pull request has. aimem stores the records and the
// roles and counts nothing; package reviewcount decides.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"time"
)

const (
	// MaxTaskReviews is the most records aimem keeps on one task; a task
	// that holds them takes no further record.
	MaxTaskReviews = 200
	// MaxReviewReply bounds the per-task read: 200 records of at most 64
	// KiB of body each, which aimem writes without HTML escaping, stay
	// inside it (aimem's own client bound).
	MaxReviewReply = 32 << 20
	// ReviewBudget bounds one per-task read, whose reply may be that large.
	ReviewBudget = 30 * time.Second
)

// The fixed sets of a record and of a role, as aimem 0.21.0 defines them.
// A value outside them is a form aicrewd does not know: the whole read is
// refused, never one entry skipped, since a skipped entry could be the one
// that blocks.
var (
	ReviewVerdicts = []string{"READY_FOR_HUMAN_MERGE", "RETURN_TO_IMPLEMENTATION", "REVIEW_COULD_NOT_RUN"}
	reviewLevels   = []string{"low", "medium", "high", "max", "ultra"}
	reviewModes    = []string{"team", "personal"}
	TeamRoles      = []string{"architect", "reviewer"}
	roleSources    = []string{"assigned", "taken"}

	headShape = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

// ReviewWriter is who wrote a record, as the hub stamped it.
type ReviewWriter struct {
	Kind    string `json:"kind"`
	UserID  string `json:"user_id,omitempty"`
	TokenID string `json:"token_id,omitempty"`
	Name    string `json:"name"`
}

// ReviewTeam is the aicrew team a record was written for.
type ReviewTeam struct {
	ServiceID string `json:"service_id"`
	TeamID    string `json:"team_id"`
}

// ReviewContext is the writer's context at write time.
type ReviewContext struct {
	Mode string `json:"mode"`
	Role string `json:"role,omitempty"`
}

// ReviewSubject is what a record reviewed: a head is a full commit SHA.
type ReviewSubject struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// ReviewOwnerRisk is a record's owner-risk line.
type ReviewOwnerRisk struct {
	Line string `json:"line"`
}

// ReviewContent is the record as its writer sent it.
type ReviewContent struct {
	PullRequest string           `json:"pull_request,omitempty"`
	AttemptID   string           `json:"attempt_id,omitempty"`
	Subject     ReviewSubject    `json:"subject"`
	Verdict     string           `json:"verdict"`
	Level       string           `json:"level"`
	OwnerRisk   *ReviewOwnerRisk `json:"owner_risk"`
	Body        string           `json:"body"`
}

// Review is one entry of the per-task read: the stored record and the
// writer's architect and reviewer roles in the read's team as of the read.
// Changed is the hub administrator's change of the record, null when there
// is none.
type Review struct {
	ID           string          `json:"id"`
	TaskID       string          `json:"task_id"`
	TaskSequence int64           `json:"task_sequence"`
	Sequence     int64           `json:"sequence"`
	Writer       ReviewWriter    `json:"writer"`
	Team         ReviewTeam      `json:"team"`
	Context      ReviewContext   `json:"context"`
	At           time.Time       `json:"at"`
	Changed      json.RawMessage `json:"changed"`
	Record       ReviewContent   `json:"record"`
	Project      string          `json:"project"`
	WriterRoles  []string        `json:"writer_roles"`
}

// IsChanged reports whether the hub administrator changed the record.
func (r Review) IsChanged() bool {
	c := bytes.TrimSpace(r.Changed)
	return len(c) > 0 && !bytes.Equal(c, []byte("null"))
}

// TaskReviews is the per-task read: every record of one task, in its
// per-task order.
type TaskReviews struct {
	ServiceID string   `json:"service_id"`
	TeamID    string   `json:"team_id"`
	Project   string   `json:"project"`
	TaskID    string   `json:"task_id"`
	Reviews   []Review `json:"reviews"`
}

// ReadTaskReviews reads every review record of one task of a project
// granted to the team, each with its writer's roles in the team as of this
// read (review.read). A project not granted to the team, or an unknown
// project or task, is the hub's task_not_found. An answer outside the
// contract is unavailable ("answer"), whole.
func (c *Client) ReadTaskReviews(ctx context.Context, teamID, project, taskID string) (TaskReviews, error) {
	if !c.CanReadReviews() {
		return TaskReviews{}, &Error{Code: "no_credential", Reason: "review_credential"}
	}
	if !validID(teamID) || !validID(project) || !validID(taskID) {
		return TaskReviews{}, &Error{Code: "invalid_request", Reason: "review_query"}
	}
	var raw json.RawMessage
	path := "review-reads/" + url.PathEscape(teamID) + "/tasks/" + url.PathEscape(project) + "/" + url.PathEscape(taskID)
	if err := c.callBounded(ctx, http.MethodGet, path, c.cfg.ReviewTokenFile, nil, &raw, MaxReviewReply, ReviewBudget); err != nil {
		return TaskReviews{}, err
	}
	var t TaskReviews
	if err := strictDecode(raw, &t); err != nil || !alwaysSent(raw) {
		return TaskReviews{}, unavailable("shape")
	}
	if t.ServiceID != c.cfg.ServiceID || t.TeamID != teamID || t.Project != project || t.TaskID != taskID || !t.valid() {
		return TaskReviews{}, unavailable("answer")
	}
	return t, nil
}

// alwaysSent reports whether every entry of raw carries the fields aimem
// v0.21.0 always sends whose absence would otherwise read as a valid value:
// changed and record.owner_risk, each null or an object. A missing one is a
// malformed entry, not an unchanged record or one without an owner risk.
// record.attempt_id is omitted when the record names no attempt and is a
// string otherwise: an explicit null, which would read as no attempt, is a
// malformed entry too.
// The other always-sent fields the count reads are refused when absent by
// valid, since their zero value is not allowed (docs/DESIGN-HOST-BOUNDARY.md,
// 12.2).
func alwaysSent(raw []byte) bool {
	var p struct {
		Reviews []struct {
			Changed json.RawMessage `json:"changed"`
			Record  struct {
				OwnerRisk json.RawMessage `json:"owner_risk"`
				AttemptID json.RawMessage `json:"attempt_id"`
			} `json:"record"`
		} `json:"reviews"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return false
	}
	for _, r := range p.Reviews {
		if len(r.Changed) == 0 || len(r.Record.OwnerRisk) == 0 || bytes.Equal(bytes.TrimSpace(r.Record.AttemptID), []byte("null")) {
			return false
		}
	}
	return true
}

// valid is a read the contract allows: at most MaxTaskReviews entries of
// this task, in increasing sequence, each with a known form.
func (t TaskReviews) valid() bool {
	if t.Reviews == nil || len(t.Reviews) > MaxTaskReviews {
		return false
	}
	var last int64
	for _, r := range t.Reviews {
		if !r.valid(t.Project, t.TaskID) || r.TaskSequence <= last {
			return false
		}
		last = r.TaskSequence
	}
	return true
}

func (r Review) valid(project, taskID string) bool {
	switch {
	case !validID(r.ID), r.TaskID != taskID, r.Project != project, r.TaskSequence < 1, r.Sequence < 1, r.At.IsZero():
		return false
	case r.Writer.Kind == "", r.Writer.Kind == "user" && r.Writer.UserID == "":
		return false
	case r.Team.ServiceID == "" || r.Team.TeamID == "":
		return false
	case !slices.Contains(reviewModes, r.Context.Mode), (r.Context.Mode == "team") != (r.Context.Role != ""):
		return false
	case r.WriterRoles == nil:
		return false
	}
	for _, role := range r.WriterRoles {
		if !slices.Contains(TeamRoles, role) {
			return false
		}
	}
	if c := bytes.TrimSpace(r.Changed); len(c) > 0 && c[0] != '{' && !bytes.Equal(c, []byte("null")) {
		return false
	}
	rec := r.Record
	switch {
	case rec.Subject.Kind != "head", !headShape.MatchString(rec.Subject.Value), rec.PullRequest == "":
		return false
	case !slices.Contains(ReviewVerdicts, rec.Verdict), !slices.Contains(reviewLevels, rec.Level):
		return false
	case rec.OwnerRisk != nil && rec.OwnerRisk.Line == "":
		return false
	}
	return true
}

// RoleHolder is one holder of a role in a team: assigned by the hub
// administrator, or taken for a time by a user the administrator marked.
type RoleHolder struct {
	UserID   string     `json:"user_id"`
	UserName string     `json:"user_name"`
	Role     string     `json:"role"`
	Source   string     `json:"source"`
	Since    time.Time  `json:"since"`
	Until    *time.Time `json:"until,omitempty"`
	TakingID string     `json:"taking_id,omitempty"`
}

// RoleHolders is who holds a role in one of the peer's teams; a disabled
// profile holds none.
type RoleHolders struct {
	TeamID  string       `json:"team_id"`
	Enabled bool         `json:"enabled"`
	Holders []RoleHolder `json:"holders"`
}

// ReadRoleHolders reads who holds the architect or reviewer role in one of
// the peer's teams (team.read). An unknown team is the hub's not_found.
func (c *Client) ReadRoleHolders(ctx context.Context, teamID string) (RoleHolders, error) {
	if !c.CanRead() {
		return RoleHolders{}, &Error{Code: "no_credential", Reason: "read_credential"}
	}
	if !validID(teamID) {
		return RoleHolders{}, &Error{Code: "invalid_request", Reason: "team_id"}
	}
	var raw json.RawMessage
	if err := c.call(ctx, http.MethodGet, "team-reads/"+url.PathEscape(teamID)+"/roles", c.cfg.ReadTokenFile, nil, &raw); err != nil {
		return RoleHolders{}, err
	}
	var h RoleHolders
	if err := strictDecode(raw, &h); err != nil {
		return RoleHolders{}, unavailable("shape")
	}
	if h.TeamID != teamID || h.Holders == nil || (!h.Enabled && len(h.Holders) > 0) {
		return RoleHolders{}, unavailable("answer")
	}
	for _, x := range h.Holders {
		if x.UserID == "" || !slices.Contains(TeamRoles, x.Role) || !slices.Contains(roleSources, x.Source) {
			return RoleHolders{}, unavailable("answer")
		}
	}
	return h, nil
}

// strictDecode decodes one JSON value, refusing a field the contract does
// not name.
func strictDecode(raw []byte, out any) error {
	if err := plainKeys(raw); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// errKeys refuses a reply whose objects repeat a key or name one in another
// spelling than aimem's.
var errKeys = errors.New("hub teams: a repeated or unexpected key")

// keyShape is how aimem 0.21.0 spells every key of the review and
// role-holder reads.
var keyShape = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// maxKeyDepth bounds the nesting the walk follows; the reads nest a few
// levels.
const maxKeyDepth = 32

// plainKeys walks raw once, before it is decoded, and refuses a key that
// appears twice in one object or that is not spelled as aimem spells keys.
// encoding/json keeps the last of repeated keys and matches keys without
// regard to case, so without the walk a later key could hide an earlier
// one: an explicit null attempt_id, a changed mark or an owner risk
// (task 01a2694d-2df0).
func plainKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := walkKeys(dec, 0); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errKeys
	}
	return nil
}

func walkKeys(dec *json.Decoder, depth int) error {
	if depth > maxKeyDepth {
		return errKeys
	}
	t, err := dec.Token()
	if err != nil {
		return err
	}
	switch t {
	case json.Delim('{'):
		seen := map[string]bool{}
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := k.(string)
			if !ok || seen[key] || !keyShape.MatchString(key) {
				return errKeys
			}
			seen[key] = true
			if err := walkKeys(dec, depth+1); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	case json.Delim('['):
		for dec.More() {
			if err := walkKeys(dec, depth+1); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	}
	return nil
}
