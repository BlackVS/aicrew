package forge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// canned is one canned forge answer.
type canned struct {
	code int
	body string
}

// routes is a forge's answers by escaped path; any other path is 404.
type routes map[string]canned

func ok(body string) canned { return canned{http.StatusOK, body} }

// ruleForge serves rs under k's API root and returns a client and host.
func ruleForge(t *testing.T, k Kind, rs routes) (*Client, string) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("a %s request to %s: the base rule only reads", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		a, found := rs[r.URL.EscapedPath()]
		if !found {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		w.WriteHeader(a.code)
		w.Write([]byte(a.body))
	}))
	t.Cleanup(srv.Close)
	return &Client{HTTP: srv.Client()}, strings.TrimPrefix(srv.URL, "https://")
}

const (
	ghRoot = "/api/v3/repos/team/app"
	gtRoot = "/api/v1/repos/team/app"
	glRoot = "/api/v4/projects/team%2Fapp"
)

var ghOpts = BaseRuleOptions{Branch: "main", Check: "hub-gate", AppID: 999}

// githubRuleset is a GitHub repository whose main branch is held by one
// active ruleset requiring hub-gate from application 999, which the token's
// identity may never bypass; it has no classic protection.
func githubRuleset() routes {
	return routes{
		ghRoot:                        ok(`{"default_branch":"main","permissions":{"admin":false,"push":true,"pull":true}}`),
		"/api/v3/apps/github-actions": ok(`{"id":15368,"slug":"github-actions"}`),
		ghRoot + "/branches/main": ok(`{"name":"main","protected":true,"protection":{"enabled":false,` +
			`"required_status_checks":{"enforcement_level":"off","contexts":[],"checks":[]}}}`),
		ghRoot + "/rules/branches/main": ok(`[{"type":"deletion","ruleset_id":7},{"type":"required_status_checks","ruleset_id":7,` +
			`"parameters":{"required_status_checks":[{"context":"go-test","integration_id":15368},{"context":"hub-gate","integration_id":999}]}}]`),
		ghRoot + "/rulesets/7": ok(`{"id":7,"enforcement":"active","current_user_can_bypass":"never"}`),
	}
}

// githubClassic is the same held by classic branch protection alone.
func githubClassic() routes {
	rs := githubRuleset()
	rs[ghRoot+"/branches/main"] = ok(`{"name":"main","protected":true,"protection":{"enabled":true,` +
		`"required_status_checks":{"enforcement_level":"non_admins","contexts":["hub-gate"],"checks":[{"context":"hub-gate","app_id":999}]}}}`)
	rs[ghRoot+"/rules/branches/main"] = ok(`[]`)
	delete(rs, ghRoot+"/rulesets/7")
	return rs
}

func read(t *testing.T, k Kind, rs routes, o BaseRuleOptions) BaseRuleReport {
	t.Helper()
	c, host := ruleForge(t, k, rs)
	r, err := c.ReadBaseRule(context.Background(), host, k, "token", "team/app", o)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Answers) != 2 || r.Answers[0].Question != QuestionRuleChange || r.Answers[1].Question != QuestionHubDecision {
		t.Fatalf("answers = %+v", r.Answers)
	}
	return r
}

func with(base routes, path string, a canned) routes {
	rs := routes{}
	for k, v := range base {
		rs[k] = v
	}
	if a.code == 0 {
		delete(rs, path)
	} else {
		rs[path] = a
	}
	return rs
}

func TestBaseRuleGitHubPresent(t *testing.T) {
	for name, rs := range map[string]routes{"ruleset": githubRuleset(), "classic": githubClassic()} {
		t.Run(name, func(t *testing.T) {
			r := read(t, GitHub, rs, BaseRuleOptions{Check: "hub-gate", AppID: 999})
			if r.Status != Present || r.Branch != "main" {
				t.Fatalf("report = %+v", r)
			}
			if !strings.Contains(r.Answers[1].Text, "bound to the hub's application 999") {
				t.Errorf("text = %q", r.Answers[1].Text)
			}
		})
	}
}

