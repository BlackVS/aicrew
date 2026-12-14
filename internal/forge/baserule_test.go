package forge

import (
	"context"
	"errors"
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

// routes is a forge's answers by escaped path, or by path and query where
// a page is meant; any other path is 404.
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
		a, found := rs[r.URL.EscapedPath()+"?"+r.URL.RawQuery]
		if !found {
			a, found = rs[r.URL.EscapedPath()]
		}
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

// want asserts each answer on its own, and the overall status the test
// states.
func want(t *testing.T, r BaseRuleReport, rule, hub, status Value) {
	t.Helper()
	if r.Answers[0].Value != rule || r.Answers[1].Value != hub {
		t.Errorf("rule_change = %s, hub_decision = %s; want %s, %s\n%+v", r.Answers[0].Value, r.Answers[1].Value, rule, hub, r.Answers)
	}
	if r.Status != status {
		t.Errorf("status = %s, want %s", r.Status, status)
	}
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
			want(t, r, Present, Present, Present)
			if r.Status != Present || r.Branch != "main" {
				t.Fatalf("report = %+v", r)
			}
			if !strings.Contains(r.Answers[1].Text, "bound to the hub's application 999") {
				t.Errorf("text = %q", r.Answers[1].Text)
			}
		})
	}
}

// Every nearest cheat of a present rule is a finding, never present, and
// each answer is right on its own.
func TestBaseRuleGitHubCheats(t *testing.T) {
	rsRules := ghRoot + "/rules/branches/main"
	rsOne := ghRoot + "/rulesets/7"
	branch := ghRoot + "/branches/main"
	admin := ok(`{"default_branch":"main","permissions":{"admin":true}}`)
	cases := []struct {
		name      string
		rs        routes
		o         BaseRuleOptions
		q         int
		expect    string
		rule, hub Value
	}{
		{"ruleset: same name, no bound source", with(githubRuleset(), rsRules, ok(`[{"type":"required_status_checks","ruleset_id":7,"parameters":{"required_status_checks":[{"context":"hub-gate"}]}}]`)), ghOpts, 1, "names no bound source", Present, Finding},
		{"ruleset: same name, null source", with(githubRuleset(), rsRules, ok(`[{"type":"required_status_checks","ruleset_id":7,"parameters":{"required_status_checks":[{"context":"hub-gate","integration_id":null}]}}]`)), ghOpts, 1, "names no bound source", Present, Finding},
		{"ruleset: bound to another application", with(githubRuleset(), rsRules, ok(`[{"type":"required_status_checks","ruleset_id":7,"parameters":{"required_status_checks":[{"context":"hub-gate","integration_id":1234}]}}]`)), ghOpts, 1, "not the hub's application 999", Present, Finding},
		{"ruleset: bound to GitHub Actions", with(githubRuleset(), rsRules, ok(`[{"type":"required_status_checks","ruleset_id":7,"parameters":{"required_status_checks":[{"context":"hub-gate","integration_id":15368}]}}]`)), BaseRuleOptions{Check: "hub-gate", AppID: 15368}, 1, "GitHub Actions (application 15368)", Present, Finding},
		{"ruleset: another check only", with(githubRuleset(), rsRules, ok(`[{"type":"required_status_checks","ruleset_id":7,"parameters":{"required_status_checks":[{"context":"hub-gate-2","integration_id":999}]}}]`)), ghOpts, 1, "none requires the check", Present, Finding},
		{"ruleset: no rule covers the branch", with(githubRuleset(), rsRules, ok(`[]`)), ghOpts, 1, "none requires the check", Present, Finding},
		{"ruleset: evaluate mode", with(githubRuleset(), rsOne, ok(`{"enforcement":"evaluate","current_user_can_bypass":"never"}`)), ghOpts, 1, `"evaluate", not active`, Present, Finding},
		{"ruleset: disabled", with(githubRuleset(), rsOne, ok(`{"enforcement":"disabled","current_user_can_bypass":"never"}`)), ghOpts, 1, `"disabled", not active`, Present, Finding},
		{"ruleset: member may bypass", with(githubRuleset(), rsOne, ok(`{"enforcement":"active","current_user_can_bypass":"always"}`)), ghOpts, 1, "may bypass it (always)", Present, Finding},
		{"ruleset: member may bypass through a pull request", with(githubRuleset(), rsOne, ok(`{"enforcement":"active","current_user_can_bypass":"pull_requests_only"}`)), ghOpts, 1, "pull_requests_only", Present, Finding},
		{"ruleset: member exempt", with(githubRuleset(), rsOne, ok(`{"enforcement":"active","current_user_can_bypass":"exempt"}`)), ghOpts, 1, "exempt", Present, Finding},
		{"classic: same name, no bound source", with(githubClassic(), branch, ok(`{"protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"non_admins","checks":[{"context":"hub-gate","app_id":null}]}}}`)), ghOpts, 1, "names no bound source", Present, Finding},
		{"classic: bound to another application", with(githubClassic(), branch, ok(`{"protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"everyone","checks":[{"context":"hub-gate","app_id":5}]}}}`)), ghOpts, 1, "not the hub's application 999", Present, Finding},
		{"classic: checks off", with(githubClassic(), branch, ok(`{"protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"off","checks":[{"context":"hub-gate","app_id":999}]}}}`)), ghOpts, 1, "required checks are off", Present, Finding},
		{"classic: protection disabled", with(githubClassic(), branch, ok(`{"protected":true,"protection":{"enabled":false,"required_status_checks":{"enforcement_level":"non_admins","checks":[{"context":"hub-gate","app_id":999}]}}}`)), ghOpts, 1, "no classic protection is enabled", Present, Finding},
		{"classic: branch not protected", with(githubClassic(), branch, ok(`{"protected":false}`)), ghOpts, 1, "not protected", Present, Finding},
		{"the member holds the admin role", with(githubRuleset(), ghRoot, admin), ghOpts, 0, "can change the base branch's rule", Finding, Present},
		// The admin role against each source: classic non_admins lets it
		// merge past the check; everyone does not; a ruleset's bypass
		// answer covers it.
		{"classic non_admins, the member is admin", with(githubClassic(), ghRoot, admin), ghOpts, 1, "do not apply to the admin role, which the member's identity holds", Finding, Finding},
		{"classic everyone, the member is admin", with(with(githubClassic(), ghRoot, admin), branch, ok(`{"protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"everyone","checks":[{"context":"hub-gate","app_id":999}]}}}`)), ghOpts, 1, "bound to the hub's application 999", Finding, Present},
		{"ruleset bypass covers the admin", with(with(githubRuleset(), ghRoot, admin), rsOne, ok(`{"enforcement":"active","current_user_can_bypass":"always"}`)), ghOpts, 1, "may bypass it (always)", Finding, Finding},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := read(t, GitHub, tc.rs, tc.o)
			want(t, r, tc.rule, tc.hub, Finding)
			a := r.Answers[tc.q]
			if r.Status != Finding {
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
	// Each group's broken read leaves these answers.
	answers := map[string][3]Value{
		"permissions": {Unknown, Present, Unknown}, // the ruleset's bypass is read for the identity itself
		"actions app": {Present, Unknown, Unknown},
		"rules":       {Present, Unknown, Unknown},
		"ruleset":     {Present, Unknown, Unknown},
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
			{ghRoot + "/rules/branches/main", ok(`[{"ruleset_id":7}]`)},
			{ghRoot + "/rules/branches/main", ok(`[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"hub-gate","integration_id":999}]}}]`)}},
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
			want(t, r, answers[name][0], answers[name][1], answers[name][2])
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
			ok(`{"protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"non_admins","checks":"hub-gate"}}}`),
			ok(`{"protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"non_admins","checks":[{"app_id":999}]}}}`)},
	}
	for _, a := range classic["branch"] {
		rs := with(githubClassic(), ghRoot+"/branches/main", a)
		want(t, read(t, GitHub, rs, ghOpts), Present, Unknown, Unknown)
		// The same broken read beside a present ruleset leaves it present:
		// that ruleset alone keeps every head out.
		rs = with(githubRuleset(), ghRoot+"/branches/main", a)
		want(t, read(t, GitHub, rs, ghOpts), Present, Present, Present)
	}
	// Classic non_admins with the admin flag unreadable: that source cannot
	// hold, and there is no ruleset.
	want(t, read(t, GitHub, with(githubClassic(), ghRoot, ok(`{"default_branch":"main"}`)), ghOpts), Unknown, Unknown, Unknown)
}

