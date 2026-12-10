package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Value is a base branch rule question's answer. Unknown is never Present:
// a read the forge refused, a field it did not send, or a field of another
// type leaves a question unknown.
type Value string

// The answers.
const (
	Present Value = "present"
	Finding Value = "finding"
	Unknown Value = "unknown"
)

// The two questions ReadBaseRule answers (docs/DESIGN-HOST-BOUNDARY.md,
// section 12.2, requirement 1).
const (
	// QuestionRuleChange: the member's identity cannot change the base
	// branch's rule, because it holds no owner or admin role.
	QuestionRuleChange = "rule_change"
	// QuestionHubDecision: no head reaches the base branch without the
	// hub's own decision for that head.
	QuestionHubDecision = "hub_decision"
)

// BaseRuleOptions names what ReadBaseRule judges.
type BaseRuleOptions struct {
	// Branch is the base branch; empty means the repository's default.
	Branch string
	// Check and AppID are, on GitHub, the required check the hub sets and
	// the ID of the hub's application, which must be its bound source.
	// Without both, GitHub's hub_decision is unknown.
	Check string
	AppID int64
}

// Answer is one question's answer.
type Answer struct {
	Question string `json:"question"`
	Value    Value  `json:"value"`
	// Text is the answer as one line.
	Text string `json:"text"`
	// Rules is what each rule source read said, one line each, naming the
	// source.
	Rules []string `json:"rules,omitempty"`
}

// BaseRuleReport is what ReadBaseRule read.
type BaseRuleReport struct {
	Forge      Kind     `json:"forge"`
	Repository string   `json:"repository"`
	Branch     string   `json:"branch"`
	Status     Value    `json:"status"`
	Answers    []Answer `json:"answers"`
}

// githubActionsSlug is the application whose bound check any identity with
// write access can set, through a workflow.
const githubActionsSlug = "github-actions"

// ReadBaseRule reads the base branch's rule of the repository at path, as
// token's identity sees it, and answers the two questions. It only reads.
// An error is returned only when the base branch cannot be named.
func (c *Client) ReadBaseRule(ctx context.Context, host string, k Kind, token, path string, o BaseRuleOptions) (BaseRuleReport, error) {
	branch := o.Branch
	if branch == "" {
		b, err := c.DefaultBranch(ctx, host, k, token, path)
		if err != nil {
			return BaseRuleReport{}, fmt.Errorf("read the default branch of %s: %w", path, err)
		}
		branch = b
	}
	r := BaseRuleReport{Forge: k, Repository: path, Branch: branch}
	switch k {
	case GitHub:
		r.Answers = c.githubRule(ctx, host, token, path, branch, o)
	case Gitea:
		r.Answers = c.giteaRule(ctx, host, token, path, branch)
	case GitLab:
		r.Answers = c.gitlabRule(ctx, host, token, path, branch)
	default:
		return BaseRuleReport{}, fmt.Errorf("unknown forge dialect %q", k)
	}
	r.Status = overall(r.Answers)
	return r, nil
}

// overall is a finding when any answer is one, else unknown when any is,
// else present.
func overall(as []Answer) Value {
	v := Present
	for _, a := range as {
		switch a.Value {
		case Finding:
			return Finding
		case Unknown:
			v = Unknown
		case Present:
		default:
			v = Unknown
		}
	}
	if len(as) == 0 {
		return Unknown
	}
	return v
}

// unknownText marks an unknown answer as not counted.
func unknownText(format string, a ...any) string {
	return "unknown: " + fmt.Sprintf(format, a...) + " (not counted as present)"
}

// readJSON is one read decoded as generic JSON, numbers kept exact.
func (c *Client) readJSON(ctx context.Context, host string, k Kind, token, p string) (any, error) {
	var raw json.RawMessage
	if err := c.get(ctx, host, k, token, p, &raw); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("the forge's answer is not JSON: %w", err)
	}
	return v, nil
}

// errField is a field the forge did not send, or sent with another type.
type errField struct{ name, want string }

func (e errField) Error() string {
	return fmt.Sprintf("the forge's answer has no %s %s", e.want, e.name)
}

