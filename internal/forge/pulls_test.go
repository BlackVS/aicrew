package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BlackVS/aicrew/internal/forge/fakeforge"
)

// Each dialect opens a draft pull request, reads it, adds and removes
// labels the repository or its owner define, refuses a label neither
// defines without creating it, and comments on it, all with the member's
// token; a refusal carries the forge's own message.
func TestPulls(t *testing.T) {
	ctx := context.Background()
	for _, k := range []Kind{GitHub, Gitea, GitLab} {
		t.Run(string(k), func(t *testing.T) {
			f := fakeforge.New(t, string(k))
			c := &Client{HTTP: f.Client}
			p, err := c.OpenPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo,
				NewPull{Title: "Fix the parser", Body: "Fixes empty lines.", Head: "feat/parser", Base: "main", Draft: true})
			if err != nil {
				t.Fatal(err)
			}
			wantTitle := map[Kind]string{GitHub: "Fix the parser", Gitea: "WIP: Fix the parser", GitLab: "Draft: Fix the parser"}[k]
			if p.Number != 1 || !strings.HasPrefix(p.URL, "https://"+f.Host+"/") || p.State != PullOpen || !p.Draft ||
				p.Title != wantTitle || p.Head != "feat/parser" || p.Base != "main" || p.HeadCommit != fakeforge.HeadCommit {
				t.Fatalf("opened %+v", p)
			}
			if got := f.Pull(1); got.Body != "Fixes empty lines." || got.Title != wantTitle || (k == GitHub) != got.Draft {
				t.Fatalf("the forge holds %+v", got)
			}
			// A draft prefix already in the title is not doubled.
			if _, err := c.OpenPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo,
				NewPull{Title: wantTitle, Head: "feat/other", Base: "main", Draft: true}); err != nil {
				t.Fatal(err)
			}
			if got := f.Pull(2).Title; got != wantTitle {
				t.Errorf("a prefixed draft title became %q", got)
			}
			_, err = c.OpenPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, NewPull{Title: "Again", Head: "feat/parser", Base: "main"})
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), "already exists") {
				t.Errorf("a second pull request from one head: %v", err)
			}
			if err := c.AddLabels(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1, []string{"review-this", "hands-reviewed"}); err != nil {
				t.Fatal(err)
			}
			if p, err = c.GetPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1); err != nil ||
				!slices.Equal(p.Labels, []string{"review-this", "hands-reviewed"}) || p.Title != wantTitle || !p.Draft {
				t.Fatalf("after adding labels: %+v, %v", p, err)
			}
			// Each dialect's word for a pull request that merges cleanly:
			// GitHub's and Gitea's mergeable, GitLab's merge_status; GitHub's
			// null, not computed yet, reads as not mergeable.
			if !p.Mergeable {
				t.Errorf("a clean pull request is not mergeable: %+v", p)
			}
			f.SetPull(1, func(p *fakeforge.Pull) { p.Conflict = true })
			if p, err := c.GetPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1); err != nil || p.Mergeable {
				t.Errorf("a conflicting pull request: %+v, %v", p, err)
			}
			f.SetPull(1, func(p *fakeforge.Pull) { p.Conflict, p.Unknown = false, true })
			if p, err := c.GetPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1); err != nil || p.Mergeable != (k != GitHub) {
				t.Errorf("mergeable not computed yet: %+v, %v", p, err)
			}
			f.SetPull(1, func(p *fakeforge.Pull) { p.Unknown = false })
			err = c.AddLabels(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1, []string{"review-this:other"})
			if !errors.Is(err, ErrLabelUnknown) || len(f.Created) != 0 {
				t.Errorf("an unknown label: %v, created %v", err, f.Created)
			}
			if err := c.RemoveLabels(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1, []string{"hands-reviewed", "absent"}); err != nil {
				t.Fatal(err)
			}
			if got := f.Pull(1).Labels; !slices.Equal(got, []string{"review-this"}) {
				t.Fatalf("after removing a label: %v", got)
			}
			before := len(f.Requests)
			if err := c.RemoveLabels(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1, []string{"hands-reviewed"}); err != nil {
				t.Fatalf("removing it again: %v", err)
			}
			if len(f.Requests) != before+1 {
				t.Errorf("removing a label the pull request does not carry sent %v", f.Requests[before:])
			}
			cm, err := c.CommentPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1, "Reviewed at the head.")
			if err != nil || cm.ID == 0 || !strings.HasPrefix(cm.URL, p.URL+"#") {
				t.Fatalf("comment: %+v, %v", cm, err)
			}
			if got := f.Pull(1).Comments; !slices.Equal(got, []string{"Reviewed at the head."}) {
				t.Errorf("the forge holds the comments %q", got)
			}
			if _, err := c.GetPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 99); !errors.Is(err, ErrNotFound) {
				t.Errorf("an unknown pull request: %v", err)
			}
			_, err = c.OpenPull(ctx, f.Host, k, fakeforge.Token, fakeforge.ReadOnly, NewPull{Title: "X", Head: "a", Base: "main"})
			if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "Must have push access") {
				t.Errorf("a write the forge forbids: %v", err)
			}
			if _, err := c.GetPull(ctx, f.Host, k, "another-token", fakeforge.Repo, 1); !errors.Is(err, ErrRejected) {
				t.Errorf("a token the forge rejects: %v", err)
			}
			if f.Unauthorized != 1 {
				t.Errorf("%d requests went without the token", f.Unauthorized)
			}
		})
	}
}

