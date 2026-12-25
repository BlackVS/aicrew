package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/BlackVS/aicrew/internal/agent"
	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/forge/fakeforge"
	"github.com/BlackVS/aicrew/internal/privatefile"
)

// forgeHome is a home holding a forge credential for f's host, with the
// forge client pointed at f.
func forgeHome(t *testing.T, f *fakeforge.Forge) string {
	t.Helper()
	home := t.TempDir()
	if err := privatefile.MakeDir(filepath.Join(home, "creds")); err != nil {
		t.Fatal(err)
	}
	file := forge.Service(f.Host) + ".example-bot.repo-write"
	w, err := privatefile.Create(filepath.Join(home, "creds", file))
	if err != nil {
		t.Fatal(err)
	}
	w.WriteString(fakeforge.Token + "\n")
	w.Close()
	doc := map[string]any{"forge": map[string]any{f.Host: map[string]string{"kind": f.Kind, "account": "example-bot",
		"purpose": "repo-write", "file": file, "commit_name": "Example Bot", "commit_email": "b@example.org"}}}
	raw, _ := json.Marshal(doc)
	if err := os.WriteFile(filepath.Join(home, "agent.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	prev := newPullAPI
	newPullAPI = func() agent.PullAPI { return &forge.Client{HTTP: f.Client} }
	t.Cleanup(func() { newPullAPI = prev })
	return home
}

func runForge(t *testing.T, home, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	env := func(name string) string {
		if name == agent.HomeEnv {
			return home
		}
		return ""
	}
	code := forgeCmd(context.Background(), args, strings.NewReader(stdin), &out, &errOut, env)
	if strings.Contains(out.String()+errOut.String(), fakeforge.Token) {
		t.Fatalf("forge %v printed the token", args)
	}
	return code, out.String(), errOut.String()
}

// `forge pr` opens a pull request with the home's own credential and prints
// its number and URL; it labels it, comments on it and shows it, in each
// dialect, and never prints the token.
func TestForgePRCommand(t *testing.T) {
	for _, kind := range []string{"github", "gitea", "gitlab"} {
		t.Run(kind, func(t *testing.T) {
			f := fakeforge.New(t, kind)
			home := forgeHome(t, f)
			repo := "--repository=https://" + f.Host + "/team/app.git"
			body := filepath.Join(t.TempDir(), "body.md")
			os.WriteFile(body, []byte("Fixes the parser.\n"), 0o600)

			code, out, errOut := runForge(t, home, "", "pr", "open", repo, "--title", "Fix the parser", "--body-file", body,
				"--head", "feat/parser", "--draft")
			first, _, _ := strings.Cut(out, "\n")
			if code != exitOK || !strings.HasPrefix(first, "Pull request 1: https://"+f.Host+"/") || !strings.Contains(out, "open, draft") {
				t.Fatalf("open: %d\n%s%s", code, out, errOut)
			}
			if p := f.Pull(1); p.Base != "main" || p.Head != "feat/parser" || p.Body != "Fixes the parser.\n" {
				t.Fatalf("the forge holds %+v", p)
			}
			code, out, _ = runForge(t, home, "", "pr", "label", "add", repo, "--pr", "1", "review-this")
			if code != exitOK || !strings.HasPrefix(out, "Pull request 1: ") || !strings.Contains(out, "labels: review-this\n") ||
				!strings.Contains(out, "watch: not watched: no launcher runs for this home\n") {
				t.Fatalf("label add: %d\n%s", code, out)
			}
			code, _, errOut = runForge(t, home, "", "pr", "label", "add", repo, "--pr", "1", "review-this:other")
			if code != exitFailed || !strings.Contains(errOut, "defines no such label") {
				t.Errorf("an unknown label: %d %s", code, errOut)
			}
			code, out, _ = runForge(t, home, "", "pr", "label", "remove", repo, "--pr", "1", "review-this")
			if code != exitOK || !strings.Contains(out, "labels: \n") {
				t.Errorf("label remove: %d\n%s", code, out)
			}
			code, out, _ = runForge(t, home, "Reviewed at the head.\n", "pr", "comment", repo, "--pr", "1", "--body-file", "-")
			if code != exitOK || !strings.HasPrefix(out, "Pull request 1: ") || !strings.Contains(out, "comment: https://"+f.Host+"/") {
				t.Fatalf("comment: %d\n%s", code, out)
			}
			if got := f.Pull(1).Comments; !slices.Equal(got, []string{"Reviewed at the head.\n"}) {
				t.Errorf("the forge holds the comments %q", got)
			}
			code, out, errOut = runForge(t, home, "", "pr", "ready", repo, "--pr", "1")
			if code != exitOK || !strings.HasPrefix(out, "Pull request 1: ") || !strings.Contains(out, "title: Fix the parser\nstate: open\n") ||
				!strings.Contains(out, "watch: ") {
				t.Fatalf("ready: %d\n%s%s", code, out, errOut)
			}
			if p := f.Pull(1); p.Draft || p.Title != "Fix the parser" {
				t.Fatalf("after ready the forge holds %+v", p)
			}
			code, out, _ = runForge(t, home, "", "pr", "show", repo, "--pr", "1", "--json")
			var rep agent.PullReport
			if code != exitOK || json.Unmarshal([]byte(out), &rep) != nil || rep.Pull.Number != 1 || rep.Account != "example-bot" ||
				rep.Repository != "team/app" || rep.Pull.HeadCommit != fakeforge.HeadCommit {
				t.Fatalf("show --json: %d\n%s", code, out)
			}
			if c := rep.Content; c == nil || len(c.Checks) != 0 || len(c.Comments) != 1 ||
				c.Comments[0].Body != "Reviewed at the head.\n" || c.Comments[0].Author != fakeforge.Member {
				t.Fatalf("show --json's content: %+v", rep.Content)
			}
			// show prints the checks, a failed job's excerpt and the
			// comments, each body indented under its heading.
			f.SetPull(1, func(p *fakeforge.Pull) {
				p.CommentAs("hands-bot", "[hands-bot review] reviewed at head "+fakeforge.HeadCommit+"\n\nVERDICT\nREADY_FOR_HUMAN_MERGE")
				p.Checks = []fakeforge.Check{{Name: "go-test", Status: "completed", Conclusion: "failure", Log: "ok\n--- FAIL: TestX\n"}}
			})
			code, out, _ = runForge(t, home, "", "pr", "show", repo, "--pr", "1")
			excerpt := "    log excerpt:\n    | ok\n    | --- FAIL: TestX\n"
			if kind == "gitea" {
				excerpt = "    no log excerpt: a commit status carries no log"
			}
			for _, want := range []string{"checks: 1\n  - go-test: failure", excerpt, "comments: 2\n",
				" comment by " + fakeforge.Member + " ", "    | Reviewed at the head.\n",
				" comment by hands-bot, external review of " + fakeforge.HeadCommit + " (at the head)",
				"    | VERDICT\n    | READY_FOR_HUMAN_MERGE\n"} {
				if code != exitOK || !strings.Contains(out, want) {
					t.Fatalf("show lacks %q: %d\n%s", want, code, out)
				}
			}
			if code, _, errOut = runForge(t, home, "", "pr", "show", repo, "--pr", "9"); code != exitFailed ||
				!strings.Contains(errOut, "no such") {
				t.Errorf("an unknown pull request: %d %s", code, errOut)
			}
		})
	}
}

// `forge pr` refuses an incomplete command, names the join that provisions
// a missing credential, and takes the repository and head from the
// current checkout.
func TestForgePRCommandRefusalsAndCheckout(t *testing.T) {
	f := fakeforge.New(t, "gitea")
	home := forgeHome(t, f)
	repo := "--repository=https://" + f.Host + "/team/app.git"
	for _, args := range [][]string{
		{}, {"pr"}, {"issue", "open"}, {"pr", "merge", "--pr", "1"},
		{"pr", "open", repo, "--body-file", "-"},
		{"pr", "show", repo},
		{"pr", "label", repo, "--pr", "1", "x"},
		{"pr", "label", "add", repo, "--pr", "1"},
		{"pr", "comment", repo, "--pr", "1"},
		{"pr", "review", repo, "--pr", "1", "--head", fakeforge.HeadCommit},
		{"pr", "review", repo, "--pr", "1", "--body-file", "-"},
		{"pr", "review", repo, "--pr", "1", "--body-file", "-", "--head", fakeforge.HeadCommit, "extra"},
		{"pr", "ready", repo},
		{"pr", "ready", repo, "--pr", "1", "extra"},
	} {
		if code, _, _ := runForge(t, home, "", args...); code != exitUsage {
			t.Errorf("forge %v: %d, not a usage error", args, code)
		}
	}
	code, _, errOut := runForge(t, home, "", "pr", "show", "--repository=https://other.example/team/app.git", "--pr", "1")
	if code != exitFailed || !strings.Contains(errOut, "holds no forge credential for other.example") ||
		!strings.Contains(errOut, "--cred other.example=FILE") {
		t.Errorf("a host without a credential: %d %s", code, errOut)
	}
	if code, _, errOut = runForge(t, home, "", "pr", "open", repo, "--title", "T", "--body-file", "-", "--head", "main"); code != exitFailed ||
		!strings.Contains(errOut, "both main") {
		t.Errorf("a head that is the base: %d %s", code, errOut)
	}
	if code, _, errOut = runForge(t, home, "", "pr", "open", "--repository=https://"+f.Host+"/team/docs.git", "--title", "T",
		"--body-file", "-", "--head", "feat/x"); code != exitFailed || !strings.Contains(errOut, "forbids") {
		t.Errorf("a repository the account may not write: %d %s", code, errOut)
	}

	// A credential is never posted: not a body file in the home's creds/,
	// by its own path or through a link, and not a text holding the token.
	before := len(f.Requests)
	credFile := filepath.Join(home, "creds", forge.Service(f.Host)+".example-bot.repo-write")
	if code, _, errOut = runForge(t, home, "", "pr", "open", repo, "--title", "T", "--body-file", credFile, "--head", "feat/x"); code != exitFailed ||
		!strings.Contains(errOut, "in this home's creds/") {
		t.Errorf("a body file in creds/: %d %s", code, errOut)
	}
	link := filepath.Join(t.TempDir(), "notes.md")
	if os.Symlink(credFile, link) == nil {
		if code, _, errOut = runForge(t, home, "", "pr", "comment", repo, "--pr", "1", "--body-file", link); code != exitFailed ||
			!strings.Contains(errOut, "in this home's creds/") {
			t.Errorf("a link to a file in creds/: %d %s", code, errOut)
		}
	}
	if code, _, errOut = runForge(t, home, "see "+fakeforge.Token, "pr", "comment", repo, "--pr", "1", "--body-file", "-"); code != exitFailed ||
		!strings.Contains(errOut, "contains this home's forge credential") {
		t.Errorf("a comment holding the token: %d", code)
	}
	if code, _, errOut = runForge(t, home, "", "pr", "open", repo, "--title", "x"+fakeforge.Token, "--body-file", "-", "--head", "feat/x"); code != exitFailed ||
		!strings.Contains(errOut, "contains this home's forge credential") {
		t.Errorf("a title holding the token: %d", code)
	}
	// Every other input holding the token is refused as soon as the token is
	// read, before an error could quote it or a request send it: the head
	// and base, a label (also an invalid one), the repository's path. The
	// token is a valid branch name, label and path segment.
	tok := fakeforge.Token
	for _, args := range [][]string{
		{"pr", "open", repo, "--title", "T", "--body-file", "-", "--head", tok, "--base", tok},
		{"pr", "open", repo, "--title", "T", "--body-file", "-", "--head", tok},
		{"pr", "open", repo, "--title", "T", "--body-file", "-", "--head", "feat/x", "--base", tok},
		{"pr", "label", "add", repo, "--pr", "1", tok + ","},
		{"pr", "label", "remove", repo, "--pr", "1", tok},
		{"pr", "show", "--repository=https://" + f.Host + "/team/" + tok, "--pr", "1"},
	} {
		if code, _, errOut := runForge(t, home, "", args...); code != exitFailed ||
			!strings.Contains(errOut, "contains this home's forge credential") {
			t.Errorf("forge %v: %d %s", args[1:3], code, errOut)
		}
	}
	if got := f.Requests[before:]; len(got) != 0 {
		t.Errorf("a refused text reached the forge: %v", got)
	}
	// An input quoted before any check could refuse it, a body file's name
	// or a host, is redacted wherever it is printed (runForge fails on the
	// token in any output).
	for _, args := range [][]string{
		{"pr", "comment", repo, "--pr", "1", "--body-file", filepath.Join(t.TempDir(), tok+".md")},
		{"pr", "show", "--repository=https://" + tok + ".example/team/app", "--pr", "1"},
	} {
		if code, _, errOut := runForge(t, home, "", args...); code != exitFailed || !strings.Contains(errOut, "[a forge credential]") {
			t.Errorf("forge %v: %d %s", args[1:3], code, errOut)
		}
	}

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "feat/checkout"}, {"remote", "add", "origin", "https://" + f.Host + "/team/app.git"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	t.Chdir(dir)
	code, out, errOut := runForge(t, home, "", "pr", "open", "--title", "From the checkout", "--body-file", "-")
	if code != exitOK || !strings.HasPrefix(out, "Pull request 1: ") {
		t.Fatalf("open in a checkout: %d\n%s%s", code, out, errOut)
	}
	if p := f.Pull(1); p.Head != "feat/checkout" || p.Base != "main" {
		t.Errorf("open in a checkout opened %+v", p)
	}
}

// The text output says whether the pull request is watched, or why not.
func TestPrintPullWatch(t *testing.T) {
	for _, watch := range []string{agent.WatchOn, "not watched: No running attempt of yours."} {
		var b strings.Builder
		printPull(&b, agent.PullReport{Pull: forge.Pull{Number: 3, URL: "https://example.test/pull/3"}, Watch: watch})
		if !strings.HasSuffix(b.String(), "watch: "+watch+"\n") {
			t.Errorf("printed %q", b.String())
		}
	}
}

// `forge pr comment` refuses #279's review and names `forge pr review`,
// which posts it, without its own header line, under the header the gates
// read at the commit --head names.
func TestForgePRReviewCommand(t *testing.T) {
	f := fakeforge.New(t, "gitea")
	home := forgeHome(t, f)
	repo := "--repository=https://" + f.Host + "/team/app.git"
	if code, out, errOut := runForge(t, home, "", "pr", "open", repo, "--title", "T", "--body-file", "-", "--head", "feat/x"); code != exitOK {
		t.Fatalf("open: %d %s%s", code, out, errOut)
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "agent", "testdata", "pr279-review.md"))
	if err != nil {
		t.Fatal(err)
	}
	review := strings.ReplaceAll(string(raw), "\r\n", "\n")
	code, _, errOut := runForge(t, home, review, "pr", "comment", repo, "--pr", "1", "--body-file", "-")
	if code != exitFailed || !strings.Contains(errOut, "forge pr comment: the comment is a review") ||
		!strings.Contains(errOut, "aicrew-agent forge pr review") {
		t.Fatalf("#279's review as a comment: %d %s", code, errOut)
	}
	_, body, _ := strings.Cut(review, "\n")
	code, out, errOut := runForge(t, home, body, "pr", "review", repo, "--pr", "1", "--body-file", "-", "--head", fakeforge.HeadCommit)
	if code != exitOK || !strings.Contains(out, "comment: https://"+f.Host+"/") {
		t.Fatalf("review: %d %s%s", code, out, errOut)
	}
	if got := f.Pull(1).Comments; len(got) != 1 ||
		!strings.HasPrefix(got[0], "[oh-code-review (high) review] reviewed at head "+fakeforge.HeadCommit+"\n\nCURRENT OBJECTIVE\n") {
		t.Fatalf("the forge holds %q", got)
	}
}

// afterResponse runs after each answer the forge gives, as the home can
// change between the forge's answer and the report's redaction.
type afterResponse struct {
	base  http.RoundTripper
	after func()
}

func (a afterResponse) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := a.base.RoundTrip(r)
	if a.after != nil {
		a.after()
	}
	return res, err
}

