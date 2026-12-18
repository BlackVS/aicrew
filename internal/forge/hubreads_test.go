package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// The head repository comes from the exact keys of each dialect's answer.
func TestHeadRepository(t *testing.T) {
	gh := `{"number":7,"html_url":"u","state":"open","head":{"ref":"f","sha":"s","repo":%s},"base":{"ref":"main"}}`
	gl := `{"iid":7,"web_url":"u","state":"opened","source_project_id":%s,"target_project_id":11}`
	for _, c := range []struct {
		kind Kind
		root string
		body string
		want string
	}{
		{GitHub, ghRoot + "/pulls/7", fmt.Sprintf(gh, `{"full_name":"team/app"}`), "team/app"},
		{GitHub, ghRoot + "/pulls/7", fmt.Sprintf(gh, `{"Full_Name":"team/app"}`), ""},
		{GitHub, ghRoot + "/pulls/7", fmt.Sprintf(gh, `null`), ""},
		{Gitea, gtRoot + "/pulls/7", fmt.Sprintf(gh, `{"full_name":"mallory/app"}`), "mallory/app"},
		{GitLab, "/api/v4/projects/team%2Fapp/merge_requests/7", fmt.Sprintf(gl, "11"), "team/app"},
		{GitLab, "/api/v4/projects/team%2Fapp/merge_requests/7", fmt.Sprintf(gl, "12"), "project 12"},
		{GitLab, "/api/v4/projects/team%2Fapp/merge_requests/7", fmt.Sprintf(gl, `"11"`), ""},
	} {
		c2, host := ruleForge(t, c.kind, routes{c.root: ok(c.body)})
		p, err := c2.GetPull(context.Background(), host, c.kind, "tok", "team/app", 7)
		if err != nil || p.HeadRepository != c.want {
			t.Fatalf("%s %s: %q %v", c.kind, c.body, p.HeadRepository, err)
		}
	}
}

// The current user is GitHub's and Gitea's login, GitLab's username, from
// the exact key; anything else is an error.
func TestCurrentUser(t *testing.T) {
	for _, c := range []struct {
		kind Kind
		root string
		body string
		want string
	}{
		{GitHub, "/api/v3/user", `{"login":"crew-hub"}`, "crew-hub"},
		{Gitea, "/api/v1/user", `{"login":"crew-hub"}`, "crew-hub"},
		{GitLab, "/api/v4/user", `{"username":"crew-hub","login":"other"}`, "crew-hub"},
		{GitHub, "/api/v3/user", `{"Login":"crew-hub"}`, ""},
		{GitLab, "/api/v4/user", `{"login":"crew-hub"}`, ""},
		{GitHub, "/api/v3/user", `{"login":""}`, ""},
	} {
		cl, host := ruleForge(t, c.kind, routes{c.root: ok(c.body)})
		got, err := cl.CurrentUser(context.Background(), host, c.kind, "tok")
		if got != c.want || (c.want == "") != (err != nil) {
			t.Fatalf("%s %s: %q %v", c.kind, c.body, got, err)
		}
	}
}