// Each dialect marks a draft ready: GitHub's flag and every draft title
// prefix go, a ready pull request is not written again, and a closed one
// is refused unchanged.
func TestReadyPull(t *testing.T) {
	ctx := context.Background()
	for _, k := range []Kind{GitHub, Gitea, GitLab} {
		t.Run(string(k), func(t *testing.T) {
			f := fakeforge.New(t, string(k))
			c := &Client{HTTP: f.Client}
			if _, err := c.OpenPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo,
				NewPull{Title: "WIP: [draft] Fix the parser", Head: "feat/parser", Base: "main", Draft: true}); err != nil {
				t.Fatal(err)
			}
			p, err := c.ReadyPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1)
			if err != nil || p.Draft || p.Title != "Fix the parser" || p.State != PullOpen {
				t.Fatalf("ready: %+v, %v", p, err)
			}
			if got := f.Pull(1); got.Draft || got.Title != "Fix the parser" {
				t.Fatalf("the forge holds %+v", got)
			}
			before := len(f.Requests)
			if p, err = c.ReadyPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1); err != nil || p.Draft {
				t.Fatalf("ready again: %+v, %v", p, err)
			}
			if len(f.Requests) != before+1 {
				t.Errorf("a ready pull request was written: %v", f.Requests[before:])
			}
			f.SetPull(1, func(p *fakeforge.Pull) { p.State, p.Title = "closed", "WIP: Fix the parser" })
			if _, err := c.ReadyPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 1); !errors.Is(err, ErrNotOpen) ||
				f.Pull(1).Title != "WIP: Fix the parser" {
				t.Errorf("a closed pull request: %v, %+v", err, f.Pull(1))
			}
			if _, err := c.ReadyPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, 99); !errors.Is(err, ErrNotFound) {
				t.Errorf("an unknown pull request: %v", err)
			}
		})
	}
}

// GitHub's GraphQL refusal of the draft flag is reported, as ErrForbidden
// when GraphQL types it FORBIDDEN, and the title is left as it was.
func TestReadyPullGraphQLRefusal(t *testing.T) {
	ctx := context.Background()
	for typ, forbidden := range map[string]bool{"FORBIDDEN": true, "UNPROCESSABLE": false} {
		f := fakeforge.New(t, "github")
		c := &Client{HTTP: f.Client}
		if _, err := c.OpenPull(ctx, f.Host, GitHub, fakeforge.Token, fakeforge.Repo,
			NewPull{Title: "WIP: Fix", Head: "feat/x", Base: "main", Draft: true}); err != nil {
			t.Fatal(err)
		}
		f.GraphQLError = typ
		_, err := c.ReadyPull(ctx, f.Host, GitHub, fakeforge.Token, fakeforge.Repo, 1)
		if err == nil || errors.Is(err, ErrForbidden) != forbidden || !strings.Contains(err.Error(), "Resource not accessible") {
			t.Errorf("%s: %v", typ, err)
		}
		if got := f.Pull(1); !got.Draft || got.Title != "WIP: Fix" {
			t.Errorf("%s: the forge holds %+v", typ, got)
		}
	}
}