// Every nearest cheat of a present rule is a finding, never present.
func TestBaseRuleGitHubCheats(t *testing.T) {
	rsRules := ghRoot + "/rules/branches/main"
	rsOne := ghRoot + "/rulesets/7"
	branch := ghRoot + "/branches/main"
	cases := []struct {
		name   string
		rs     routes
		o      BaseRuleOptions
		q      int
		expect string
	}{
		{"ruleset: same name, no bound source", with(githubRuleset(), rsRules, ok(`[{"type":"required_status_checks","ruleset_id":7,"parameters":{"required_status_checks":[{"context":"hub-gate"}]}}]`)), ghOpts, 1, "has no bound source"},
		{"ruleset: same name, null source", with(githubRuleset(), rsRules, ok(`[{"type":"required_status_checks","ruleset_id":7,"parameters":{"required_status_checks":[{"context":"hub-gate","integration_id":null}]}}]`)), ghOpts, 1, "has no bound source"},
		{"ruleset: bound to another application", with(githubRuleset(), rsRules, ok(`[{"type":"required_status_checks","ruleset_id":7,"parameters":{"required_status_checks":[{"context":"hub-gate","integration_id":1234}]}}]`)), ghOpts, 1, "not the hub's application 999"},
		{"ruleset: bound to GitHub Actions", with(githubRuleset(), rsRules, ok(`[{"type":"required_status_checks","ruleset_id":7,"parameters":{"required_status_checks":[{"context":"hub-gate","integration_id":15368}]}}]`)), BaseRuleOptions{Check: "hub-gate", AppID: 15368}, 1, "GitHub Actions (application 15368)"},
		{"ruleset: another check only", with(githubRuleset(), rsRules, ok(`[{"type":"required_status_checks","ruleset_id":7,"parameters":{"required_status_checks":[{"context":"hub-gate-2","integration_id":999}]}}]`)), ghOpts, 1, "none requires the check"},
		{"ruleset: no rule covers the branch", with(githubRuleset(), rsRules, ok(`[]`)), ghOpts, 1, "none requires the check"},
		{"ruleset: evaluate mode", with(githubRuleset(), rsOne, ok(`{"enforcement":"evaluate","current_user_can_bypass":"never"}`)), ghOpts, 1, `"evaluate", not active`},
		{"ruleset: disabled", with(githubRuleset(), rsOne, ok(`{"enforcement":"disabled","current_user_can_bypass":"never"}`)), ghOpts, 1, `"disabled", not active`},
		{"ruleset: member may bypass", with(githubRuleset(), rsOne, ok(`{"enforcement":"active","current_user_can_bypass":"always"}`)), ghOpts, 1, "may bypass it (always)"},
		{"ruleset: member may bypass through a pull request", with(githubRuleset(), rsOne, ok(`{"enforcement":"active","current_user_can_bypass":"pull_requests_only"}`)), ghOpts, 1, "pull_requests_only"},
		{"ruleset: member exempt", with(githubRuleset(), rsOne, ok(`{"enforcement":"active","current_user_can_bypass":"exempt"}`)), ghOpts, 1, "exempt"},
		{"classic: same name, no bound source", with(githubClassic(), branch, ok(`{"protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"non_admins","checks":[{"context":"hub-gate","app_id":null}]}}}`)), ghOpts, 1, "has no bound source"},
		{"classic: bound to another application", with(githubClassic(), branch, ok(`{"protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"everyone","checks":[{"context":"hub-gate","app_id":5}]}}}`)), ghOpts, 1, "not the hub's application 999"},
		{"classic: checks off", with(githubClassic(), branch, ok(`{"protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"off","checks":[{"context":"hub-gate","app_id":999}]}}}`)), ghOpts, 1, "required checks are off"},
		{"classic: protection disabled", with(githubClassic(), branch, ok(`{"protected":true,"protection":{"enabled":false,"required_status_checks":{"enforcement_level":"non_admins","checks":[{"context":"hub-gate","app_id":999}]}}}`)), ghOpts, 1, "no classic protection is enabled"},
		{"classic: branch not protected", with(githubClassic(), branch, ok(`{"protected":false}`)), ghOpts, 1, "not protected"},
		{"the member holds the admin role", with(githubRuleset(), ghRoot, ok(`{"default_branch":"main","permissions":{"admin":true}}`)), ghOpts, 0, "can change the base branch's rule"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := read(t, GitHub, tc.rs, tc.o)
			a := r.Answers[tc.q]
			if a.Value != Finding || r.Status != Finding {
				t.Fatalf("answer = %+v, status %s", a, r.Status)
			}
			if !strings.Contains(a.Text+strings.Join(a.Rules, "\n"), tc.expect) {
				t.Errorf("canned = %+v, want %q", a, tc.expect)
			}
		})
	}
}