// `forge pr` in a home whose forge tokens cannot be read (task 01a257a7,
// rows 19 and 20): an error is the notice, at exit 1; an action that
// happened reports nothing on stdout and the notice on stderr, at exit 0,
// so the client does not do it again. runForge fails on the token in any
// output.
func TestForgePRWithUnredactableHome(t *testing.T) {
	breaks := []struct {
		name string
		make func(t *testing.T, home string)
	}{
		{"agent.json not JSON", func(t *testing.T, home string) {
			os.WriteFile(filepath.Join(home, "agent.json"), []byte("{"), 0o600)
		}},
		{"agent.json a directory", func(t *testing.T, home string) {
			os.Remove(filepath.Join(home, "agent.json"))
			os.Mkdir(filepath.Join(home, "agent.json"), 0o700)
		}},
		{"agent.json absent", func(t *testing.T, home string) { os.Remove(filepath.Join(home, "agent.json")) }},
		{"the credential file missing", func(t *testing.T, home string) {
			ents, _ := os.ReadDir(filepath.Join(home, "creds"))
			for _, e := range ents {
				os.Remove(filepath.Join(home, "creds", e.Name()))
			}
		}},
	}
	for _, b := range breaks {
		t.Run(b.name, func(t *testing.T) {
			f := fakeforge.New(t, "gitea")
			home := forgeHome(t, f)
			repo := "--repository=https://" + f.Host + "/team/app.git"
			if code, _, errOut := runForge(t, home, "body", "pr", "open", repo, "--title", "T", "--body-file", "-", "--head", "feat/x"); code != exitOK {
				t.Fatalf("open: %d %s", code, errOut)
			}
			// Row 20: the label is added, then the home fails before the report.
			broke := false
			prev := newPullAPI
			newPullAPI = func() agent.PullAPI {
				return &forge.Client{HTTP: &http.Client{Transport: afterResponse{base: f.Client.Transport, after: func() {
					if !broke {
						broke = true
						b.make(t, home)
					}
				}}}}
			}
			code, out, errOut := runForge(t, home, "", "pr", "label", "add", repo, "--pr", "1", "review-this")
			newPullAPI = prev
			if code != exitOK || out != "" || errOut != agent.WithheldNotice+"\n" || !slices.Contains(f.Pull(1).Labels, "review-this") {
				t.Fatalf("the report: %d %q %q, labels %v", code, out, errOut, f.Pull(1).Labels)
			}
			// Row 19: an error, with the home still failing.
			code, out, errOut = runForge(t, home, "", "pr", "show", repo, "--pr", "1")
			if code != exitFailed || out != "" || errOut != agent.WithheldNotice+"\n" {
				t.Fatalf("the error: %d %q %q", code, out, errOut)
			}
		})
	}
}