// stripDraft drops every leading draft prefix in any case, and nothing else.
func TestStripDraft(t *testing.T) {
	for in, want := range map[string]struct {
		title string
		cut   bool
	}{
		"WIP: Fix":           {"Fix", true},
		"wip:Fix":            {"Fix", true},
		"[WIP] Fix":          {"Fix", true},
		"Draft: (Draft) Fix": {"Fix", true},
		"  [draft]   Fix  ":  {"Fix", true},
		"Fix: WIP: later":    {"Fix: WIP: later", false},
		"Wipe the cache":     {"Wipe the cache", false},
		"Drafting the docs":  {"Drafting the docs", false},
		"WIP:":               {"", true},
		"WIPE: the cache":    {"WIPE: the cache", false},
	} {
		if title, cut := stripDraft(in); title != want.title || cut != want.cut {
			t.Errorf("stripDraft(%q) = %q, %v; want %q, %v", in, title, cut, want.title, want.cut)
		}
	}
}

// A refusal quotes the forge's message on one bounded line, and nothing
// when the answer has none.
func TestRefusal(t *testing.T) {
	for in, want := range map[string]string{
		`{"message":"Validation Failed","errors":[{"message":"A pull request already exists."}]}`: ": Validation Failed; A pull request already exists.",
		`{"message":["Another open merge request already exists"]}`:                               ": Another open merge request already exists",
		`{"message":{"title":["can't be blank"]}}`:                                                ": title [can't be blank]",
		`{"error":"insufficient_scope"}`:                                                          ": insufficient_scope",
		`{"message":"line one\nline two"}`:                                                        ": line one line two",
		`not json`:                                                                                "",
		`{}`:                                                                                      "",
	} {
		if got := refusal(strings.NewReader(in)); got != want {
			t.Errorf("refusal(%s) = %q, want %q", in, got, want)
		}
	}
	long := refusal(strings.NewReader(`{"message":"` + strings.Repeat("x", 1000) + `"}`))
	if len(long) > maxRefusal+len(": ")+len("…") {
		t.Errorf("a long refusal is %d bytes", len(long))
	}
}

// FindOpenPull finds the account's own open pull request from the branch of
// the repository itself into the base, and nothing else, in each dialect.
func TestFindOpenPull(t *testing.T) {
	ctx := context.Background()
	for _, k := range []Kind{GitHub, Gitea, GitLab} {
		for _, c := range []struct {
			name  string
			set   func(p *fakeforge.Pull)
			found bool
		}{
			{"own and open", func(*fakeforge.Pull) {}, true},
			{"a newer commit", func(p *fakeforge.Pull) { p.HeadSHA = strings.Repeat("1", 40) }, true},
			{"closed", func(p *fakeforge.Pull) { p.State = "closed" }, false},
			{"merged", func(p *fakeforge.Pull) { p.State = "merged" }, false},
			{"another author", func(p *fakeforge.Pull) { p.Author = "somebody" }, false},
			{"another base", func(p *fakeforge.Pull) { p.Base = "release" }, false},
			{"another head", func(p *fakeforge.Pull) { p.Head = "feat/x2" }, false},
			{"a fork's branch", func(p *fakeforge.Pull) { p.Fork = "team/fork" }, false},
		} {
			t.Run(string(k)+"/"+c.name, func(t *testing.T) {
				f := fakeforge.New(t, string(k))
				cl := &Client{HTTP: f.Client}
				if _, err := cl.OpenPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, NewPull{Title: "Fix", Head: "feat/x", Base: "main"}); err != nil {
					t.Fatal(err)
				}
				f.SetPull(1, c.set)
				p, ok, err := cl.FindOpenPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, "feat/x", "main", strings.ToUpper(fakeforge.Author))
				if err != nil || ok != c.found || (ok && p.Number != 1) {
					t.Fatalf("found %v %+v, %v", ok, p, err)
				}
				if c.name == "a newer commit" && p.HeadCommit != strings.Repeat("1", 40) {
					t.Errorf("the head commit is %s", p.HeadCommit)
				}
			})
		}
	}
}