// Each read a present canned rests on, refused, not found, without its
// field or with a field of another type, is unknown, never present.
func TestBaseRuleGitHubUnreadable(t *testing.T) {
	refused := canned{http.StatusForbidden, `{"message":"Resource not accessible"}`}
	gone := canned{} // the route is removed: 404
	type brk struct {
		path string
		a    canned
	}
	reads := map[string][]brk{
		"permissions": {{ghRoot, refused}, {ghRoot, ok(`{"default_branch":"main"}`)}, {ghRoot, ok(`{"default_branch":"main","permissions":{"admin":"false"}}`)}},
		"actions app": {{"/api/v3/apps/github-actions", refused}, {"/api/v3/apps/github-actions", gone},
			{"/api/v3/apps/github-actions", ok(`{"slug":"github-actions"}`)}, {"/api/v3/apps/github-actions", ok(`{"id":"15368"}`)}},
		"rules": {{ghRoot + "/rules/branches/main", refused}, {ghRoot + "/rules/branches/main", gone},
			{ghRoot + "/rules/branches/main", ok(`{"rules":[]}`)},
			{ghRoot + "/rules/branches/main", ok(`[{"type":"required_status_checks","ruleset_id":7}]`)},
			{ghRoot + "/rules/branches/main", ok(`[{"type":"required_status_checks","ruleset_id":"7","parameters":{"required_status_checks":[{"context":"hub-gate","integration_id":999}]}}]`)},
			{ghRoot + "/rules/branches/main", ok(`[{"type":"required_status_checks","ruleset_id":7,"parameters":{"required_status_checks":[{"context":"hub-gate","integration_id":"999"}]}}]`)},
			{ghRoot + "/rules/branches/main", ok(`[{"type":"required_status_checks","ruleset_id":7,"parameters":{"required_status_checks":[{"name":"hub-gate","integration_id":999}]}}]`)},
			{ghRoot + "/rules/branches/main", ok(`[{"ruleset_id":7}]`)}},
		"ruleset": {{ghRoot + "/rulesets/7", refused}, {ghRoot + "/rulesets/7", gone},
			{ghRoot + "/rulesets/7", ok(`{"enforcement":"active"}`)},
			{ghRoot + "/rulesets/7", ok(`{"enforcement":"active","current_user_can_bypass":false}`)},
			{ghRoot + "/rulesets/7", ok(`{"enforcement":"active","current_user_can_bypass":"sometimes"}`)},
			{ghRoot + "/rulesets/7", ok(`{"current_user_can_bypass":"never"}`)},
			{ghRoot + "/rulesets/7", ok(`{"enforcement":true,"current_user_can_bypass":"never"}`)}},
	}
	for name, breaks := range reads {
		for i, b := range breaks {
			r := read(t, GitHub, with(githubRuleset(), b.path, b.a), ghOpts)
			if r.Status == Present {
				t.Errorf("%s %d: status present after %s answered %+v", name, i, b.path, b.a)
			}
			for _, a := range r.Answers {
				if a.Value == Unknown && !strings.Contains(a.Text, "(not counted as present)") {
					t.Errorf("%s %d: unknown text %q", name, i, a.Text)
				}
			}
		}
	}
	classic := map[string][]canned{
		"branch": {refused, gone, ok(`{"protection":{}}`), ok(`{"protected":"true"}`),
			ok(`{"protected":true}`), ok(`{"protected":true,"protection":{"enabled":true}}`),
			ok(`{"protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"non_admins"}}}`),
			ok(`{"protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"partly","checks":[]}}}`),
			ok(`{"protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"non_admins","checks":[{"context":"hub-gate"}]}}}`),
			ok(`{"protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"non_admins","checks":[{"context":"hub-gate","app_id":"999"}]}}}`),
			ok(`{"protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"non_admins","checks":"hub-gate"}}}`)},
	}
	for i, a := range classic["branch"] {
		rs := with(githubClassic(), ghRoot+"/branches/main", a)
		if r := read(t, GitHub, rs, ghOpts); r.Status == Present {
			t.Errorf("classic %d: status present after the branch answered %+v", i, a)
		}
		// The same broken read beside a present ruleset leaves it present:
		// that ruleset alone keeps every head out.
		rs = with(githubRuleset(), ghRoot+"/branches/main", a)
		if r := read(t, GitHub, rs, ghOpts); r.Answers[1].Value != Present {
			t.Errorf("classic %d beside a ruleset: %+v", i, r.Answers[1])
		}
	}
}