// A pull request opened without --base reads the default branch from its
// exact key only: an answer that spells it otherwise opens nothing (aicrew
// task 01a27382-0d6b, DefaultBranch's callers).
func TestForgePROpenDefaultBranchKey(t *testing.T) {
	f := fakeforge.New(t, "github")
	f.RepoAnswer = `{"Default_Branch":"main"}`
	home := forgeHome(t, f)
	repo := "--repository=https://" + f.Host + "/team/app.git"
	body := filepath.Join(t.TempDir(), "body.md")
	os.WriteFile(body, []byte("Fixes the parser.\n"), 0o600)
	code, out, errOut := runForge(t, home, "", "pr", "open", repo, "--title", "Fix the parser", "--body-file", body,
		"--head", "feat/parser")
	if code != exitFailed || !strings.Contains(errOut, "default branch") || f.Pull(1) != nil {
		t.Fatalf("open: %d\n%s%s", code, out, errOut)
	}
}

// spoiled lets the forge do what a request asks, and gives instead of its
// answer an error, or a success with another body.
type spoiled struct {
	next http.RoundTripper
	when func(r *http.Request) bool
	// body makes the other body from the forge's own; nil: no answer at all.
	body func(own []byte) io.Reader
}

func (s spoiled) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := s.next.RoundTrip(r)
	if err != nil || !s.when(r) {
		return res, err
	}
	own, err := io.ReadAll(res.Body)
	res.Body.Close()
	if s.body == nil || err != nil {
		return nil, context.DeadlineExceeded
	}
	res.Body = io.NopCloser(s.body(own))
	return res, nil
}