// at walks v by keys; a missing key or a non-object on the way is an
// errField.
func at(v any, want string, keys ...string) (any, error) {
	cur := v
	for _, key := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, errField{strings.Join(keys, "."), want}
		}
		if cur, ok = m[key]; !ok {
			return nil, errField{strings.Join(keys, "."), want}
		}
	}
	return cur, nil
}

func boolAt(v any, keys ...string) (bool, error) {
	x, err := at(v, "boolean", keys...)
	if err != nil {
		return false, err
	}
	b, ok := x.(bool)
	if !ok {
		return false, errField{strings.Join(keys, "."), "boolean"}
	}
	return b, nil
}

func stringAt(v any, keys ...string) (string, error) {
	x, err := at(v, "string", keys...)
	if err != nil {
		return "", err
	}
	s, ok := x.(string)
	if !ok {
		return "", errField{strings.Join(keys, "."), "string"}
	}
	return s, nil
}

func listAt(v any, keys ...string) ([]any, error) {
	x, err := at(v, "list", keys...)
	if err != nil {
		return nil, err
	}
	l, ok := x.([]any)
	if !ok {
		return nil, errField{strings.Join(keys, "."), "list"}
	}
	return l, nil
}

// intOf is a JSON integer; ok is false for anything else, null included.
func intOf(x any) (int64, bool) {
	n, ok := x.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(n.String(), 10, 64)
	return i, err == nil
}

// readErr is a failed read as an unknown answer's reason.
func readErr(what string, err error) string {
	switch {
	case errors.Is(err, ErrNotFound):
		return what + ": the forge shows it to no one with this token (not found)"
	case errors.Is(err, ErrRejected), errors.Is(err, ErrForbidden):
		return what + ": the forge refused the read to this token"
	}
	var f errField
	if errors.As(err, &f) {
		return what + ": " + f.Error()
	}
	return what + ": " + err.Error()
}

// ruleChange answers rule_change from the admin flag.
func ruleChange(read string, admin bool, err error) Answer {
	a := Answer{Question: QuestionRuleChange}
	switch {
	case err != nil:
		a.Value, a.Text = Unknown, unknownText("%s", readErr(read, err))
	case admin:
		a.Value, a.Text = Finding, read+": the member's identity can change the base branch's rule: it holds the admin role"
	default:
		a.Value, a.Text = Present, read+": the member's identity holds no admin role"
	}
	return a
}

// --- GitHub ---

// ghSource is one GitHub rule source's verdict on the hub's check.
type ghSource struct {
	value Value
	line  string
}

func (c *Client) githubRule(ctx context.Context, host, token, path, branch string, o BaseRuleOptions) []Answer {
	read := "GitHub: the repository's permissions for this token"
	repo, err := c.readJSON(ctx, host, GitHub, token, repoPath(GitHub, path))
	var admin bool
	if err == nil {
		admin, err = boolAt(repo, "permissions", "admin")
	}
	answers := []Answer{ruleChange(read, admin, err)}
	adminErr := err

	hub := Answer{Question: QuestionHubDecision}
	if o.Check == "" || o.AppID <= 0 {
		hub.Value = Unknown
		hub.Text = unknownText("GitHub: the hub's check is not judged without --check NAME and --app-id ID")
		return append(answers, hub)
	}
	actions, actionsErr := c.appID(ctx, host, token, githubActionsSlug)
	judge := func(source string, bound int64, isBound bool) ghSource {
		switch {
		case !isBound:
			return ghSource{Finding, fmt.Sprintf("%s: the check %q names no bound source, so any identity with write access can set it", source, o.Check)}
		case bound != o.AppID:
			return ghSource{Finding, fmt.Sprintf("%s: the check %q is bound to application %d, not the hub's application %d", source, o.Check, bound, o.AppID)}
		case actionsErr != nil:
			return ghSource{Unknown, unknownText("%s: the check %q is bound to application %d, and %s", source, o.Check, bound,
				readErr("GitHub Actions' application record", actionsErr))}
		case bound == actions:
			return ghSource{Finding, fmt.Sprintf("%s: the check %q is bound to GitHub Actions (application %d), which any identity with write access can set through a workflow", source, o.Check, bound)}
		}
		return ghSource{Present, fmt.Sprintf("%s: the check %q is required and bound to the hub's application %d", source, o.Check, bound)}
	}
	var sources []ghSource
	sources = append(sources, c.githubClassic(ctx, host, token, path, branch, o.Check, admin, adminErr, judge))
	sources = append(sources, c.githubRulesets(ctx, host, token, path, branch, o.Check, judge)...)
	hub.Value, hub.Text = Finding, fmt.Sprintf("GitHub: no rule that applies to %s requires the check %q bound to the hub's application %d", branch, o.Check, o.AppID)
	unknown := false
	for _, s := range sources {
		hub.Rules = append(hub.Rules, s.line)
		switch s.value {
		case Present:
			hub.Value, hub.Text = Present, s.line
		case Unknown:
			unknown = true
		}
	}
	if hub.Value != Present && unknown {
		hub.Value = Unknown
		hub.Text = unknownText("GitHub: no rule that applies to %s is known to require the check %q bound to the hub's application %d", branch, o.Check, o.AppID)
	}
	return append(answers, hub)
}

