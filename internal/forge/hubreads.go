package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// The hub's own reads (aicrew task 01a27382-0d6b, the gate check's forge
// side). They read with the hub's identity, never a member's, and every
// field is taken from its exact key: a forge answer that names a value in
// another spelling, or of another type, is an error, never a guess.

// MaxShown bounds a forge-given string repeated back in a sentence, in
// characters.
const MaxShown = 100

// Shown is a forge-given string as a sentence repeats it back: cut to
// MaxShown characters, then quoted, with every control character and line
// break escaped, so a name a member chose (a check run's name, a status's
// context, a branch) can neither run past its bound nor break the line it
// is in. A cut string says so after the quotes.
func Shown(s string) string {
	r := []rune(s)
	if len(r) <= MaxShown {
		return strconv.Quote(s)
	}
	return strconv.Quote(string(r[:MaxShown])) + " (cut)"
}

// HubPull is the hub's read of pull request n: GetPull, with every field
// the gate check judges taken from its exact key. A key that is absent or
// of another type is an error, never the decoder's zero value: the state,
// the draft flag (GitHub and GitLab; Gitea's is the title's prefix, so its
// title), the head commit, the head branch, the base, the author and the
// pull request's web address, which review records name. The member's readers
// keep GetPull as it is.
func (c *Client) HubPull(ctx context.Context, host string, k Kind, token, path string, n int64) (Pull, error) {
	p, body, err := c.getPull(ctx, host, k, token, path, n)
	if err != nil {
		return Pull{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return Pull{}, fmt.Errorf("the forge's answer is not JSON: %w", err)
	}
	type field struct {
		keys []string
		want string
	}
	var fields []field
	switch k {
	case GitLab:
		fields = []field{{[]string{"state"}, "string"}, {[]string{"draft"}, "boolean"}, {[]string{"sha"}, "string"},
			{[]string{"target_branch"}, "string"}, {[]string{"author", "username"}, "string"},
			{[]string{"source_branch"}, "string"}, {[]string{"web_url"}, "string"}}
	case Gitea:
		fields = []field{{[]string{"state"}, "string"}, {[]string{"title"}, "string"}, {[]string{"head", "sha"}, "string"},
			{[]string{"base", "ref"}, "string"}, {[]string{"user", "login"}, "string"},
			{[]string{"head", "ref"}, "string"}, {[]string{"html_url"}, "string"}}
	default:
		fields = []field{{[]string{"state"}, "string"}, {[]string{"draft"}, "boolean"}, {[]string{"head", "sha"}, "string"},
			{[]string{"base", "ref"}, "string"}, {[]string{"user", "login"}, "string"},
			{[]string{"head", "ref"}, "string"}, {[]string{"html_url"}, "string"}}
	}
	for _, f := range fields {
		name := strings.Join(f.keys, ".")
		if f.want == "boolean" {
			if _, err := boolAt(v, f.keys...); err != nil {
				return Pull{}, errField{name, f.want}
			}
			continue
		}
		if s, err := stringAt(v, f.keys...); err != nil || (s == "" && name != "title") {
			return Pull{}, errField{name, "non-empty string"}
		}
	}
	// GitHub's and Gitea's state is exactly "open" or "closed": the decoder
	// reads every other value as open. GitLab's other values already read
	// as closed.
	if k != GitLab {
		if st, _ := stringAt(v, "state"); st != "open" && st != "closed" {
			return Pull{}, errField{"state", `"open" or "closed"`}
		}
	}
	return p, nil
}

// CurrentUser is the account the token belongs to, as the forge names it:
// GitHub's and Gitea's login, GitLab's username.
func (c *Client) CurrentUser(ctx context.Context, host string, k Kind, token string) (string, error) {
	v, err := c.readJSON(ctx, host, k, token, "/user")
	if err != nil {
		return "", err
	}
	key := "login"
	if k == GitLab {
		key = "username"
	}
	name, err := stringAt(v, key)
	if err != nil || name == "" {
		return "", errField{key, "non-empty string"}
	}
	return name, nil
}

// RepositoryOwnerType is the type of the account that owns a GitHub
// repository: "User" or "Organization", from owner.type.
func (c *Client) RepositoryOwnerType(ctx context.Context, host, token, path string) (string, error) {
	v, err := c.readJSON(ctx, host, GitHub, token, repoPath(GitHub, path))
	if err != nil {
		return "", err
	}
	typ, err := stringAt(v, "owner", "type")
	if err != nil || typ == "" {
		return "", errField{"owner.type", "non-empty string"}
	}
	return typ, nil
}

// RequiredCheck is a check a GitHub rule requires: its name, and the
// application it is bound to (Bound false: any source may set it).
type RequiredCheck struct {
	Name   string `json:"name"`
	AppID  int64  `json:"app_id,omitempty"`
	Bound  bool   `json:"bound"`
	Source string `json:"source"`
}

// HubRule is the GitHub base branch's rule as the hub's identity reads it.
type HubRule struct {
	// Value is Present when a rule that applies to the branch requires the
	// hub's check bound to the hub's application, for everyone, with no
	// bypass; Finding when no rule does, or one lets someone past it;
	// Unknown when a read failed and no rule was found present.
	Value Value  `json:"value"`
	Text  string `json:"text"`
	// Rules is one line for each rule source read.
	Rules []string `json:"rules,omitempty"`
	// Required is every check any rule source requires. Complete is false
	// when a source could not be read, so the list may lack some.
	Required []RequiredCheck `json:"required,omitempty"`
	Complete bool            `json:"complete"`
}

// ReadHubRule reads the GitHub rule of branch in the repository at path with
// the hub's token: the classic branch protection and every ruleset that
// applies to the branch. check is the hub's check and appID the hub's
// application. Unlike ReadBaseRule, which judges a member's identity, it
// asks nothing of the reader's own role: a rule whose required checks do
// not apply to the admin role is a finding, since the hub cannot know
// whether a member holds it, and a ruleset that lists any bypass actor is
// one.
func (c *Client) ReadHubRule(ctx context.Context, host, token, path, branch, check string, appID int64) HubRule {
	r := HubRule{Complete: true}
	var sources []hubSource
	classic, req, ok := c.hubClassic(ctx, host, token, path, branch, check, appID)
	sources = append(sources, classic)
	r.Required = append(r.Required, req...)
	r.Complete = r.Complete && ok
	rs, req, ok := c.hubRulesets(ctx, host, token, path, branch, check, appID)
	sources = append(sources, rs...)
	r.Required = append(r.Required, req...)
	r.Complete = r.Complete && ok

	// Present when any source holds; else the first source that could not
	// be read, since it may hold; else the first finding about the hub's
	// check itself; else no rule requires it at all.
	var present, unknown, finding *hubSource
	for i := range sources {
		s := &sources[i]
		r.Rules = append(r.Rules, s.line)
		switch {
		case s.value == Present && present == nil:
			present = s
		case s.value == Unknown && unknown == nil:
			unknown = s
		case s.value == Finding && s.specific && finding == nil:
			finding = s
		}
	}
	switch {
	case present != nil:
		r.Value, r.Text = Present, present.line
	case unknown != nil:
		r.Value, r.Text = Unknown, unknown.line
	case finding != nil:
		r.Value, r.Text = Finding, finding.line
	default:
		r.Value = Finding
		r.Text = fmt.Sprintf("no rule that applies to %s requires the check %s bound to the hub's application %d", Shown(branch), check, appID)
	}
	return r
}

// hubJudge is the verdict on a required check of the hub's name.
func hubJudge(source, check string, appID, bound int64, isBound bool) hubSource {
	switch {
	case !isBound:
		return hubSource{Finding, fmt.Sprintf("%s: the check %s names no bound source, so any identity with write access can set it", source, check), true}
	case bound != appID:
		return hubSource{Finding, fmt.Sprintf("%s: the check %s is bound to application %d, not the hub's application %d", source, check, bound, appID), true}
	}
	return hubSource{Present, fmt.Sprintf("%s: the check %s is required, bound to the hub's application %d, for everyone", source, check, appID), false}
}

// hubClassic reads the classic branch protection: its verdict on the hub's
// check, the checks it requires, and whether that list is whole.
func (c *Client) hubClassic(ctx context.Context, host, token, path, branch, check string, appID int64) (hubSource, []RequiredCheck, bool) {
	source := "the branch protection of " + Shown(branch)
	v, err := c.readJSON(ctx, host, GitHub, token, repoPath(GitHub, path)+"/branches/"+escapePath(branch))
	if err != nil {
		return hubSource{Unknown, readErr(source, err), false}, nil, false
	}
	protected, err := boolAt(v, "protected")
	if err != nil {
		return hubSource{Unknown, readErr(source, err), false}, nil, false
	}
	if !protected {
		return hubSource{Finding, source + ": the branch is not protected", false}, nil, true
	}
	enabled, err := boolAt(v, "protection", "enabled")
	if err != nil {
		return hubSource{Unknown, readErr(source, err), false}, nil, false
	}
	if !enabled {
		return hubSource{Finding, source + ": no classic protection is enabled", false}, nil, true
	}
	level, err := stringAt(v, "protection", "required_status_checks", "enforcement_level")
	if err != nil {
		return hubSource{Unknown, readErr(source, err), false}, nil, false
	}
	checks, err := listAt(v, "protection", "required_status_checks", "checks")
	if err != nil {
		return hubSource{Unknown, readErr(source, err), false}, nil, false
	}
	var req []RequiredCheck
	verdict := hubSource{Finding, fmt.Sprintf("%s: the check %s is not required", source, check), false}
	for _, ch := range checks {
		name, err := stringAt(ch, "context")
		if err != nil {
			return hubSource{Unknown, readErr(source, err), false}, nil, false
		}
		raw, err := at(ch, "integer or null", "app_id")
		if err != nil {
			return hubSource{Unknown, readErr(source, err), false}, nil, false
		}
		rc := RequiredCheck{Name: name, Source: source}
		if raw != nil {
			id, ok := intOf(raw)
			if !ok {
				return hubSource{Unknown, readErr(source, errField{"app_id", "integer or null"}), false}, nil, false
			}
			// GitHub answers -1 for "any source".
			rc.AppID, rc.Bound = id, id > 0
		}
		req = append(req, rc)
		if name == check {
			verdict = hubJudge(source, check, appID, rc.AppID, rc.Bound)
		}
	}
	switch level {
	case "everyone":
	case "non_admins":
		if verdict.value == Present {
			verdict = hubSource{Finding, source + ": its required checks do not apply to the admin role", true}
		}
	case "off":
		return hubSource{Finding, source + ": its required checks are off", true}, nil, true
	default:
		return hubSource{Unknown, fmt.Sprintf("%s: its required checks' enforcement %s is not one the hub reads", source, Shown(level)), false}, req, false
	}
	return verdict, req, true
}

// hubRulesets reads the rulesets that apply to branch: a verdict for each
// one that requires checks, the checks they require, and whether that list
// is whole.
func (c *Client) hubRulesets(ctx context.Context, host, token, path, branch, check string, appID int64) ([]hubSource, []RequiredCheck, bool) {
	source := "the rulesets that apply to " + Shown(branch)
	rules, err := c.githubRulePages(ctx, host, token, repoPath(GitHub, path)+"/rules/branches/"+escapePath(branch))
	if err != nil {
		return []hubSource{{Unknown, readErr(source, err), false}}, nil, false
	}
	var out []hubSource
	var req []RequiredCheck
	whole := true
	for _, rule := range rules {
		typ, err := stringAt(rule, "type")
		if err != nil {
			out = append(out, hubSource{Unknown, readErr(source, err), false})
			whole = false
			continue
		}
		if typ != "required_status_checks" {
			if strings.EqualFold(typ, "required_status_checks") {
				// The same type in another spelling: whether it binds is
				// not known, so the source is not readable.
				out = append(out, hubSource{Unknown, readErr(source, errField{"type", `"required_status_checks" exactly`}), false})
				whole = false
			}
			continue
		}
		id, ok := intOf(mapValue(rule, "ruleset_id"))
		if !ok {
			out = append(out, hubSource{Unknown, readErr(source, errField{"ruleset_id", "integer"}), false})
			whole = false
			continue
		}
		rs := fmt.Sprintf("ruleset %d on %s", id, Shown(branch))
		checks, err := listAt(rule, "parameters", "required_status_checks")
		if err != nil {
			out = append(out, hubSource{Unknown, readErr(rs, err), false})
			whole = false
			continue
		}
		var verdict *hubSource
		for _, ch := range checks {
			name, err := stringAt(ch, "context")
			if err != nil {
				verdict = &hubSource{Unknown, readErr(rs, err), false}
				whole = false
				break
			}
			rc := RequiredCheck{Name: name, Source: rs}
			raw, has := ch.(map[string]any)["integration_id"]
			switch bound, isInt := intOf(raw); {
			case !has || raw == nil:
			case !isInt:
				verdict = &hubSource{Unknown, readErr(rs, errField{"integration_id", "integer"}), false}
				whole = false
			default:
				rc.AppID, rc.Bound = bound, bound > 0
			}
			if verdict != nil && verdict.value == Unknown {
				break
			}
			req = append(req, rc)
			if name == check {
				s := hubJudge(rs, check, appID, rc.AppID, rc.Bound)
				verdict = &s
			}
		}
		if verdict == nil {
			continue
		}
		if verdict.value == Present {
			*verdict = c.hubBypass(ctx, host, token, path, id, rs, *verdict)
		}
		out = append(out, *verdict)
	}
	if len(out) == 0 {
		out = append(out, hubSource{Finding, fmt.Sprintf("%s: none requires the check %s", source, check), false})
	}
	return out, req, whole
}

// hubBypass keeps a ruleset's present verdict only while the ruleset is
// active and lists no bypass actor at all: the hub cannot tell whether an
// actor is a member's identity.
func (c *Client) hubBypass(ctx context.Context, host, token, path string, id int64, rs string, s hubSource) hubSource {
	v, err := c.readJSON(ctx, host, GitHub, token, repoPath(GitHub, path)+"/rulesets/"+strconv.FormatInt(id, 10))
	if err != nil {
		return hubSource{Unknown, readErr(rs, err), false}
	}
	enf, err := stringAt(v, "enforcement")
	if err != nil {
		return hubSource{Unknown, readErr(rs, err), false}
	}
	if enf != "active" {
		return hubSource{Finding, fmt.Sprintf("%s: the ruleset's enforcement is %s, not active", rs, Shown(enf)), true}
	}
	actors, err := listAt(v, "bypass_actors")
	if err != nil {
		return hubSource{Unknown, rs + ": the bypass list of the ruleset is not readable with the hub's identity", false}
	}
	if len(actors) > 0 {
		typ, _ := stringAt(actors[0], "actor_type")
		aid, _ := intOf(mapValue(actors[0], "actor_id"))
		who := "an actor"
		if typ != "" {
			who = Shown(typ)
		}
		return hubSource{Finding, fmt.Sprintf("%s: the ruleset lets %s %d bypass it", rs, who, aid), true}
	}
	return s
}

// hubSource is one rule source's verdict on the hub's check. specific marks
// a finding about the hub's check itself (its binding, its enforcement, a
// bypass), as against a source that does not require it at all.
type hubSource struct {
	value    Value
	line     string
	specific bool
}

// mapValue is m[key] when v is a map, else nil.
func mapValue(v any, key string) any {
	m, _ := v.(map[string]any)
	return m[key]
}

// CheckRun is a GitHub check run at a commit.
type CheckRun struct {
	ID         int64  `json:"id,omitempty"`
	Name       string `json:"name"`
	AppID      int64  `json:"app_id"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
}

// CommitStatus is a commit status's latest state for its context.
type CommitStatus struct {
	Context string `json:"context"`
	State   string `json:"state"`
}

// The CI reads are made in pages of ciPage, at most maxCIPages of them.
const (
	ciPage     = 100
	maxCIPages = 10
)

// ErrOtherHead is a CI read whose answer names another commit than the one
// asked for.
var ErrOtherHead = errors.New("the forge's answer is for another commit")

// CheckRunsAt reads every check run at sha in the GitHub repository at path,
// each with the ID of the application that set it. A run whose head_sha is
// not sha is ErrOtherHead; a list longer than the pages read is an error,
// never a shorter list.
func (c *Client) CheckRunsAt(ctx context.Context, host, token, path, sha string) ([]CheckRun, error) {
	var runs []CheckRun
	var total int64
	for page := 1; page <= maxCIPages; page++ {
		v, err := c.readJSON(ctx, host, GitHub, token,
			fmt.Sprintf("%s/commits/%s/check-runs?per_page=%d&page=%d", repoPath(GitHub, path), url.PathEscape(sha), ciPage, page))
		if err != nil {
			return nil, err
		}
		count, ok := intOf(mapValue(v, "total_count"))
		if !ok {
			return nil, errField{"total_count", "integer"}
		}
		if page == 1 {
			total = count
		} else if count != total {
			return nil, fmt.Errorf("the forge counted %d check runs on page 1 and %d on page %d", total, count, page)
		}
		batch, err := listAt(v, "check_runs")
		if err != nil {
			return nil, err
		}
		for _, raw := range batch {
			head, err := stringAt(raw, "head_sha")
			if err != nil {
				return nil, err
			}
			if head != sha {
				return nil, ErrOtherHead
			}
			r := CheckRun{}
			if r.Name, err = stringAt(raw, "name"); err != nil {
				return nil, err
			}
			if r.Status, err = stringAt(raw, "status"); err != nil {
				return nil, err
			}
			if concl := mapValue(raw, "conclusion"); concl != nil {
				s, ok := concl.(string)
				if !ok {
					return nil, errField{"conclusion", "string or null"}
				}
				r.Conclusion = s
			}
			id, ok := intOf(mapValue(mapValue(raw, "app"), "id"))
			if !ok {
				return nil, errField{"app.id", "integer"}
			}
			r.AppID = id
			if r.ID, ok = intOf(mapValue(raw, "id")); !ok {
				return nil, errField{"id", "integer"}
			}
			runs = append(runs, r)
		}
		switch {
		case int64(len(runs)) > total:
			return nil, fmt.Errorf("the forge counted %d check runs and listed more", total)
		case int64(len(runs)) == total:
			return runs, nil
		}
		if len(batch) < ciPage {
			return nil, fmt.Errorf("the forge counted %d check runs and listed %d", total, len(runs))
		}
	}
	return nil, fmt.Errorf("the limit of %d check runs read was reached, and whether more exist is not known", ciPage*maxCIPages)
}

// StatusesAt reads the latest commit status of every context at sha in the
// GitHub repository at path, from the combined status.
func (c *Client) StatusesAt(ctx context.Context, host, token, path, sha string) ([]CommitStatus, error) {
	var out []CommitStatus
	var total int64
	for page := 1; page <= maxCIPages; page++ {
		v, err := c.readJSON(ctx, host, GitHub, token,
			fmt.Sprintf("%s/commits/%s/status?per_page=%d&page=%d", repoPath(GitHub, path), url.PathEscape(sha), ciPage, page))
		if err != nil {
			return nil, err
		}
		head, err := stringAt(v, "sha")
		if err != nil {
			return nil, err
		}
		if head != sha {
			return nil, ErrOtherHead
		}
		count, ok := intOf(mapValue(v, "total_count"))
		if !ok {
			return nil, errField{"total_count", "integer"}
		}
		if page == 1 {
			total = count
		} else if count != total {
			return nil, fmt.Errorf("the forge counted %d commit statuses on page 1 and %d on page %d", total, count, page)
		}
		batch, err := listAt(v, "statuses")
		if err != nil {
			return nil, err
		}
		for _, raw := range batch {
			s := CommitStatus{}
			if s.Context, err = stringAt(raw, "context"); err != nil {
				return nil, err
			}
			if s.State, err = stringAt(raw, "state"); err != nil {
				return nil, err
			}
			switch s.State {
			case "success", "pending", "failure", "error":
			default:
				return nil, errField{"state", `"success", "pending", "failure" or "error"`}
			}
			out = append(out, s)
		}
		switch {
		case int64(len(out)) > total:
			return nil, fmt.Errorf("the forge counted %d commit statuses and listed more", total)
		case int64(len(out)) == total:
			return out, nil
		}
		if len(batch) < ciPage {
			return nil, fmt.Errorf("the forge counted %d commit statuses and listed %d", total, len(out))
		}
	}
	return nil, fmt.Errorf("the limit of %d commit statuses read was reached, and whether more exist is not known", ciPage*maxCIPages)
}

// HubComment is a comment on a pull request's conversation as the hub reads
// it: its author, body and the forge's two times, as the forge wrote them.
type HubComment struct {
	Author    string `json:"author"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// The comment reads are made in pages, at most maxCommentPages of them:
// GitHub's and GitLab's page holds commentPage comments, Gitea's
// giteaCommentPage.
const (
	commentPage      = 100
	giteaCommentPage = 50
	maxCommentPages  = 10
)

// HubComments reads every comment of pull request n's conversation: GitHub's
// and Gitea's issue comments, GitLab's notes other than system notes. Every
// field is taken from its exact key; a comment without its author, body or
// either time is an error, and so is a list longer than the pages read,
// never a shorter list. The read ends only on an empty page: a forge may
// answer full pages shorter than the size asked for (Gitea's response limit
// set below it), so a short page is no end.
func (c *Client) HubComments(ctx context.Context, host string, k Kind, token, path string, n int64) ([]HubComment, error) {
	list := repoPath(k, path) + "/issues/" + strconv.FormatInt(n, 10) + "/comments"
	size, author := commentPage, []string{"user", "login"}
	switch k {
	case GitLab:
		list, author = pullPath(k, path, n)+"/notes?sort=asc&order_by=created_at", []string{"author", "username"}
	case Gitea:
		size = giteaCommentPage
	}
	sep := "?"
	if strings.Contains(list, "?") {
		sep = "&"
	}
	var out []HubComment
	for page := 1; page <= maxCommentPages; page++ {
		q := fmt.Sprintf("%s%sper_page=%d&page=%d", list, sep, size, page)
		if k == Gitea {
			q = fmt.Sprintf("%s%slimit=%d&page=%d", list, sep, size, page)
		}
		v, err := c.readJSON(ctx, host, k, token, q)
		if err != nil {
			return nil, err
		}
		batch, ok := v.([]any)
		if !ok {
			return nil, errField{"comments", "list"}
		}
		for _, raw := range batch {
			if k == GitLab {
				system, err := boolAt(raw, "system")
				if err != nil {
					return nil, err
				}
				if system {
					continue
				}
			}
			var cm HubComment
			if cm.Author, err = stringAt(raw, author...); err != nil || cm.Author == "" {
				return nil, errField{strings.Join(author, "."), "non-empty string"}
			}
			if cm.Body, err = stringAt(raw, "body"); err != nil {
				return nil, err
			}
			if cm.CreatedAt, err = stringAt(raw, "created_at"); err != nil || cm.CreatedAt == "" {
				return nil, errField{"created_at", "non-empty string"}
			}
			if cm.UpdatedAt, err = stringAt(raw, "updated_at"); err != nil || cm.UpdatedAt == "" {
				return nil, errField{"updated_at", "non-empty string"}
			}
			out = append(out, cm)
		}
		if len(batch) == 0 {
			if out == nil {
				out = []HubComment{}
			}
			return out, nil
		}
	}
	return nil, fmt.Errorf("the limit of %d comments read was reached, and whether more exist is not known", size*maxCommentPages)
}