// padded is the forge's own answer with spaces before its last brace, n
// bytes in all.
func padded(n int) func(own []byte) io.Reader {
	return func(own []byte) io.Reader {
		v := strings.TrimSuffix(strings.TrimSpace(string(own)), "}")
		return strings.NewReader(v + strings.Repeat(" ", n-len(v)-1) + "}")
	}
}

// An open's answer of exactly the bound is a success.
func TestForgePROpenAnswerAtItsBound(t *testing.T) {
	for _, kind := range []string{"github", "gitea", "gitlab"} {
		t.Run(kind, func(t *testing.T) {
			f := fakeforge.New(t, kind)
			home := forgeHome(t, f)
			cl := *f.Client
			cl.Transport = spoiled{f.Client.Transport, func(r *http.Request) bool { return r.Method == http.MethodPost }, padded(1 << 20)}
			newPullAPI = func() agent.PullAPI { return &forge.Client{HTTP: &cl} }
			code, out, errOut := runForge(t, home, "text", "pr", "open", "--repository=https://"+f.Host+"/team/app.git",
				"--title", "Fix", "--body-file", "-", "--head", "feat/x", "--base", "main")
			if code != exitOK || !strings.HasPrefix(out, "Pull request 1: ") {
				t.Fatalf("open: %d\n%s%s", code, out, errOut)
			}
		})
	}
}