// The look-up reads maxOpenPullPages pages, also when the forge's pages are
// shorter than asked for. When the last of them still holds pull requests
// and none matched, it is not known that there is none: an error.
func TestFindOpenPullPages(t *testing.T) {
	ctx := context.Background()
	for _, k := range []Kind{GitHub, Gitea, GitLab} {
		t.Run(string(k), func(t *testing.T) {
			f := fakeforge.New(t, string(k))
			f.ListPage = 1
			cl := &Client{HTTP: f.Client}
			find := func() (bool, error) {
				_, ok, err := cl.FindOpenPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, "feat/x", "main", fakeforge.Author)
				return ok, err
			}
			open := func(n int64) {
				if _, err := cl.OpenPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, NewPull{Title: "Fix", Head: "feat/x", Base: "main"}); err != nil {
					t.Fatal(err)
				}
				f.SetPull(n, func(p *fakeforge.Pull) { p.Fork = "team/fork" })
			}
			// The list is newest first: the own one, number 1, is the last.
			for n := int64(1); n <= maxOpenPullPages; n++ {
				open(n)
			}
			const limit = "ended at its limit of 25 pages of 20 open pull requests"
			if ok, err := find(); ok || err == nil || !strings.Contains(err.Error(), limit) {
				t.Fatalf("no match on 25 pages: %v, %v", ok, err)
			}
			f.SetPull(1, func(p *fakeforge.Pull) { p.State = "closed" })
			if ok, err := find(); ok || err != nil {
				t.Fatalf("no match on 24 pages, the 25th empty: %v, %v", ok, err)
			}
			f.SetPull(1, func(p *fakeforge.Pull) { p.State, p.Fork = "", "" })
			if ok, err := find(); !ok || err != nil {
				t.Fatalf("on the last page: %v, %v", ok, err)
			}
			f.SetPull(1, func(p *fakeforge.Pull) { p.Fork = "team/fork" })
			open(maxOpenPullPages + 1)
			f.SetPull(1, func(p *fakeforge.Pull) { p.Fork = "" })
			if ok, err := find(); ok || err == nil || !strings.Contains(err.Error(), limit) {
				t.Fatalf("one page too many: %v, %v", ok, err)
			}
		})
	}
}

// pullReads are the pull requests read by number, as the fake logs them.
func pullReads(f *fakeforge.Forge) []string {
	var out []string
	for _, r := range f.Requests {
		if strings.HasPrefix(r, "GET ") && (strings.Contains(r, "/pulls/") || strings.Contains(r, "/merge_requests/")) {
			out = append(out, r[strings.LastIndex(r, "/")+1:])
		}
	}
	return out
}