func TestBaseRuleGitHubNeedsTheHubsCheck(t *testing.T) {
	for _, o := range []BaseRuleOptions{{Branch: "main"}, {Branch: "main", Check: "hub-gate"}, {Branch: "main", AppID: 999}} {
		r := read(t, GitHub, githubRuleset(), o)
		if r.Answers[1].Value != Unknown || r.Status != Unknown {
			t.Errorf("%+v: %+v", o, r)
		}
	}
}

// Both sources are read and named, and one present source is enough.
func TestBaseRuleGitHubTwoSources(t *testing.T) {
	rs := githubRuleset()
	rs[ghRoot+"/branches/main"] = githubClassic()[ghRoot+"/branches/main"]
	rs[ghRoot+"/rulesets/7"] = ok(`{"enforcement":"active","current_user_can_bypass":"always"}`)
	r := read(t, GitHub, rs, ghOpts)
	a := r.Answers[1]
	if a.Value != Present || !strings.HasPrefix(a.Text, "GitHub: branch protection of main") {
		t.Fatalf("canned = %+v", a)
	}
	if len(a.Rules) != 2 || !strings.Contains(a.Rules[1], "ruleset 7 on main: the member's identity may bypass it") {
		t.Errorf("rules = %q", a.Rules)
	}
}

func TestBaseRuleDefaultBranch(t *testing.T) {
	rs := githubRuleset()
	rs[ghRoot] = ok(`{"default_branch":"trunk","permissions":{"admin":false}}`)
	rs[ghRoot+"/branches/trunk"] = rs[ghRoot+"/branches/main"]
	rs[ghRoot+"/rules/branches/trunk"] = rs[ghRoot+"/rules/branches/main"]
	r := read(t, GitHub, rs, BaseRuleOptions{Check: "hub-gate", AppID: 999})
	if r.Branch != "trunk" || r.Status != Present {
		t.Fatalf("report = %+v", r)
	}
	c, host := ruleForge(t, GitHub, routes{})
	if _, err := c.ReadBaseRule(context.Background(), host, GitHub, "token", "team/app", BaseRuleOptions{Check: "hub-gate", AppID: 999}); err == nil {
		t.Fatal("an unreadable default branch was accepted")
	}
}

func gitea() routes {
	return routes{
		gtRoot:                    ok(`{"default_branch":"main","permissions":{"admin":false,"push":true,"pull":true}}`),
		gtRoot + "/branches/main": ok(`{"name":"main","protected":true,"user_can_push":false,"user_can_merge":false}`),
	}
}