// The rules that apply are read past the first page: a matching rule on the
// second is found, and a list longer than the pages read is unknown.
func TestBaseRuleGitHubRulePages(t *testing.T) {
	list := ghRoot + "/rules/branches/main"
	other := make([]string, rulePage)
	for i := range other {
		other[i] = `{"type":"deletion","ruleset_id":8}`
	}
	full := ok("[" + strings.Join(other, ",") + "]")
	rs := githubRuleset()
	match := rs[list]
	delete(rs, list)
	rs[list+"?per_page=100&page=1"] = full
	rs[list+"?per_page=100&page=2"] = match
	want(t, read(t, GitHub, rs, ghOpts), Present, Present, Present)

	r := read(t, GitHub, with(githubRuleset(), list, full), ghOpts) // every page full
	want(t, r, Present, Unknown, Unknown)
	if !strings.Contains(strings.Join(r.Answers[1].Rules, "\n"), "whether more apply is not known") {
		t.Errorf("rules = %q", r.Answers[1].Rules)
	}
}

func TestBaseRuleGitHubNeedsTheHubsCheck(t *testing.T) {
	for _, o := range []BaseRuleOptions{{Branch: "main"}, {Branch: "main", Check: "hub-gate"}, {Branch: "main", AppID: 999}} {
		r := read(t, GitHub, githubRuleset(), o)
		want(t, r, Present, Unknown, Unknown)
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
	want(t, r, Present, Present, Present)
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
	for _, rs := range []routes{{}, {ghRoot: ok(`{"permissions":{"admin":false}}`)}} {
		c, host := ruleForge(t, GitHub, rs)
		if _, err := c.ReadBaseRule(context.Background(), host, GitHub, "token", "team/app", BaseRuleOptions{Check: "hub-gate", AppID: 999}); err == nil {
			t.Fatalf("%v: an unreadable default branch was accepted", rs)
		}
	}
}

func gitea() routes {
	return routes{
		gtRoot:                    ok(`{"default_branch":"main","permissions":{"admin":false,"push":true,"pull":true}}`),
		gtRoot + "/branches/main": ok(`{"name":"main","protected":true,"user_can_push":false,"user_can_merge":false}`),
	}
}

func TestBaseRuleGitea(t *testing.T) {
	want(t, read(t, Gitea, gitea(), BaseRuleOptions{}), Present, Present, Present)
	branch := gtRoot + "/branches/main"
	admin := ok(`{"permissions":{"admin":true}}`)
	cases := map[string]struct {
		rs                routes
		rule, hub, status Value
	}{
		"not protected": {with(gitea(), branch, ok(`{"protected":false,"user_can_push":true,"user_can_merge":true}`)), Present, Finding, Finding},
		"member pushes": {with(gitea(), branch, ok(`{"protected":true,"user_can_push":true,"user_can_merge":false}`)), Present, Finding, Finding},
		"member merges": {with(gitea(), branch, ok(`{"protected":true,"user_can_push":false,"user_can_merge":true}`)), Present, Finding, Finding},
		// The forge computes both flags for the token's own identity, the
		// admin role included, so a second answer of present stays right.
		"member is admin":         {with(gitea(), gtRoot, admin), Finding, Present, Finding},
		"admin and branch broken": {with(with(gitea(), gtRoot, admin), branch, canned{}), Finding, Unknown, Finding},
		"branch refused":          {with(gitea(), branch, canned{http.StatusForbidden, `{}`}), Present, Unknown, Unknown},
		"branch not found":        {with(gitea(), branch, canned{}), Present, Unknown, Unknown},
		"push field missing":      {with(gitea(), branch, ok(`{"protected":true,"user_can_merge":false}`)), Present, Unknown, Unknown},
		"merge field missing":     {with(gitea(), branch, ok(`{"protected":true,"user_can_push":false}`)), Present, Unknown, Unknown},
		"merge of another type":   {with(gitea(), branch, ok(`{"protected":true,"user_can_push":false,"user_can_merge":"no"}`)), Present, Unknown, Unknown},
		"protected missing":       {with(gitea(), branch, ok(`{"user_can_push":false,"user_can_merge":false}`)), Present, Unknown, Unknown},
		"permissions missing":     {with(gitea(), gtRoot, ok(`{"default_branch":"main"}`)), Unknown, Present, Unknown},
		"repository refused":      {with(gitea(), gtRoot, canned{http.StatusUnauthorized, `{}`}), Unknown, Present, Unknown},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			want(t, read(t, Gitea, tc.rs, BaseRuleOptions{Branch: "main"}), tc.rule, tc.hub, tc.status)
		})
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
	want(t, read(t, GitLab, gitlab(), BaseRuleOptions{}), Present, Present, Present)
	branch, pb := glRoot+"/repository/branches/main", glRoot+"/protected_branches/main"
	maintainer := ok(`{"permissions":{"project_access":{"access_level":30},"group_access":{"access_level":40}}}`)
	group := `{"access_level":40,"user_id":null,"group_id":3}`
	named := `{"access_level":40,"user_id":9,"group_id":null}`
	cases := map[string]struct {
		rs                routes
		rule, hub, status Value
	}{
		"maintainer": {with(gitlab(), glRoot, maintainer), Finding, Finding, Finding},
		// A Maintainer where no role may merge: the second answer is right
		// on its own.
		"maintainer, no one merges": {with(with(gitlab(), glRoot, maintainer), pb, ok(`{"merge_access_levels":[{"access_level":0,"user_id":null,"group_id":null}]}`)), Finding, Present, Finding},
		"not protected":             {with(gitlab(), branch, ok(`{"protected":false}`)), Present, Finding, Finding},
		"member pushes":             {with(gitlab(), branch, ok(`{"protected":true,"can_push":true}`)), Present, Finding, Finding},
		"developers merge":          {with(gitlab(), pb, ok(`{"merge_access_levels":[{"access_level":30,"user_id":null,"group_id":null}]}`)), Present, Finding, Finding},
		"member named":              {with(gitlab(), pb, ok(`{"merge_access_levels":[`+named+`]}`)), Present, Finding, Finding},
		// A decisive grant wins over an entry left uncertain, in either
		// order.
		"group, then member named":     {with(gitlab(), pb, ok(`{"merge_access_levels":[`+group+`,`+named+`]}`)), Present, Finding, Finding},
		"member named, then group":     {with(gitlab(), pb, ok(`{"merge_access_levels":[`+named+`,`+group+`]}`)), Present, Finding, Finding},
		"malformed, then member named": {with(gitlab(), pb, ok(`{"merge_access_levels":[{"access_level":"40","user_id":null,"group_id":null},`+named+`]}`)), Present, Finding, Finding},
		"no role":                      {with(gitlab(), glRoot, ok(`{"permissions":{"project_access":null,"group_access":null}}`)), Unknown, Unknown, Unknown},
		"group role not sent":          {with(gitlab(), glRoot, ok(`{"permissions":{"project_access":{"access_level":30}}}`)), Unknown, Unknown, Unknown},
		"project role not sent":        {with(gitlab(), glRoot, ok(`{"permissions":{"group_access":null}}`)), Unknown, Unknown, Unknown},
		"role of another type":         {with(gitlab(), glRoot, ok(`{"permissions":{"project_access":{"access_level":"30"},"group_access":null}}`)), Unknown, Unknown, Unknown},
		"branch refused":               {with(gitlab(), branch, canned{http.StatusForbidden, `{}`}), Present, Unknown, Unknown},
		"can_push missing":             {with(gitlab(), branch, ok(`{"protected":true}`)), Present, Unknown, Unknown},
		"protected rule refused":       {with(gitlab(), pb, canned{http.StatusForbidden, `{"message":"403 Forbidden"}`}), Present, Unknown, Unknown},
		"protected rule missing":       {with(gitlab(), pb, canned{}), Present, Unknown, Unknown},
		"merge levels missing":         {with(gitlab(), pb, ok(`{"name":"main"}`)), Present, Unknown, Unknown},
		"merge levels empty":           {with(gitlab(), pb, ok(`{"name":"main","merge_access_levels":[]}`)), Present, Unknown, Unknown},
		"a group may merge":            {with(gitlab(), pb, ok(`{"merge_access_levels":[`+group+`]}`)), Present, Unknown, Unknown},
		"level of another type":        {with(gitlab(), pb, ok(`{"merge_access_levels":[{"access_level":"40","user_id":null,"group_id":null}]}`)), Present, Unknown, Unknown},
		"protected missing":            {with(gitlab(), branch, ok(`{"can_push":false}`)), Present, Unknown, Unknown},
		"permissions missing":          {with(gitlab(), glRoot, ok(`{"default_branch":"main"}`)), Unknown, Unknown, Unknown},
		"role level missing":           {with(gitlab(), glRoot, ok(`{"permissions":{"project_access":{},"group_access":null}}`)), Unknown, Unknown, Unknown},
		"user id missing":              {with(gitlab(), "/api/v4/user", ok(`{"username":"member"}`)), Present, Unknown, Unknown},
		"entry not an object":          {with(gitlab(), pb, ok(`{"merge_access_levels":[5]}`)), Present, Unknown, Unknown},
		"role entry level missing":     {with(gitlab(), pb, ok(`{"merge_access_levels":[{"user_id":null,"group_id":null}]}`)), Present, Unknown, Unknown},
		"user id of another type":      {with(gitlab(), pb, ok(`{"merge_access_levels":[{"access_level":40,"user_id":"9","group_id":null}]}`)), Present, Unknown, Unknown},
		// A grant that omits user_id or group_id names no recipient this
		// reader can trust: unknown, and a later decisive grant still wins.
		"user_id omitted":                {with(gitlab(), pb, ok(`{"merge_access_levels":[{"access_level":40,"group_id":null}]}`)), Present, Unknown, Unknown},
		"group_id omitted":               {with(gitlab(), pb, ok(`{"merge_access_levels":[{"access_level":40,"user_id":null}]}`)), Present, Unknown, Unknown},
		"user_id omitted, then named":    {with(gitlab(), pb, ok(`{"merge_access_levels":[{"access_level":40,"group_id":null},`+named+`]}`)), Present, Finding, Finding},
		"group_id omitted, member named": {with(gitlab(), pb, ok(`{"merge_access_levels":[{"access_level":40,"user_id":9}]}`)), Present, Finding, Finding},
		"user unreadable":                {with(gitlab(), "/api/v4/user", canned{}), Present, Unknown, Unknown},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			want(t, read(t, GitLab, tc.rs, BaseRuleOptions{Branch: "main"}), tc.rule, tc.hub, tc.status)
		})
	}
	r := read(t, GitLab, cases["maintainer"].rs, BaseRuleOptions{Branch: "main"})
	if !strings.Contains(r.Answers[0].Text, "can change the base branch's rule") {
		t.Errorf("maintainer: %+v", r.Answers[0])
	}
}

// Without --branch the rule is read on the default branch, which is taken
// from its exact key only (aicrew task 01a27382-0d6b).
func TestReadBaseRuleDefaultBranchKey(t *testing.T) {
	for _, body := range []string{`{"Default_Branch":"main"}`, `{"default_branch":""}`, `{"default_branch":5}`, `{}`} {
		c, host := ruleForge(t, GitHub, routes{ghRoot: ok(body)})
		_, err := c.ReadBaseRule(context.Background(), host, GitHub, "tok", "team/app", BaseRuleOptions{})
		if !errors.Is(err, ErrNoDefaultBranch) {
			t.Fatalf("%s: %v", body, err)
		}
	}
}