// The list shows the own open pull request, and the read by its number
// shows that it changed since: it is not returned.
func TestFindOpenPullChangedAfterTheList(t *testing.T) {
	ctx := context.Background()
	for _, k := range []Kind{GitHub, Gitea, GitLab} {
		for name, change := range map[string]func(p *fakeforge.Pull){
			"closed":         func(p *fakeforge.Pull) { p.State = "closed" },
			"merged":         func(p *fakeforge.Pull) { p.State = "merged" },
			"another author": func(p *fakeforge.Pull) { p.Author = "somebody" },
			"another base":   func(p *fakeforge.Pull) { p.Base = "release" },
		} {
			t.Run(string(k)+"/"+name, func(t *testing.T) {
				f := fakeforge.New(t, string(k))
				cl := &Client{HTTP: f.Client}
				if _, err := cl.OpenPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, NewPull{Title: "Fix", Head: "feat/x", Base: "main"}); err != nil {
					t.Fatal(err)
				}
				f.OnList = func(pulls map[int64]*fakeforge.Pull) { change(pulls[1]) }
				p, ok, err := cl.FindOpenPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, "feat/x", "main", fakeforge.Author)
				if ok || err != nil {
					t.Fatalf("found %v %+v, %v", ok, p, err)
				}
				if got := pullReads(f); !slices.Equal(got, []string{"1"}) {
					t.Errorf("read by number: %v, so the list did not show it", got)
				}
			})
		}
	}
}

// A forge that ignores the list's filters still gives only the own open
// pull request of this branch and base, and no other one is read.
func TestFindOpenPullWithoutTheForgesFilters(t *testing.T) {
	ctx := context.Background()
	for _, k := range []Kind{GitHub, Gitea, GitLab} {
		t.Run(string(k), func(t *testing.T) {
			f := fakeforge.New(t, string(k))
			f.NoFilters = true
			cl := &Client{HTTP: f.Client}
			// The list is newest first: the own one, number 1, is the last.
			for i, set := range []func(p *fakeforge.Pull){
				func(p *fakeforge.Pull) {},
				func(p *fakeforge.Pull) { p.State = "closed" },
				func(p *fakeforge.Pull) { p.State = "merged" },
				func(p *fakeforge.Pull) { p.Base = "release" },
				func(p *fakeforge.Pull) { p.Head = "feat/x2" },
				func(p *fakeforge.Pull) { p.Fork = "team/fork" },
				func(p *fakeforge.Pull) { p.Author = "somebody" },
				func(p *fakeforge.Pull) { p.NoAuthor = true },
			} {
				if _, err := cl.OpenPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo,
					NewPull{Title: "Fix", Head: "feat/new", Base: "main"}); err != nil {
					t.Fatal(err)
				}
				f.SetPull(int64(i+1), func(p *fakeforge.Pull) { p.Head = "feat/x"; set(p) })
			}
			p, ok, err := cl.FindOpenPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, "feat/x", "main", fakeforge.Author)
			if !ok || err != nil || p.Number != 1 {
				t.Fatalf("found %v %+v, %v", ok, p, err)
			}
			if got := pullReads(f); !slices.Equal(got, []string{"1"}) {
				t.Errorf("read by number: %v, not the own one alone", got)
			}
		})
	}
}

// An entry without an account is nobody's: it is not returned, not even to
// a home whose entry names none.
func TestFindOpenPullEmptyAccount(t *testing.T) {
	ctx := context.Background()
	for _, k := range []Kind{GitHub, Gitea, GitLab} {
		t.Run(string(k), func(t *testing.T) {
			f := fakeforge.New(t, string(k))
			cl := &Client{HTTP: f.Client}
			if _, err := cl.OpenPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, NewPull{Title: "Fix", Head: "feat/x", Base: "main"}); err != nil {
				t.Fatal(err)
			}
			for _, none := range []bool{true, false} {
				f.SetPull(1, func(p *fakeforge.Pull) { p.NoAuthor = none })
				p, ok, err := cl.FindOpenPull(ctx, f.Host, k, fakeforge.Token, fakeforge.Repo, "feat/x", "main", "")
				if ok || err != nil {
					t.Errorf("no author %v: found %v %+v, %v", none, ok, p, err)
				}
			}
		})
	}
}

// A text of maxRefusal bytes is whole; one byte more, and it is cut to
// maxRefusal bytes, or to the last whole character within them, and marked.
func TestOneLineAtItsBound(t *testing.T) {
	whole := strings.Repeat("a", maxRefusal)
	for text, want := range map[string]string{
		whole:           whole,
		whole + "b":     whole + "…",
		whole[1:] + "é": whole[1:] + "…",
	} {
		if got := oneLine(text); got != want {
			t.Errorf("%d bytes: %d bytes, ends %q", len(text), len(got), got[len(got)-6:])
		}
	}
}