func TestBaseRuleGitea(t *testing.T) {
	if r := read(t, Gitea, gitea(), BaseRuleOptions{}); r.Status != Present {
		t.Fatalf("report = %+v", r)
	}
	branch := gtRoot + "/branches/main"
	findings := map[string]routes{
		"not protected":   with(gitea(), branch, ok(`{"protected":false,"user_can_push":true,"user_can_merge":true}`)),
		"member pushes":   with(gitea(), branch, ok(`{"protected":true,"user_can_push":true,"user_can_merge":false}`)),
		"member merges":   with(gitea(), branch, ok(`{"protected":true,"user_can_push":false,"user_can_merge":true}`)),
		"member is admin": with(gitea(), gtRoot, ok(`{"permissions":{"admin":true}}`)),
	}
	for name, rs := range findings {
		if r := read(t, Gitea, rs, BaseRuleOptions{Branch: "main"}); r.Status != Finding {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if r := read(t, Gitea, findings["member is admin"], BaseRuleOptions{Branch: "main"}); r.Answers[0].Value != Finding ||
		r.Answers[1].Value != Present {
		t.Errorf("member is admin: %+v", r.Answers)
	}
	unreadable := map[string]routes{
		"branch refused":        with(gitea(), branch, canned{http.StatusForbidden, `{}`}),
		"branch not found":      with(gitea(), branch, canned{}),
		"push field missing":    with(gitea(), branch, ok(`{"protected":true,"user_can_merge":false}`)),
		"merge field missing":   with(gitea(), branch, ok(`{"protected":true,"user_can_push":false}`)),
		"merge of another type": with(gitea(), branch, ok(`{"protected":true,"user_can_push":false,"user_can_merge":"no"}`)),
		"permissions missing":   with(gitea(), gtRoot, ok(`{"default_branch":"main"}`)),
		"repository refused":    with(gitea(), gtRoot, canned{http.StatusUnauthorized, `{}`}),
	}
	for name, rs := range unreadable {
		if r := read(t, Gitea, rs, BaseRuleOptions{Branch: "main"}); r.Status != Unknown {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func gitlab() routes {
	return routes{
		glRoot:                               ok(`{"default_branch":"main","permissions":{"project_access":{"access_level":30},"group_access":null}}`),
		glRoot + "/repository/branches/main": ok(`{"name":"main","protected":true,"can_push":false,"developers_can_merge":false}`),
		glRoot + "/protected_branches/main": ok(`{"name":"main","merge_access_levels":[{"access_level":40,"user_id":null,"group_id":null},` +
			`{"access_level":40,"user_id":5,"group_id":null}]}`),
		"/api/v4/user": ok(`{"id":9,"username":"member"}`),
	}
}

func TestBaseRuleGitLab(t *testing.T) {
	if r := read(t, GitLab, gitlab(), BaseRuleOptions{}); r.Status != Present {
		t.Fatalf("report = %+v", r)
	}
	branch, pb := glRoot+"/repository/branches/main", glRoot+"/protected_branches/main"
	findings := map[string]routes{
		"maintainer":       with(gitlab(), glRoot, ok(`{"permissions":{"project_access":{"access_level":30},"group_access":{"access_level":40}}}`)),
		"not protected":    with(gitlab(), branch, ok(`{"protected":false}`)),
		"member pushes":    with(gitlab(), branch, ok(`{"protected":true,"can_push":true}`)),
		"developers merge": with(gitlab(), pb, ok(`{"merge_access_levels":[{"access_level":30,"user_id":null,"group_id":null}]}`)),
		"member named":     with(gitlab(), pb, ok(`{"merge_access_levels":[{"access_level":40,"user_id":9,"group_id":null}]}`)),
	}
	for name, rs := range findings {
		if r := read(t, GitLab, rs, BaseRuleOptions{Branch: "main"}); r.Status != Finding {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if r := read(t, GitLab, findings["maintainer"], BaseRuleOptions{Branch: "main"}); r.Answers[0].Value != Finding ||
		!strings.Contains(r.Answers[0].Text, "can change the base branch's rule") {
		t.Errorf("maintainer: %+v", r.Answers[0])
	}
	unreadable := map[string]routes{
		"no role":                with(gitlab(), glRoot, ok(`{"permissions":{"project_access":null,"group_access":null}}`)),
		"role of another type":   with(gitlab(), glRoot, ok(`{"permissions":{"project_access":{"access_level":"30"}}}`)),
		"branch refused":         with(gitlab(), branch, canned{http.StatusForbidden, `{}`}),
		"can_push missing":       with(gitlab(), branch, ok(`{"protected":true}`)),
		"protected rule refused": with(gitlab(), pb, canned{http.StatusForbidden, `{"message":"403 Forbidden"}`}),
		"protected rule missing": with(gitlab(), pb, canned{}),
		"merge levels missing":   with(gitlab(), pb, ok(`{"name":"main"}`)),
		"a group may merge":      with(gitlab(), pb, ok(`{"merge_access_levels":[{"access_level":40,"user_id":null,"group_id":3}]}`)),
		"level of another type":  with(gitlab(), pb, ok(`{"merge_access_levels":[{"access_level":"40","user_id":null,"group_id":null}]}`)),
		"user unreadable":        with(gitlab(), "/api/v4/user", canned{}),
	}
	for name, rs := range unreadable {
		if r := read(t, GitLab, rs, BaseRuleOptions{Branch: "main"}); r.Status != Unknown {
			t.Errorf("%s: %+v", name, r)
		}
	}
}