// An open whose answer came too late, or cannot be used, says to run the
// same command again, which answers with the pull request the forge made
// and opens no second.
func TestForgePROpenAfterALateAnswer(t *testing.T) {
	const unreachable, notJSON = "the forge could not be reached", "the forge's answer is not JSON"
	for _, kind := range []string{"github", "gitea", "gitlab"} {
		for _, c := range []struct {
			name, want string
			body       func(own []byte) io.Reader
		}{
			{"no answer", unreachable, nil},
			{"the time ends in the body", unreachable, func([]byte) io.Reader { return iotest.ErrReader(context.DeadlineExceeded) }},
			{"cut short", unreachable, func([]byte) io.Reader { return iotest.ErrReader(io.ErrUnexpectedEOF) }},
			{"too long", notJSON + ": it is longer than 1048576 bytes", func([]byte) io.Reader {
				return strings.NewReader(`{"title":"` + strings.Repeat("a", 1<<20) + `"}`)
			}},
			{"whole, and one byte too long", notJSON + ": it is longer than 1048576 bytes", padded(1<<20 + 1)},
			{"a proxy's page", notJSON, func([]byte) io.Reader { return strings.NewReader("<html>Sign in</html>") }},
		} {
			t.Run(kind+"/"+c.name, func(t *testing.T) {
				f := fakeforge.New(t, kind)
				home := forgeHome(t, f)
				spoil := true
				cl := *f.Client
				cl.Transport = spoiled{f.Client.Transport, func(r *http.Request) bool { return spoil && r.Method == http.MethodPost }, c.body}
				newPullAPI = func() agent.PullAPI { return &forge.Client{HTTP: &cl} }
				open := []string{"pr", "open", "--repository=https://" + f.Host + "/team/app.git", "--title", "Fix", "--body-file", "-",
					"--head", "feat/x", "--base", "main"}
				code, out, errOut := runForge(t, home, "text", open...)
				if code != exitFailed || out != "" || !strings.Contains(errOut, c.want) ||
					!strings.Contains(errOut, "may have opened it all the same: run the same command again") {
					t.Fatalf("the unusable answer: %d\n%s%s", code, out, errOut)
				}
				spoil = false
				f.SetPull(1, func(p *fakeforge.Pull) { p.Author = "Example-Bot" })
				code, out, errOut = runForge(t, home, "text", open...)
				if code != exitOK || !strings.HasPrefix(out, "Pull request 1: ") || !strings.Contains(out, "It was open already") ||
					f.Pull(2) != nil {
					t.Fatalf("the same command again: %d\n%s%s", code, out, errOut)
				}
			})
		}
	}
}