// Check runs are read on every page, each with its application, and a list
// that does not end, that is shorter than its count or that names another
// commit is an error, never a shorter list.
func TestCheckRunsAt(t *testing.T) {
	sha := strings.Repeat("a", 40)
	page := func(total, n int, head string) string {
		var runs []string
		for i := 0; i < n; i++ {
			runs = append(runs, fmt.Sprintf(`{"name":"r%d","status":"completed","conclusion":"success","head_sha":%q,"app":{"id":5},"id":%d}`, i, head, i+1))
		}
		return fmt.Sprintf(`{"total_count":%d,"check_runs":[%s]}`, total, strings.Join(runs, ","))
	}
	list := ghRoot + "/commits/" + sha + "/check-runs"
	q := func(p int) string { return fmt.Sprintf("%s?per_page=100&page=%d", list, p) }

	c, host := ruleForge(t, GitHub, routes{q(1): ok(page(150, 100, sha)), q(2): ok(page(150, 50, sha))})
	runs, err := c.CheckRunsAt(context.Background(), host, "tok", "team/app", sha)
	if err != nil || len(runs) != 150 || runs[0].AppID != 5 || runs[0].Conclusion != "success" {
		t.Fatalf("two pages: %d %v", len(runs), err)
	}
	c, host = ruleForge(t, GitHub, routes{q(1): ok(page(3, 2, sha))})
	if _, err := c.CheckRunsAt(context.Background(), host, "tok", "team/app", sha); err == nil {
		t.Fatal("a list shorter than its count was taken")
	}
	c, host = ruleForge(t, GitHub, routes{q(1): ok(page(1, 1, strings.Repeat("b", 40)))})
	if _, err := c.CheckRunsAt(context.Background(), host, "tok", "team/app", sha); !errors.Is(err, ErrOtherHead) {
		t.Fatalf("another head: %v", err)
	}
	pages := routes{}
	for p := 1; p <= 10; p++ {
		pages[q(p)] = ok(page(5000, 100, sha))
	}
	c, host = ruleForge(t, GitHub, pages)
	if _, err := c.CheckRunsAt(context.Background(), host, "tok", "team/app", sha); err == nil {
		t.Fatal("a list past the pages read was taken")
	}
	c, host = ruleForge(t, GitHub, routes{q(1): ok(`{"total_count":1,"check_runs":[{"name":"r","status":"completed","head_sha":"` +
		sha + `","app":{"id":"5"},"id":1}]}`)})
	if _, err := c.CheckRunsAt(context.Background(), host, "tok", "team/app", sha); err == nil {
		t.Fatal("an application ID that is not a number was taken")
	}
}

// Commit statuses come from the combined status, which must name the commit.
func TestStatusesAt(t *testing.T) {
	sha := strings.Repeat("a", 40)
	root := ghRoot + "/commits/" + sha + "/status?per_page=100&page=1"
	c, host := ruleForge(t, GitHub, routes{root: ok(`{"sha":"` + sha + `","total_count":1,"statuses":[{"context":"ci","state":"failure"}]}`)})
	got, err := c.StatusesAt(context.Background(), host, "tok", "team/app", sha)
	if err != nil || len(got) != 1 || got[0] != (CommitStatus{Context: "ci", State: "failure"}) {
		t.Fatalf("%+v %v", got, err)
	}
	c, host = ruleForge(t, GitHub, routes{root: ok(`{"sha":"` + strings.Repeat("b", 40) + `","total_count":0,"statuses":[]}`)})
	if _, err := c.StatusesAt(context.Background(), host, "tok", "team/app", sha); !errors.Is(err, ErrOtherHead) {
		t.Fatalf("another head: %v", err)
	}
}

// The hub's rule reader collects every required check with its binding, and
// a source it could not read leaves the list incomplete.
func TestReadHubRuleRequired(t *testing.T) {
	branch := ghRoot + "/branches/main"
	rules := ghRoot + "/rules/branches/main?per_page=100&page=1"
	cl := `{"protected":true,"protection":{"enabled":true,"required_status_checks":{"enforcement_level":"everyone",` +
		`"checks":[{"context":"hub-gate","app_id":77},{"context":"build","app_id":-1},{"context":"lint","app_id":null}]}}}`
	c, host := ruleForge(t, GitHub, routes{branch: ok(cl), rules: ok(`[{"type":"required_status_checks","ruleset_id":3,` +
		`"parameters":{"required_status_checks":[{"context":"test","integration_id":15368}]}}]`),
		ghRoot + "/rulesets/3": ok(`{"enforcement":"active","bypass_actors":[]}`)})
	r := c.ReadHubRule(context.Background(), host, "tok", "team/app", "main", "hub-gate", 77)
	want := []RequiredCheck{{Name: "hub-gate", AppID: 77, Bound: true, Source: `the branch protection of "main"`},
		{Name: "build", AppID: -1, Source: `the branch protection of "main"`},
		{Name: "lint", Source: `the branch protection of "main"`},
		{Name: "test", AppID: 15368, Bound: true, Source: `ruleset 3 on "main"`}}
	if r.Value != Present || !r.Complete || fmt.Sprint(r.Required) != fmt.Sprint(want) {
		t.Fatalf("%+v", r)
	}
	c, host = ruleForge(t, GitHub, routes{branch: ok(cl), rules: canned{500, `{}`}})
	if r := c.ReadHubRule(context.Background(), host, "tok", "team/app", "main", "hub-gate", 77); r.Complete || r.Value != Present {
		t.Fatalf("unreadable rulesets: %+v", r)
	}
}