// appID is the ID of the GitHub application slug, read from the forge.
func (c *Client) appID(ctx context.Context, host, token, slug string) (int64, error) {
	v, err := c.readJSON(ctx, host, GitHub, token, "/apps/"+url.PathEscape(slug))
	if err != nil {
		return 0, err
	}
	x, err := at(v, "integer", "id")
	if err != nil {
		return 0, err
	}
	id, ok := intOf(x)
	if !ok || id <= 0 {
		return 0, errField{"id", "integer"}
	}
	return id, nil
}

// githubClassic reads the branch's classic protection. Under the enforcement
// non_admins the admin role merges past its required checks, so there the
// source holds only for an identity known not to hold that role.
func (c *Client) githubClassic(ctx context.Context, host, token, path, branch, check string,
	admin bool, adminErr error, judge func(string, int64, bool) ghSource) ghSource {
	source := "GitHub: branch protection of " + branch
	v, err := c.readJSON(ctx, host, GitHub, token, repoPath(GitHub, path)+"/branches/"+escapePath(branch))
	if err != nil {
		return ghSource{Unknown, unknownText("%s", readErr(source, err))}
	}
	protected, err := boolAt(v, "protected")
	if err != nil {
		return ghSource{Unknown, unknownText("%s", readErr(source, err))}
	}
	if !protected {
		return ghSource{Finding, source + ": the branch is not protected"}
	}
	enabled, err := boolAt(v, "protection", "enabled")
	if err != nil {
		return ghSource{Unknown, unknownText("%s", readErr(source, err))}
	}
	if !enabled {
		return ghSource{Finding, source + ": no classic protection is enabled"}
	}
	level, err := stringAt(v, "protection", "required_status_checks", "enforcement_level")
	if err != nil {
		return ghSource{Unknown, unknownText("%s", readErr(source, err))}
	}
	switch level {
	case "everyone":
	case "non_admins":
		if adminErr != nil {
			return ghSource{Unknown, unknownText("%s: its required checks do not apply to the admin role, and whether the member's identity holds it is not known", source)}
		}
		if admin {
			return ghSource{Finding, source + ": its required checks do not apply to the admin role, which the member's identity holds"}
		}
	case "off":
		return ghSource{Finding, source + ": its required checks are off"}
	default:
		return ghSource{Unknown, unknownText("%s: its required checks' enforcement %q is not one this command reads", source, level)}
	}
	checks, err := listAt(v, "protection", "required_status_checks", "checks")
	if err != nil {
		return ghSource{Unknown, unknownText("%s", readErr(source, err))}
	}
	for _, ch := range checks {
		name, err := stringAt(ch, "context")
		if err != nil {
			return ghSource{Unknown, unknownText("%s", readErr(source, err))}
		}
		if name != check {
			continue
		}
		raw, err := at(ch, "integer or null", "app_id")
		if err != nil {
			return ghSource{Unknown, unknownText("%s", readErr(source, err))}
		}
		if raw == nil {
			return judge(source, 0, false)
		}
		id, ok := intOf(raw)
		if !ok {
			return ghSource{Unknown, unknownText("%s", readErr(source, errField{"app_id", "integer or null"}))}
		}
		return judge(source, id, true)
	}
	return ghSource{Finding, fmt.Sprintf("%s: the check %q is not required", source, check)}
}