// When the time ends in the look-up, in its list or in its read by number,
// the refusal stays and says that the look-up was not completed.
func TestForgePROpenLateLookUp(t *testing.T) {
	for _, kind := range []string{"github", "gitea", "gitlab"} {
		for name, read := range map[string]bool{"list": false, "read": true} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				f := fakeforge.New(t, kind)
				home := forgeHome(t, f)
				cl := *f.Client
				cl.Transport = spoiled{next: f.Client.Transport, when: func(r *http.Request) bool {
					return r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/1") == read
				}}
				newPullAPI = func() agent.PullAPI { return &forge.Client{HTTP: &cl} }
				open := []string{"pr", "open", "--repository=https://" + f.Host + "/team/app.git", "--title", "Fix", "--body-file", "-",
					"--head", "feat/x", "--base", "main"}
				if code, _, errOut := runForge(t, home, "text", open...); code != exitOK {
					t.Fatalf("the first open: %d %s", code, errOut)
				}
				f.SetPull(1, func(p *fakeforge.Pull) { p.Author = "example-bot" })
				code, out, errOut := runForge(t, home, "text", open...)
				if code != exitFailed || out != "" || !strings.Contains(errOut, "already exists") ||
					!strings.Contains(errOut, "whether your own is open already was not found out: the forge could not be reached") {
					t.Fatalf("the late look-up: %d\n%s%s", code, out, errOut)
				}
			})
		}
	}
}