// A forge-given string is repeated back quoted, escaped and cut.
func TestShown(t *testing.T) {
	for in, want := range map[string]string{
		"main":                          `"main"`,
		"a\nb\r\x1b[31m":                `"a\nb\r\x1b[31m"`,
		strings.Repeat("é", MaxShown):   `"` + strings.Repeat("é", MaxShown) + `"`,
		strings.Repeat("é", MaxShown+1): `"` + strings.Repeat("é", MaxShown) + `" (cut)`,
		"":                              `""`,
	} {
		if got := Shown(in); got != want {
			t.Errorf("Shown(%q) = %s, want %s", in, got, want)
		}
	}
}

// The count of a CI list is the first page's: a later page with another
// count is an error, so a list never ends early or late (the return of
// 2026-12-14, item 3).
func TestCIListCountIsPageOnes(t *testing.T) {
	sha := strings.Repeat("a", 40)
	runs := func(total, n int) string {
		var rs []string
		for i := 0; i < n; i++ {
			rs = append(rs, fmt.Sprintf(`{"name":"r%d","status":"completed","conclusion":"success","head_sha":%q,"app":{"id":5},"id":%d}`, i, sha, i+1))
		}
		return fmt.Sprintf(`{"total_count":%d,"check_runs":[%s]}`, total, strings.Join(rs, ","))
	}
	statuses := func(total, n int) string {
		var rs []string
		for i := 0; i < n; i++ {
			rs = append(rs, fmt.Sprintf(`{"context":"c%d","state":"success"}`, i))
		}
		return fmt.Sprintf(`{"sha":%q,"total_count":%d,"statuses":[%s]}`, sha, total, strings.Join(rs, ","))
	}
	// first is page 1's count: 101, or 200 when page 2 is full, so that
	// only the changed count tells the list is not whole.
	first := func(page2 int) int {
		if page2 == 150 {
			return 200
		}
		return 101
	}
	rq := func(p int) string {
		return fmt.Sprintf("%s/commits/%s/check-runs?per_page=100&page=%d", ghRoot, sha, p)
	}
	sq := func(p int) string { return fmt.Sprintf("%s/commits/%s/status?per_page=100&page=%d", ghRoot, sha, p) }
	for _, c := range []struct {
		name   string
		page2  int
		listed int
	}{{"a count that shrinks", 0, 0}, {"a count that grows", 102, 2}, {"a count that shrinks with a full page", 150, 100}} {
		t.Run("check runs, "+c.name, func(t *testing.T) {
			cl, host := ruleForge(t, GitHub, routes{rq(1): ok(runs(first(c.page2), 100)), rq(2): ok(runs(c.page2, c.listed))})
			if got, err := cl.CheckRunsAt(context.Background(), host, "tok", "team/app", sha); err == nil {
				t.Fatalf("taken: %d runs", len(got))
			}
		})
		t.Run("statuses, "+c.name, func(t *testing.T) {
			cl, host := ruleForge(t, GitHub, routes{sq(1): ok(statuses(first(c.page2), 100)), sq(2): ok(statuses(c.page2, c.listed))})
			if got, err := cl.StatusesAt(context.Background(), host, "tok", "team/app", sha); err == nil {
				t.Fatalf("taken: %d statuses", len(got))
			}
		})
	}
	cl, host := ruleForge(t, GitHub, routes{sq(1): ok(statuses(101, 100)), sq(2): ok(statuses(101, 1))})
	if got, err := cl.StatusesAt(context.Background(), host, "tok", "team/app", sha); err != nil || len(got) != 101 {
		t.Fatalf("two whole pages: %d %v", len(got), err)
	}
}