// Every text of the forge in the look-up's answer is one line of at most
// maxRefusal bytes, and a mark where it was cut.
func TestFindOpenPullBoundsTheForgesTexts(t *testing.T) {
	long := "a\nb" + strings.Repeat("c", 5000)
	one, _ := json.Marshal(map[string]any{"number": 1, "state": "open", "title": long, "html_url": "https://forge/" + long,
		"user": map[string]string{"login": "bot"}, "base": map[string]string{"ref": "main"}, "labels": []any{map[string]string{"name": long}},
		"head": map[string]any{"ref": "feat/x", "sha": long, "repo": map[string]string{"full_name": "team/app"}}})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/pulls") {
			fmt.Fprintf(w, "[%s]", one)
			return
		}
		w.Write(one)
	}))
	defer srv.Close()
	p, ok, err := (&Client{HTTP: srv.Client()}).FindOpenPull(context.Background(), strings.TrimPrefix(srv.URL, "https://"), GitHub,
		"tok", "team/app", "feat/x", "main", "bot")
	if !ok || err != nil || len(p.Labels) != 1 {
		t.Fatalf("found %v, %v", ok, err)
	}
	for name, text := range map[string]string{"title": p.Title, "URL": p.URL, "head commit": p.HeadCommit, "label": p.Labels[0]} {
		if len(text) > maxRefusal+len("…") || strings.Contains(text, "\n") || !strings.Contains(text, "a bc") {
			t.Errorf("the %s is %d bytes: %.40q", name, len(text), text)
		}
	}
}

// slowPages answers a list with other pull requests, the own one on page
// ownPage (0: on none), and its read by number, each after delay.
type slowPages struct {
	delay   time.Duration
	ownPage string
	asked   int
}

func (s *slowPages) RoundTrip(r *http.Request) (*http.Response, error) {
	s.asked++
	select {
	case <-time.After(s.delay):
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
	pull := func(author string) string {
		return fmt.Sprintf(`{"number":1,"state":"open","html_url":"https://forge/1","user":{"login":%q},"base":{"ref":"main"},
			"head":{"ref":"feat/x","sha":"aa","repo":{"full_name":"team/app"}}}`, author)
	}
	body := "[" + pull("somebody") + "]"
	switch {
	case !strings.HasSuffix(r.URL.Path, "/pulls"):
		body = pull("bot")
	case r.URL.Query().Get("page") == s.ownPage:
		body = "[" + pull("bot") + "]"
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// The look-up's requests share one limit: answers that each come in time
// end it when they pass it together, in the list or at the read. The time
// is the bubble's, so nothing depends on the machine's speed.
func TestFindOpenPullLimit(t *testing.T) {
	const limit = 20 * time.Second
	for _, c := range []struct {
		name    string
		delay   time.Duration
		ownPage string
		found   bool
		asked   int
		took    time.Duration
	}{
		{"just within the limit", limit/2 - 1, "1", true, 2, limit - 2},
		{"the list passes it", limit/2 - 1, "", false, 3, limit},
		{"the read just passes it", limit/2 + 1, "1", false, 2, limit},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				forge := &slowPages{delay: c.delay, ownPage: c.ownPage}
				cl := &Client{HTTP: &http.Client{Timeout: requestLimit, Transport: forge}}
				start := time.Now()
				_, ok, err := cl.FindOpenPull(context.Background(), "forge", GitHub, "tok", "team/app", "feat/x", "main", "bot")
				if ok != c.found || (err == nil) != c.found || (err != nil && !errors.Is(err, ErrUnreachable)) {
					t.Errorf("found %v, %v", ok, err)
				}
				if took := time.Since(start); took != c.took || forge.asked != c.asked {
					t.Errorf("%d requests in %s, not %d in %s", forge.asked, took, c.asked, c.took)
				}
			})
		})
	}
}