// Only a refusal with 409 or 422 starts the look-up: another one makes no
// list call, although the own pull request is open.
func TestForgePROpenOtherRefusalsAreNotLookedUp(t *testing.T) {
	for _, kind := range []string{"github", "gitea", "gitlab"} {
		for status, looked := range map[int]bool{400: false, 401: false, 403: false, 404: false, 409: true, 410: false, 422: true, 500: false} {
			t.Run(fmt.Sprintf("%s/%d", kind, status), func(t *testing.T) {
				f := fakeforge.New(t, kind)
				home := forgeHome(t, f)
				open := []string{"pr", "open", "--repository=https://" + f.Host + "/team/app.git", "--title", "Fix", "--body-file", "-",
					"--head", "feat/x", "--base", "main"}
				if code, _, errOut := runForge(t, home, "text", open...); code != exitOK {
					t.Fatalf("the first open: %d %s", code, errOut)
				}
				f.SetPull(1, func(p *fakeforge.Pull) { p.Author = "example-bot" })
				f.OpenRefusal, f.OpenStatus = "refused", status
				code, out, _ := runForge(t, home, "text", open...)
				lists := 0
				for _, r := range f.Requests {
					if strings.HasPrefix(r, "GET ") && (strings.HasSuffix(r, "/pulls") || strings.HasSuffix(r, "/merge_requests")) {
						lists++
					}
				}
				if (code == exitOK) != looked || strings.Contains(out, "It was open already") != looked || (lists > 0) != looked {
					t.Fatalf("%d with %d list calls:\n%s", code, lists, out)
				}
			})
		}
	}
}