// A strict client takes a JSON answer only as one whole value with no key
// twice in any case, within the bound; a member's client is unchanged.
func TestStrictAnswer(t *testing.T) {
	for body, good := range map[string]bool{
		`{"a":1,"b":[{"c":2},{"c":3}]}`: true,
		`  {"a":1}  ` + "\n":            true,
		`{"a":1,"A":2}`:                 false,
		`{"a":1,"a":1}`:                 false,
		`{"x":{"k":1,"K":2}}`:           false,
		`[{"k":1,"\u212a":2}]`:          false, // the Kelvin sign folds to k
		`{"s":1,"\u017f":2}`:            false, // the long s folds to s
		`{"a":1} {"a":1}`:               false,
		`{"a":1}x`:                      false,
		``:                              false,
		`{"a":`:                         false,
		`{"a":{"b":1},"b":2,"A_":3}`:    true,
	} {
		if err := strictAnswer([]byte(body)); (err == nil) != good {
			t.Errorf("%s: %v", body, err)
		}
	}
	long := strings.Repeat("k", 500)
	if err := strictAnswer([]byte(`{"` + long + `":1,"` + strings.ToUpper(long) + `":2}`)); err == nil ||
		strings.Contains(strings.ToLower(err.Error()), "kkk") {
		t.Fatalf("the error names the key: %v", err)
	}
	cl, host := ruleForge(t, GitHub, routes{"/api/v3/user?": ok(`{"login":"x","Login":"y"}`)})
	cl.Strict = true
	if _, err := cl.CurrentUser(context.Background(), host, GitHub, "tok"); !errors.Is(err, ErrNotJSON) {
		t.Fatalf("strict: %v", err)
	}
	cl.Strict = false
	if _, err := cl.CurrentUser(context.Background(), host, GitHub, "tok"); err != nil {
		t.Fatalf("a member's client: %v", err)
	}
}

// Merge rule A's read of the changed files goes through the same boundary:
// a file whose name is given twice in two cases is unreadable to the hub,
// where a loose decoder would take the second name.
func TestStrictPullFiles(t *testing.T) {
	pull := `{"number":7,"html_url":"u","state":"open","draft":false,"changed_files":1,` +
		`"head":{"ref":"f","sha":"` + strings.Repeat("a", 40) + `"},"base":{"ref":"main"},"user":{"login":"dev"}}`
	files := `[{"filename":"internal/server/x.go","Filename":"README.md","status":"modified"}]`
	rs := routes{ghRoot + "/pulls/7?": ok(pull), ghRoot + "/pulls/7/files?per_page=100&page=1": ok(files)}
	cl, host := ruleForge(t, GitHub, rs)
	got, err := cl.PullFiles(context.Background(), host, GitHub, "tok", "team/app", 7)
	if err != nil || len(got.Files) != 1 || got.Files[0].Path != "README.md" {
		t.Fatalf("a member's client reads the second name: %+v %v", got, err)
	}
	cl.Strict = true
	if _, err := cl.PullFiles(context.Background(), host, GitHub, "tok", "team/app", 7); !errors.Is(err, ErrNotJSON) {
		t.Fatalf("strict: %v", err)
	}
}

// A strict read that expects a value succeeds only on a 200 (the return of
// 2026-12-14 at 74713f27): "no content" and "created" are unreadable, and
// a member's client keeps taking them. The changed-files list is merge
// rule A's read.
func TestStrictOnlyOK(t *testing.T) {
	sha := strings.Repeat("a", 40)
	pull := `{"number":7,"html_url":"u","state":"open","draft":false,"changed_files":100,` +
		`"head":{"ref":"f","sha":"` + sha + `"},"base":{"ref":"main"},"user":{"login":"dev"}}`
	var files []string
	for i := 0; i < 100; i++ {
		files = append(files, fmt.Sprintf(`{"filename":"docs/f%d.md","status":"modified"}`, i))
	}
	page1 := "[" + strings.Join(files, ",") + "]"
	for _, c := range []struct {
		name   string
		page2  canned
		strict bool
		ok     bool
	}{
		{"an empty second page", ok(`[]`), true, true},
		{"a second page with no content, strict", canned{http.StatusNoContent, ""}, true, false},
		{"a second page with no content, a member's client", canned{http.StatusNoContent, ""}, false, true},
	} {
		rs := routes{ghRoot + "/pulls/7?": ok(pull), ghRoot + "/pulls/7/files?per_page=100&page=1": ok(page1),
			ghRoot + "/pulls/7/files?per_page=100&page=2": c.page2}
		cl, host := ruleForge(t, GitHub, rs)
		cl.Strict = c.strict
		got, err := cl.PullFiles(context.Background(), host, GitHub, "tok", "team/app", 7)
		if c.ok != (err == nil && got.Complete) || (!c.ok && c.strict && !errors.Is(err, ErrNotJSON)) {
			t.Fatalf("%s: %+v %v", c.name, got.Complete, err)
		}
	}
	cl, host := ruleForge(t, GitHub, routes{"/api/v3/user?": canned{http.StatusCreated, `{"login":"x"}`},
		"/api/v3/none?": canned{http.StatusNoContent, ""}})
	cl.Strict = true
	// A request that expects no value keeps "no content" as success.
	if err := cl.do(context.Background(), http.MethodGet, host, GitHub, "tok", "/none", nil, nil); err != nil {
		t.Fatalf("no value expected, 204: %v", err)
	}
	if _, err := cl.CurrentUser(context.Background(), host, GitHub, "tok"); !errors.Is(err, ErrNotJSON) {
		t.Fatalf("a read answered 201: %v", err)
	}
	cl.Strict = false
	if _, err := cl.CurrentUser(context.Background(), host, GitHub, "tok"); err != nil {
		t.Fatalf("a member's client, 201: %v", err)
	}
}