// githubRulesets reads the rulesets that apply to the branch, each with its
// enforcement and whether the token's identity may bypass it.
func (c *Client) githubRulesets(ctx context.Context, host, token, path, branch, check string,
	judge func(string, int64, bool) ghSource) []ghSource {
	source := "GitHub: rulesets that apply to " + branch
	rules, err := c.githubRulePages(ctx, host, token, repoPath(GitHub, path)+"/rules/branches/"+escapePath(branch))
	if err != nil {
		return []ghSource{{Unknown, unknownText("%s", readErr(source, err))}}
	}
	var out []ghSource
	for _, rule := range rules {
		typ, err := stringAt(rule, "type")
		if err != nil {
			out = append(out, ghSource{Unknown, unknownText("%s", readErr(source, err))})
			continue
		}
		if typ != "required_status_checks" {
			continue
		}
		rawID, err := at(rule, "integer", "ruleset_id")
		id, ok := intOf(rawID)
		if err != nil || !ok {
			out = append(out, ghSource{Unknown, unknownText("%s", readErr(source, errField{"ruleset_id", "integer"}))})
			continue
		}
		rs := fmt.Sprintf("GitHub: ruleset %d on %s", id, branch)
		checks, err := listAt(rule, "parameters", "required_status_checks")
		if err != nil {
			out = append(out, ghSource{Unknown, unknownText("%s", readErr(rs, err))})
			continue
		}
		var verdict *ghSource
		for _, ch := range checks {
			name, err := stringAt(ch, "context")
			if err != nil {
				verdict = &ghSource{Unknown, unknownText("%s", readErr(rs, err))}
				break
			}
			if name != check {
				continue
			}
			m, _ := ch.(map[string]any)
			raw, has := m["integration_id"]
			var s ghSource
			switch bound, isInt := intOf(raw); {
			case !has || raw == nil:
				s = judge(rs, 0, false)
			case !isInt:
				s = ghSource{Unknown, unknownText("%s", readErr(rs, errField{"integration_id", "integer"}))}
			default:
				s = judge(rs, bound, true)
			}
			verdict = &s
			break
		}
		if verdict == nil {
			continue
		}
		if verdict.value == Present {
			*verdict = c.githubBypass(ctx, host, token, path, id, rs, *verdict)
		}
		out = append(out, *verdict)
	}
	if len(out) == 0 {
		out = append(out, ghSource{Finding, fmt.Sprintf("%s: none requires the check %q", source, check)})
	}
	return out
}

// The rules that apply to a branch are read in pages of rulePage, at most
// maxRulePages of them.
const (
	rulePage     = 100
	maxRulePages = 10
)

// githubRulePages reads every page of the rules that apply to a branch. A
// last page that is still full leaves the list incomplete, which is an
// error, never a shorter list.
func (c *Client) githubRulePages(ctx context.Context, host, token, list string) ([]any, error) {
	var rules []any
	for page := 1; page <= maxRulePages; page++ {
		v, err := c.readJSON(ctx, host, GitHub, token, fmt.Sprintf("%s?per_page=%d&page=%d", list, rulePage, page))
		if err != nil {
			return nil, err
		}
		batch, ok := v.([]any)
		if !ok {
			return nil, errField{"rules", "list"}
		}
		rules = append(rules, batch...)
		if len(batch) < rulePage {
			return rules, nil
		}
	}
	return nil, fmt.Errorf("the limit of %d rules read was reached, and whether more apply is not known", rulePage*maxRulePages)
}