// What a second open answers for each state of the first pull request, in
// each dialect. Another account's title is never printed, and the own
// one's is one bounded line.
func TestForgePROpenAgain(t *testing.T) {
	const title = "THE-FIRST-TITLE"
	const none = "was not found out"
	newer := strings.Repeat("1", 40)
	for _, kind := range []string{"github", "gitea", "gitlab"} {
		for _, c := range []struct {
			name     string
			set      func(p *fakeforge.Pull)
			forge    func(f *fakeforge.Forge)
			existing bool   // the first is the answer
			opens    bool   // a new one is
			out, not string // what the output has, and has not
		}{
			{name: "own", existing: true, out: "title: " + title + "\n"},
			{name: "own with a newer commit", set: func(p *fakeforge.Pull) { p.HeadSHA = newer }, existing: true, out: "head: feat/x " + newer},
			{name: "own with a long title", set: func(p *fakeforge.Pull) { p.Title = "a\nstate: merged" + strings.Repeat("b", 5000) },
				existing: true, out: "title: a state: merged", not: strings.Repeat("b", 301)},
			{name: "closed", set: func(p *fakeforge.Pull) { p.State = "closed" }, opens: true},
			{name: "merged", set: func(p *fakeforge.Pull) { p.State = "merged" }, opens: true},
			{name: "another author", set: func(p *fakeforge.Pull) { p.Author = "somebody" }, out: "already exists", not: title},
			{name: "another base", set: func(p *fakeforge.Pull) { p.Base = "release" }, opens: true},
			{name: "a fork's branch", set: func(p *fakeforge.Pull) { p.Fork = "team/fork" }, opens: true},
			{name: "a fork's branch and another refusal", set: func(p *fakeforge.Pull) { p.Fork = "team/fork" },
				forge: func(f *fakeforge.Forge) { f.OpenRefusal = "no commits between" }, out: "no commits between", not: title},
			{name: "another refusal", set: func(p *fakeforge.Pull) { p.State = "closed" },
				forge: func(f *fakeforge.Forge) { f.OpenRefusal = "no commits between" }, out: "no commits between", not: none},
			{name: "a failed list", forge: func(f *fakeforge.Forge) { f.ListStatus = 500 }, out: none, not: title},
		} {
			t.Run(kind+"/"+c.name, func(t *testing.T) {
				f := fakeforge.New(t, kind)
				home := forgeHome(t, f)
				open := func(title string) (int, string) {
					code, out, errOut := runForge(t, home, "text", "pr", "open", "--repository=https://"+f.Host+"/team/app.git",
						"--title", title, "--body-file", "-", "--head", "feat/x", "--base", "main")
					return code, out + errOut
				}
				if code, out := open(title); code != exitOK || strings.Contains(out, "open already") {
					t.Fatalf("the first open: %d\n%s", code, out)
				}
				f.SetPull(1, func(p *fakeforge.Pull) {
					p.Author = "example-bot"
					if c.set != nil {
						c.set(p)
					}
				})
				if c.forge != nil {
					c.forge(f)
				}
				before := *f.Pull(1)
				code, out := open("Second")
				if (code == exitOK) != (c.existing || c.opens) || strings.Contains(out, "It was open already") != c.existing ||
					strings.HasPrefix(out, "Pull request 1: ") != c.existing || strings.HasPrefix(out, "Pull request 2: ") != c.opens ||
					(f.Pull(2) != nil) != c.opens {
					t.Fatalf("the second open: %d\n%s", code, out)
				}
				if !strings.Contains(out, c.out) || (c.not != "" && strings.Contains(out, c.not)) {
					t.Errorf("the second open says:\n%s", out)
				}
				if p := f.Pull(1); p.Title != before.Title || p.Body != before.Body {
					t.Errorf("the second open changed the first: %+v", p)
				}
			})
		}
	}
}