// The hub's comment reader takes each field from its exact key on every
// forge, skips GitLab's system notes only, reads every page until an empty
// one (a short page is no end: a forge may cap a page below the size asked
// for), and answers an error, never a shorter list, past the pages it reads.
func TestHubComments(t *testing.T) {
	note := func(author, body string, system bool) string {
		return fmt.Sprintf(`{"author":{"username":%q},"body":%q,"system":%t,"created_at":"t1","updated_at":"t2"}`, author, body, system)
	}
	issue := func(author, body string) string {
		return fmt.Sprintf(`{"user":{"login":%q},"body":%q,"created_at":"t1","updated_at":"t1"}`, author, body)
	}
	page := func(n int, item string) string {
		items := make([]string, n)
		for i := range items {
			items[i] = item
		}
		return "[" + strings.Join(items, ",") + "]"
	}
	ghList := ghRoot + "/issues/7/comments?per_page=100&page="
	gtList := gtRoot + "/issues/7/comments?limit=50&page="
	glList := "/api/v4/projects/team%2Fapp/merge_requests/7/notes?sort=asc&order_by=created_at&per_page=100&page="
	full := routes{}
	for p := 1; p <= maxCommentPages; p++ {
		full[fmt.Sprintf("%s%d", ghList, p)] = ok(page(commentPage, issue("a", "x")))
	}
	short := routes{}
	for p := 1; p <= maxCommentPages; p++ {
		short[fmt.Sprintf("%s%d", gtList, p)] = ok("[" + issue("a", "x") + "]")
	}
	for _, c := range []struct {
		name  string
		kind  Kind
		rs    routes
		want  []HubComment
		fails bool
	}{
		{"github two pages", GitHub, routes{ghList + "1": ok(page(commentPage, issue("a", "x"))), ghList + "2": ok("[" + issue("rev", "r") + "]"), ghList + "3": ok("[]")},
			append(make([]HubComment, 0), HubComment{Author: "rev", Body: "r", CreatedAt: "t1", UpdatedAt: "t1"}), false},
		{"gitea", Gitea, routes{gtList + "1": ok("[" + issue("rev", "r") + "]"), gtList + "2": ok("[]")},
			[]HubComment{{Author: "rev", Body: "r", CreatedAt: "t1", UpdatedAt: "t1"}}, false},
		{"gitlab system note skipped", GitLab, routes{glList + "1": ok("[" + note("bot", "changed the head", true) + "," + note("rev", "r", false) + "]"), glList + "2": ok("[]")},
			[]HubComment{{Author: "rev", Body: "r", CreatedAt: "t1", UpdatedAt: "t2"}}, false},
		{"none", GitHub, routes{ghList + "1": ok("[]")}, []HubComment{}, false},
		{"the pages read are full", GitHub, full, nil, true},
		{"a short page is no end", Gitea, routes{gtList + "1": ok("[" + issue("a", "x") + "]"), gtList + "2": ok("[" + issue("rev", "later") + "]"), gtList + "3": ok("[]")},
			[]HubComment{{Author: "a", Body: "x", CreatedAt: "t1", UpdatedAt: "t1"}, {Author: "rev", Body: "later", CreatedAt: "t1", UpdatedAt: "t1"}}, false},
		{"short pages up to the bound", Gitea, short, nil, true},
		{"a page after the last unreadable", GitHub, routes{ghList + "1": ok("[" + issue("rev", "r") + "]")}, nil, true},
		{"gitlab note without system", GitLab, routes{glList + "1": ok(`[{"author":{"username":"rev"},"body":"r","created_at":"t1","updated_at":"t1"}]`)}, nil, true},
		{"author in another case", GitHub, routes{ghList + "1": ok(`[{"user":{"Login":"rev"},"body":"r","created_at":"t1","updated_at":"t1"}]`)}, nil, true},
		{"empty author", GitHub, routes{ghList + "1": ok("[" + issue("", "r") + "]")}, nil, true},
		{"no updated_at", GitHub, routes{ghList + "1": ok(`[{"user":{"login":"rev"},"body":"r","created_at":"t1"}]`)}, nil, true},
		{"empty created_at", GitHub, routes{ghList + "1": ok(`[{"user":{"login":"rev"},"body":"r","created_at":"","updated_at":"t1"}]`)}, nil, true},
		{"body not a string", GitHub, routes{ghList + "1": ok(`[{"user":{"login":"rev"},"body":null,"created_at":"t1","updated_at":"t1"}]`)}, nil, true},
		{"not a list", GitHub, routes{ghList + "1": ok(`{"message":"x"}`)}, nil, true},
		{"refused", GitHub, routes{ghList + "1": canned{http.StatusForbidden, `{"message":"no"}`}}, nil, true},
	} {
		cl, host := ruleForge(t, c.kind, c.rs)
		got, err := cl.HubComments(context.Background(), host, c.kind, "tok", "team/app", 7)
		if c.fails {
			if err == nil || got != nil {
				t.Errorf("%s: %v %v, want an error", c.name, got, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if c.name == "github two pages" {
			if len(got) != commentPage+1 || got[commentPage] != c.want[0] {
				t.Errorf("%s: %d comments, last %+v", c.name, len(got), got[len(got)-1])
			}
			continue
		}
		if fmt.Sprint(got) != fmt.Sprint(c.want) || got == nil {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

// The hub's read of a pull request takes the head branch and the web address
// from their exact keys in each dialect, as it does the other fields: a key
// missing, empty or in another case is an error.
func TestHubPullKeys(t *testing.T) {
	gh := map[string]any{"number": 7, "html_url": "https://f/pulls/7", "title": "t", "state": "open", "draft": false,
		"user": map[string]any{"login": "dev"}, "head": map[string]any{"ref": "work/x", "sha": "abc",
			"repo": map[string]any{"full_name": "team/app"}}, "base": map[string]any{"ref": "main"}}
	gl := map[string]any{"iid": 7, "web_url": "https://f/-/merge_requests/7", "title": "t", "state": "opened", "draft": false,
		"author": map[string]any{"username": "dev"}, "sha": "abc", "source_branch": "work/x", "target_branch": "main",
		"source_project_id": 11, "target_project_id": 11}
	for _, c := range []struct {
		kind Kind
		root string
		body map[string]any
		keys [][]string
	}{
		{GitHub, ghRoot + "/pulls/7", gh, [][]string{{"html_url"}, {"head", "ref"}}},
		{Gitea, gtRoot + "/pulls/7", gh, [][]string{{"html_url"}, {"head", "ref"}}},
		{GitLab, "/api/v4/projects/team%2Fapp/merge_requests/7", gl, [][]string{{"web_url"}, {"source_branch"}}},
	} {
		read := func(body map[string]any) (Pull, error) {
			b, _ := json.Marshal(body)
			cl, host := ruleForge(t, c.kind, routes{c.root: ok(string(b))})
			return cl.HubPull(context.Background(), host, c.kind, "tok", "team/app", 7)
		}
		p, err := read(c.body)
		if err != nil || p.Head != "work/x" || p.URL == "" {
			t.Fatalf("%s: %+v %v", c.kind, p, err)
		}
		for _, k := range c.keys {
			for name, change := range map[string]func(m map[string]any){
				"missing": func(m map[string]any) { delete(m, k[len(k)-1]) },
				"empty":   func(m map[string]any) { m[k[len(k)-1]] = "" },
				"case": func(m map[string]any) {
					m[strings.ToUpper(k[len(k)-1][:1])+k[len(k)-1][1:]] = m[k[len(k)-1]]
					delete(m, k[len(k)-1])
				},
			} {
				b, _ := json.Marshal(c.body)
				var body map[string]any
				_ = json.Unmarshal(b, &body)
				m := body
				for _, key := range k[:len(k)-1] {
					m = m[key].(map[string]any)
				}
				change(m)
				if _, err := read(body); err == nil {
					t.Errorf("%s %s %s: no error", c.kind, strings.Join(k, "."), name)
				}
			}
		}
	}
}