// githubBypass keeps a ruleset's present verdict only while the ruleset is
// active and the token's identity may never bypass it.
func (c *Client) githubBypass(ctx context.Context, host, token, path string, id int64, rs string, s ghSource) ghSource {
	v, err := c.readJSON(ctx, host, GitHub, token, repoPath(GitHub, path)+"/rulesets/"+strconv.FormatInt(id, 10))
	if err != nil {
		return ghSource{Unknown, unknownText("%s", readErr(rs, err))}
	}
	enf, err := stringAt(v, "enforcement")
	if err != nil {
		return ghSource{Unknown, unknownText("%s", readErr(rs, err))}
	}
	if enf != "active" {
		return ghSource{Finding, fmt.Sprintf("%s: the ruleset's enforcement is %q, not active", rs, enf)}
	}
	by, err := stringAt(v, "current_user_can_bypass")
	if err != nil {
		return ghSource{Unknown, unknownText("%s: whether the member's identity may bypass it is not shown to this token", rs)}
	}
	switch by {
	case "never":
		return s
	case "always", "pull_requests_only", "exempt":
		return ghSource{Finding, fmt.Sprintf("%s: the member's identity may bypass it (%s)", rs, by)}
	}
	return ghSource{Unknown, unknownText("%s: the bypass %q is not one this command reads", rs, by)}
}

// --- Gitea ---

func (c *Client) giteaRule(ctx context.Context, host, token, path, branch string) []Answer {
	read := "Gitea: the repository's permissions for this token"
	repo, err := c.readJSON(ctx, host, Gitea, token, repoPath(Gitea, path))
	var admin bool
	if err == nil {
		admin, err = boolAt(repo, "permissions", "admin")
	}
	answers := []Answer{ruleChange(read, admin, err)}

	source := "Gitea: the protection of " + branch
	hub := Answer{Question: QuestionHubDecision}
	v, err := c.readJSON(ctx, host, Gitea, token, repoPath(Gitea, path)+"/branches/"+escapePath(branch))
	var protected, push, merge bool
	if err == nil {
		protected, err = boolAt(v, "protected")
	}
	if err == nil {
		push, err = boolAt(v, "user_can_push")
	}
	if err == nil {
		merge, err = boolAt(v, "user_can_merge")
	}
	switch {
	case err != nil:
		hub.Value, hub.Text = Unknown, unknownText("%s", readErr(source, err))
	case !protected:
		hub.Value, hub.Text = Finding, source+": a head can reach "+branch+" without the hub's decision: the branch is not protected"
	case push || merge:
		var can []string
		if push {
			can = append(can, "push to")
		}
		if merge {
			can = append(can, "merge into")
		}
		hub.Value = Finding
		hub.Text = source + ": a head can reach " + branch + " without the hub's decision: the member's identity can " +
			strings.Join(can, " and ") + " it"
	default:
		hub.Value, hub.Text = Present, source+": the member's identity can neither push to nor merge into "+branch
	}
	return append(answers, hub)
}

// --- GitLab ---

// gitlabMaintainer is GitLab's Maintainer role level, the lowest that may
// change a protected branch's rule.
const gitlabMaintainer = 40

func (c *Client) gitlabRule(ctx context.Context, host, token, path, branch string) []Answer {
	read := "GitLab: the member's role in the project"
	level, lerr := c.gitlabLevel(ctx, host, token, path)
	rc := Answer{Question: QuestionRuleChange}
	switch {
	case lerr != nil:
		rc.Value, rc.Text = Unknown, unknownText("%s", readErr(read, lerr))
	case level >= gitlabMaintainer:
		rc.Value, rc.Text = Finding, fmt.Sprintf("%s: the member's identity can change the base branch's rule: its role level is %d (Maintainer or above)", read, level)
	default:
		rc.Value, rc.Text = Present, fmt.Sprintf("%s: the member's role level is %d, below Maintainer", read, level)
	}
	answers := []Answer{rc}

	source := "GitLab: the protected branch " + branch
	hub := Answer{Question: QuestionHubDecision}
	finding := func(why string) Answer {
		hub.Value, hub.Text = Finding, source+": a head can reach "+branch+" without the hub's decision: "+why
		return hub
	}
	unknown := func(err error) Answer {
		hub.Value, hub.Text = Unknown, unknownText("%s", readErr(source, err))
		return hub
	}
	v, err := c.readJSON(ctx, host, GitLab, token, repoPath(GitLab, path)+"/repository/branches/"+url.PathEscape(branch))
	var protected, push bool
	if err == nil {
		protected, err = boolAt(v, "protected")
	}
	if err == nil && protected {
		push, err = boolAt(v, "can_push")
	}
	switch {
	case err != nil:
		return append(answers, unknown(err))
	case !protected:
		return append(answers, finding("the branch is not protected"))
	case push:
		return append(answers, finding("the member's identity can push to it"))
	case lerr != nil:
		return append(answers, unknown(lerr))
	}
	pb, err := c.readJSON(ctx, host, GitLab, token, repoPath(GitLab, path)+"/protected_branches/"+url.PathEscape(branch))
	if err != nil {
		return append(answers, unknown(err))
	}
	levels, err := listAt(pb, "merge_access_levels")
	if err != nil {
		return append(answers, unknown(err))
	}
	// A protected branch lists at least one level ("No one" is 0), so an
	// empty list is not an answer this reader understands.
	if len(levels) == 0 {
		return append(answers, unknown(errors.New("its merge rule lists no level")))
	}
	me, err := c.gitlabUserID(ctx, host, token)
	if err != nil {
		return append(answers, unknown(err))
	}
	// A grant that decides the answer wins over any entry left uncertain,
	// in whatever order the forge lists them.
	var uncertain error
	for _, l := range levels {
		m, ok := l.(map[string]any)
		if !ok {
			uncertain = errField{"merge_access_levels", "list of objects"}
			continue
		}
		g, hasGroup := m["group_id"]
		u, hasUser := m["user_id"]
		if id, ok := intOf(u); ok && id == me {
			return append(answers, finding("the member's identity is named among those allowed to merge"))
		}
		// Both keys are sent on every entry, null where they do not apply;
		// an omitted one leaves the entry's recipient unknown.
		if !hasGroup || !hasUser {
			uncertain = errField{"merge_access_levels.group_id and user_id", "integer or null"}
			continue
		}
		if g != nil {
			uncertain = errors.New("a group may merge into it, and the member's groups are not read")
			continue
		}
		if u != nil {
			if _, ok := intOf(u); !ok {
				uncertain = errField{"merge_access_levels.user_id", "integer"}
			}
			continue
		}
		al, ok := intOf(m["access_level"])
		if !ok {
			uncertain = errField{"merge_access_levels.access_level", "integer"}
			continue
		}
		if al > 0 && al <= level {
			return append(answers, finding(fmt.Sprintf("its merge rule admits role level %d, which the member holds", al)))
		}
	}
	if uncertain != nil {
		return append(answers, unknown(uncertain))
	}
	hub.Value, hub.Text = Present, source+": the member's identity can neither push to nor merge into "+branch
	return append(answers, hub)
}

// gitlabLevel is the token's highest role level in the project: its own or
// its group's.
func (c *Client) gitlabLevel(ctx context.Context, host, token, path string) (int64, error) {
	v, err := c.readJSON(ctx, host, GitLab, token, repoPath(GitLab, path))
	if err != nil {
		return 0, err
	}
	perms, err := at(v, "object", "permissions")
	if err != nil {
		return 0, err
	}
	pm, ok := perms.(map[string]any)
	if !ok {
		return 0, errField{"permissions", "object"}
	}
	level, seen := int64(0), false
	for _, key := range []string{"project_access", "group_access"} {
		a, has := pm[key]
		if !has {
			return 0, errField{"permissions." + key, "object or null"}
		}
		if a == nil {
			continue
		}
		raw, err := at(a, "integer", "access_level")
		if err != nil {
			return 0, err
		}
		n, ok := intOf(raw)
		if !ok {
			return 0, errField{key + ".access_level", "integer"}
		}
		seen = true
		level = max(level, n)
	}
	if !seen {
		return 0, errors.New("the forge's answer names no role of this token in the project")
	}
	return level, nil
}

// gitlabUserID is the token's own user ID.
func (c *Client) gitlabUserID(ctx context.Context, host, token string) (int64, error) {
	v, err := c.readJSON(ctx, host, GitLab, token, "/user")
	if err != nil {
		return 0, err
	}
	raw, err := at(v, "integer", "id")
	if err != nil {
		return 0, err
	}
	id, ok := intOf(raw)
	if !ok {
		return 0, errField{"id", "integer"}
	}
	return id, nil
}
