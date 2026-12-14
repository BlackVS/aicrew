package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/forge/fakeforge"
)

// The merge step's tests (merge rule A, part 2): one per row of the table
// on task 01a25ba2-e63c, against the fake forge, with the readiness check
// stood in by the test binary.

const testList = "internal/store/\nrelease CHANGELOG.md ^## \\[[0-9]+\\.[0-9]+\\.[0-9]+\\]\n"

// mergeEnv is a coordinator whose team's attempt att-1 is accepted with a
// pull request of the project's bound repository on a fake forge of kind:
// both reviews READY at the head, CI green, an ordinary change.
type mergeEnv struct {
	*loopEnv
	f     *fakeforge.Forge
	pull  string
	kind  forge.Kind
	t     *testing.T
	entry map[string]any
}

// reviewer sets agent.json's external reviewer for the forge's host ("" removes it).
func (m *mergeEnv) reviewer(name string) {
	if name == "" {
		delete(m.entry, "external_reviewer")
	} else {
		m.entry["external_reviewer"] = name
	}
	writeAgentDoc(m.t, m.home, map[string]any{"forge": map[string]any{m.f.Host: m.entry}})
}

func newMergeEnv(t *testing.T, kind forge.Kind) *mergeEnv {
	t.Helper()
	e := newLoopEnv(t)
	e.host.role = "coordinator"
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e.loop.Interpreters = []string{self}
	f := fakeforge.New(t, string(kind))
	e.loop.Forge = &forge.Client{HTTP: f.Client}
	c := &forge.Client{HTTP: f.Client}
	p, err := c.OpenPull(context.Background(), f.Host, kind, fakeforge.Token, fakeforge.Repo,
		forge.NewPull{Title: "Fix the parser", Head: "feat/parser", Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	f.SetPull(p.Number, func(p *fakeforge.Pull) {
		p.CI = "success"
		p.Files = []fakeforge.File{{Path: "docs/a.md", Status: "modified"}}
	})
	f.SetFile("main", ".aicrew/sensitive-paths", testList)
	cred := forge.Service(f.Host) + "." + fakeforge.Merger + ".repo-write"
	entry := map[string]any{"kind": string(kind), "account": fakeforge.Merger, "purpose": "repo-write", "file": cred,
		"external_reviewer": "hands-bot"}
	writeAgentDoc(t, e.home, map[string]any{"forge": map[string]any{f.Host: entry}})
	os.MkdirAll(filepath.Join(e.home, "creds"), 0o700)
	tokenFile(t, filepath.Join(e.home, "creds"), cred, fakeforge.Token)
	e.host.open = OpenAttempts{Attempts: []OpenAttempt{{ID: testAttempt, State: "running", Phase: "accepted",
		Task: TaskRef{HubID: "hub", ProjectID: "proj", TaskID: "task-1"}, WorkerAgentID: "worker-1",
		LatestResult: &LatestResult{ResultSeq: 2, Kind: "pull_request", Ref: p.URL}}}}
	if err := json.Unmarshal([]byte(fmt.Sprintf(`[{"hub_id":"hub","project_id":"proj","repository":`+
		`{"kind":%q,"url":"https://%s/%s.git","access":"write"}}]`, kind, f.Host, fakeforge.Repo)), &e.host.projects); err != nil {
		t.Fatal(err)
	}
	e.host.members = json.RawMessage(fmt.Sprintf(`{"members":[{"agent_id":"worker-1","capabilities":`+
		`[{"host":%q,"account":%q}]}]}`, f.Host, fakeforge.Author))
	m := &mergeEnv{loopEnv: e, f: f, pull: p.URL, kind: kind, t: t, entry: entry}
	m.skills("1.50.0")
	m.gates(0, gatesDoc("ready", fakeforge.HeadCommit, "main"))
	return m
}

// skills writes the installer's record beside the skills.
func (m *mergeEnv) skills(version string) {
	m.record_(`{"version":"` + version + `","skills":["forge-gates","oh-code-review","verify-delivery"]}`)
}

// record_ writes the installer's record beside the skills as raw.
func (m *mergeEnv) record_(raw string) {
	dir := filepath.Join(m.home, ".claude", "skills")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, ".ai-skills.json"), []byte(raw), 0o600)
}

// hookForge makes the step's forge client run fn before each request; an
// error from fn is the request's.
func (m *mergeEnv) hookForge(fn func(r *http.Request) error) {
	m.loop.Forge = &forge.Client{HTTP: &http.Client{Transport: hookTransport{base: m.f.Client.Transport, fn: fn}}}
}

type hookTransport struct {
	base http.RoundTripper
	fn   func(r *http.Request) error
}

func (h hookTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := h.fn(r); err != nil {
		return nil, err
	}
	return h.base.RoundTrip(r)
}

// gates makes the stand-in readiness check answer out with exit code.
func (m *mergeEnv) gates(exit int, out string) {
	p := filepath.Join(m.home, ".claude", "skills", filepath.FromSlash(gatesScript))
	os.MkdirAll(filepath.Dir(p), 0o700)
	raw, _ := json.Marshal(fakeVerify{Exit: exit, Stdout: out, Record: filepath.Join(m.home, "gates-call.json")})
	os.WriteFile(p, raw, 0o600)
}

// gatesDoc is gates' answer: the status, the head and base, and the checks
// named in failed as failed (all others passed).
func gatesDoc(status, head, base string, failed ...string) string {
	var checks []map[string]string
	for _, n := range []string{"state", "draft", "reviews", "ci"} {
		s := "passed"
		if slices.Contains(failed, n) {
			s = "failed"
		}
		checks = append(checks, map[string]string{"name": n, "status": s, "detail": n + " detail"})
	}
	raw, _ := json.Marshal(map[string]any{"status": status, "ready": status == "ready",
		"pr": map[string]any{"head_sha": head, "base_branch": base}, "checks": checks})
	return string(raw)
}

func (m *mergeEnv) tick() {
	m.loop.Tick(context.Background())
}

// later moves the clock past the step's schedule and ticks.
func (m *mergeEnv) later(d time.Duration) {
	m.clock = m.clock.Add(d)
	m.tick()
}

func (m *mergeEnv) record() *mergeRecord {
	return readTurnState(m.home).Merges[testAttempt]
}

func (m *mergeEnv) merges() []string {
	return m.f.Pull(1).Merged
}

// escalations are the merge escalations raised: their keys.
func (m *mergeEnv) escalations() []string {
	var keys []string
	for _, c := range m.host.opCalls("escalate") {
		var in struct {
			Category string `json:"category"`
		}
		_ = json.Unmarshal(c.Body, &in)
		if in.Category == "merge" {
			keys = append(keys, c.Key)
		}
	}
	return keys
}

// Row 1: an ordinary pull request with both reviews READY and CI green is
// merged by squash at the head read, with the coordinator's credential,
// no model turn and no person; a later tick neither merges again nor
// escalates.
func TestMergeOrdinary(t *testing.T) {
	for _, kind := range []forge.Kind{forge.GitHub, forge.Gitea} {
		t.Run(string(kind), func(t *testing.T) {
			m := newMergeEnv(t, kind)
			var atTheCall *mergeRecord
			m.f.SetPull(1, func(p *fakeforge.Pull) {
				p.OnMerge = func(*fakeforge.Pull) { atTheCall = readTurnState(m.home).Merges[testAttempt] }
			})
			m.tick()
			if atTheCall == nil || atTheCall.Stage != mergeRequesting || atTheCall.Head != fakeforge.HeadCommit ||
				atTheCall.Requests != 1 {
				t.Fatalf("the record on disk when the merge was asked: %+v", atTheCall)
			}
			if got := m.merges(); len(got) != 1 || !strings.HasSuffix(got[0], " "+fakeforge.HeadCommit) ||
				!strings.HasPrefix(got[0], "squash ") {
				t.Fatalf("merges: %v", got)
			}
			r := m.record()
			if r == nil || r.Stage != mergeMerged || r.By != mergedByProduct || r.MergedBy != fakeforge.Merger ||
				r.MergeCommit == "" || r.Head != fakeforge.HeadCommit {
				t.Fatalf("record: %+v", r)
			}
			if len(m.specs) != 0 || len(m.escalations()) != 0 {
				t.Errorf("turns %d, escalations %v", len(m.specs), m.escalations())
			}
			m.later(10 * time.Minute)
			if len(m.merges()) != 1 || len(m.escalations()) != 0 {
				t.Errorf("a second look: merges %v, escalations %v", m.merges(), m.escalations())
			}
			var call struct {
				Args []string `json:"args"`
			}
			raw, _ := os.ReadFile(filepath.Join(m.home, "gates-call.json"))
			_ = json.Unmarshal(raw, &call)
			if !slices.Contains(call.Args, "gates") || !slices.Contains(call.Args, m.pull) {
				t.Errorf("gates' arguments: %v", call.Args)
			}
			// Explicit authors on every kind: the local review is the
			// worker's or the home's, the external one only the reviewer's.
			for _, a := range []string{"local=" + fakeforge.Author, "local=" + fakeforge.Merger, "external=hands-bot"} {
				if !slices.Contains(call.Args, a) {
					t.Errorf("gates' review authors lack %s: %v", a, call.Args)
				}
			}
			for _, a := range call.Args {
				if strings.HasPrefix(a, "external=") && a != "external=hands-bot" {
					t.Errorf("another external author: %v", call.Args)
				}
			}
		})
	}
}

// The rows that leave the pull request for a person: no merge call, and
// exactly one escalation for the attempt, the head and the reason, which a
// second look does not repeat.
func TestMergeLeftForAPerson(t *testing.T) {
	h := fakeforge.HeadCommit
	// reasons are what a row's escalation must say, beyond its code.
	reasons := map[string]string{
		"7 a sensitive path":                                     "internal/store/schema.sql",
		"1 no external reviewer configured":                      "external_reviewer is empty (join --reviewer",
		"1 the external reviewer is the worker's account":        "is an account of this team",
		"1 the external reviewer is the home's account":          "is an account of this team",
		"14 a partial install: the record lists other skills":    "does not list forge-gates",
		"14 a record without a skills list":                      "does not list forge-gates",
		"20 a read binding":                                      `with access "read", not write`,
		"20 another repository, its pull request unreadable":     "is not a pull request of the repository",
		"20 another repository, its pull request already merged": "is not a pull request of the repository",
		"9o the changed files not read":                          "the decision could not be made",
		"14 an old checker":                                      `"1.49.2"; 1.50.0 or later is needed`,
		"14 no version record":                                   "no readable version record; ai-skills 1.50.0 or later is needed",
	}
	rows := []struct {
		name  string
		setup func(m *mergeEnv)
		code  string
	}{
		{"2 reviews not READY", func(m *mergeEnv) { m.gates(3, gatesDoc("not_ready", h, "main", "reviews")) }, "reviews"},
		{"4 owner risk", func(m *mergeEnv) { m.gates(5, gatesDoc("person_merge_only", h, "main")) }, "owner_risk"},
		{"5b CI red", func(m *mergeEnv) { m.gates(3, gatesDoc("not_ready", h, "main", "ci")) }, "ci"},
		{"6 draft", func(m *mergeEnv) { m.gates(3, gatesDoc("not_ready", h, "main", "draft")) }, "draft"},
		{"7 a sensitive path", func(m *mergeEnv) {
			m.f.SetPull(1, func(p *fakeforge.Pull) {
				p.Files = []fakeforge.File{{Path: "internal/store/schema.sql", Status: "modified"}}
			})
		}, "sensitive"},
		{"8 no list", func(m *mergeEnv) { m.f.SetEntry("main", ".aicrew/sensitive-paths", fakeforge.ModeLink, "x") }, "sensitive"},
		{"9 a release", func(m *mergeEnv) {
			m.f.SetFile("main", "CHANGELOG.md", "# Changelog\n")
			m.f.SetFile(fakeforge.HeadCommit, "CHANGELOG.md", "# Changelog\n\n## [1.0.0] - 2026-12-09\n")
			m.f.SetPull(1, func(p *fakeforge.Pull) {
				p.Files = []fakeforge.File{{Path: "CHANGELOG.md", Status: "modified"}}
			})
		}, "release"},
		{"13 another author", func(m *mergeEnv) { m.f.SetPull(1, func(p *fakeforge.Pull) { p.Author = "someone-else" }) }, "author"},
		{"13 the worker has no account", func(m *mergeEnv) { m.host.members = json.RawMessage(`{"members":[]}`) }, "author"},
		{"14 no checker", func(m *mergeEnv) {
			os.Remove(filepath.Join(m.home, ".claude", "skills", filepath.FromSlash(gatesScript)))
		}, "checker"},
		{"14 an old checker", func(m *mergeEnv) { m.skills("1.49.2") }, "checker"},
		{"14 a partial install: the record lists other skills", func(m *mergeEnv) {
			m.record_(`{"version":"1.50.3","skills":["oh-code-review","verify-delivery"]}`)
		}, "checker"},
		{"14 a record without a skills list", func(m *mergeEnv) { m.record_(`{"version":"1.50.3"}`) }, "checker"},
		{"14 no version record", func(m *mergeEnv) { os.Remove(filepath.Join(m.home, ".claude", "skills", ".ai-skills.json")) },
			"checker"},
		{"14 an answer that does not parse", func(m *mergeEnv) { m.gates(0, "ready") }, "checker"},
		{"14 an exit code the status does not have", func(m *mergeEnv) { m.gates(0, gatesDoc("not_ready", h, "main")) },
			"checker"},
		{"14 a ready answer without a full head", func(m *mergeEnv) { m.gates(0, gatesDoc("ready", h[:12], "main")) },
			"checker"},
		{"14 a ready answer without a base", func(m *mergeEnv) { m.gates(0, gatesDoc("ready", h, "")) }, "checker"},
		{"16 another base", func(m *mergeEnv) {
			m.f.SetPull(1, func(p *fakeforge.Pull) { p.Base = "release" })
			m.f.SetFile("release", ".aicrew/sensitive-paths", testList)
			m.gates(0, gatesDoc("ready", h, "release"))
		}, "base"},
		{"16 gates and the forge name other bases", func(m *mergeEnv) { m.gates(0, gatesDoc("ready", h, "develop")) }, "base"},
		{"16 the default branch's key in another spelling", func(m *mergeEnv) { m.f.RepoAnswer = `{"Default_Branch":"main"}` },
			"base"},
		{"16 the pull request targets another branch than gates names", func(m *mergeEnv) {
			m.f.SetPull(1, func(p *fakeforge.Pull) { p.Base = "release" })
			m.f.SetFile("release", ".aicrew/sensitive-paths", testList)
		}, "base"},
		{"1 no external reviewer configured", func(m *mergeEnv) { m.reviewer("") }, "reviewer"},
		{"1 the external reviewer is the worker's account", func(m *mergeEnv) { m.reviewer(fakeforge.Author) }, "reviewer"},
		{"1 the external reviewer is the home's account", func(m *mergeEnv) { m.reviewer(strings.ToUpper(fakeforge.Merger)) },
			"reviewer"},
		{"21 a stop asked after the accept", func(m *mergeEnv) {
			if err := noteStop(m.home, testAttempt, m.clock); err != nil {
				m.t.Fatal(err)
			}
		}, "stopped"},
		{"21 the stops' record unreadable", func(m *mergeEnv) {
			os.MkdirAll(filepath.Join(m.home, "state"), 0o700)
			os.WriteFile(filepath.Join(m.home, filepath.FromSlash(StopsFile)), []byte("{"), 0o600)
		}, "stopped"},
		{"20 another repository", func(m *mergeEnv) {
			_ = json.Unmarshal([]byte(`[{"hub_id":"hub","project_id":"proj","repository":{"kind":"github",`+
				`"url":"https://`+m.f.Host+`/team/other.git","access":"write"}}]`), &m.host.projects)
		}, "repository"},
		{"20 a read binding", func(m *mergeEnv) { m.host.projects[0].Repository.Access = "read" }, "repository"},
		{"20 a binding without access", func(m *mergeEnv) { m.host.projects[0].Repository.Access = "" }, "repository"},
		{"20 another repository, its pull request unreadable", func(m *mergeEnv) {
			_ = json.Unmarshal([]byte(`[{"hub_id":"hub","project_id":"proj","repository":{"kind":"github",`+
				`"url":"https://`+m.f.Host+`/team/other.git","access":"write"}}]`), &m.host.projects)
			m.host.open.Attempts[0].LatestResult.Ref = strings.Replace(m.pull, "/pull/1", "/pull/99", 1)
		}, "repository"},
		{"20 another repository, its pull request already merged", func(m *mergeEnv) {
			_ = json.Unmarshal([]byte(`[{"hub_id":"hub","project_id":"proj","repository":{"kind":"github",`+
				`"url":"https://`+m.f.Host+`/team/other.git","access":"write"}}]`), &m.host.projects)
			m.f.SetPull(1, func(p *fakeforge.Pull) { p.State, p.MergedBy = "merged", "a-person" })
		}, "repository"},
		{"9o the changed files not read", func(m *mergeEnv) {
			m.hookForge(func(r *http.Request) error {
				if strings.HasSuffix(r.URL.Path, "/files") {
					return errors.New("the files are not served")
				}
				return nil
			})
		}, "sensitive"},
		{"20 another project", func(m *mergeEnv) {
			m.host.open.Attempts[0].Task.ProjectID = "elsewhere"
		}, "repository"},
		{"20 a reference that does not parse", func(m *mergeEnv) {
			m.host.open.Attempts[0].LatestResult.Ref = m.pull + "?x=1"
		}, "repository"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			m := newMergeEnv(t, forge.GitHub)
			row.setup(m)
			m.tick()
			if len(m.merges()) != 0 {
				t.Fatalf("merged: %v", m.merges())
			}
			r := m.record()
			if r == nil || r.Stage != mergeLeft || r.Code != row.code || !r.Raised || !strings.Contains(r.Reason, reasons[row.name]) {
				t.Fatalf("record: %+v", r)
			}
			keys := m.escalations()
			if len(keys) != 1 || !strings.HasPrefix(keys[0], "merge:"+testAttempt+":") ||
				!strings.HasSuffix(keys[0], ":"+row.code) {
				t.Fatalf("escalations: %v", keys)
			}
			m.later(10 * time.Minute)
			if len(m.merges()) != 0 || len(m.escalations()) != 1 {
				t.Errorf("a second look: merges %v, escalations %v", m.merges(), m.escalations())
			}
		})
	}
}

// Row 19: a forge kind on which the reproducers were not observed is left
// for a person.
func TestMergeUnobservedKind(t *testing.T) {
	m := newMergeEnv(t, forge.GitLab)
	m.tick()
	if r := m.record(); len(m.merges()) != 0 || r == nil || r.Code != "forge_kind" || len(m.escalations()) != 1 {
		t.Fatalf("merges %v, record %+v, escalations %v", m.merges(), r, m.escalations())
	}
}

// Rows 2w and 5a: a pending check, or the external review in progress,
// waits without a message; after a day it is left with one escalation.
func TestMergeWaitsADay(t *testing.T) {
	h := fakeforge.HeadCommit
	for _, row := range []struct {
		name  string
		setup func(m *mergeEnv)
	}{
		{"5a CI running", func(m *mergeEnv) { m.gates(4, gatesDoc("pending", h, "main")) }},
		{"5a a forge that did not answer the check", func(m *mergeEnv) {
			m.gates(4, `{"status":"pending","ready":false,"checks":[{"name":"state","status":"pending"}]}`)
		}},
		{"2w the external review in progress", func(m *mergeEnv) {
			m.gates(3, gatesDoc("not_ready", h, "main", "reviews"))
			m.f.SetPull(1, func(p *fakeforge.Pull) { p.Labels = []string{reviewingLabel} })
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			m := newMergeEnv(t, forge.GitHub)
			row.setup(m)
			m.tick()
			for range 5 {
				m.later(time.Hour)
			}
			if r := m.record(); r == nil || r.Stage != mergeWaiting || len(m.escalations()) != 0 || len(m.merges()) != 0 {
				t.Fatalf("waiting: record %+v, escalations %v", r, m.escalations())
			}
			m.later(20 * time.Hour)
			if r := m.record(); r == nil || r.Code != "waiting" || len(m.escalations()) != 1 || len(m.merges()) != 0 {
				t.Fatalf("after a day: record %+v, escalations %v", r, m.escalations())
			}
		})
	}
}

// Row 3: a ready answer carried over from an older head is a ready answer
// at the current head.
func TestMergeCarriedReview(t *testing.T) {
	m := newMergeEnv(t, forge.GitHub)
	doc := strings.Replace(gatesDoc("ready", fakeforge.HeadCommit, "main"), `"checks":[`,
		`"checks":[{"name":"reviews_note","status":"passed","detail":"carried_from 0123"},`, 1)
	m.gates(0, doc)
	m.tick()
	if len(m.merges()) != 1 {
		t.Fatalf("merges: %v", m.merges())
	}
}

// Row 10: the head moves as the merge request arrives: the forge refuses
// it with nothing merged, the step reads the pull request back, records no
// merge, and the new head starts afresh (its reviews are stale).
func TestMergeHeadMovedAtTheRequest(t *testing.T) {
	m := newMergeEnv(t, forge.GitHub)
	moved := "0123456789abcdef0123456789abcdef01234567"
	m.f.SetPull(1, func(p *fakeforge.Pull) { p.OnMerge = func(p *fakeforge.Pull) { p.HeadSHA = moved } })
	m.tick()
	if len(m.merges()) != 0 {
		t.Fatalf("merged: %v", m.merges())
	}
	r := m.record()
	if r == nil || r.Stage == mergeMerged || r.Stage == mergeRequesting || r.MovedFrom != fakeforge.HeadCommit ||
		len(m.escalations()) != 0 {
		t.Fatalf("record %+v, escalations %v", r, m.escalations())
	}
	m.f.SetPull(1, func(p *fakeforge.Pull) { p.OnMerge = nil })
	m.gates(3, gatesDoc("not_ready", moved, "main", "reviews"))
	m.later(10 * time.Minute)
	if r := m.record(); len(m.merges()) != 0 || r.Code != "reviews" || r.Head != moved {
		t.Fatalf("the new head: merges %v, record %+v", m.merges(), r)
	}
}

// Row 17: gates and the decision answer for different heads: no merge, no
// message, and the third such read in a row is left for a person.
func TestMergeHeadsDiffer(t *testing.T) {
	m := newMergeEnv(t, forge.GitHub)
	m.gates(0, gatesDoc("ready", "0123456789abcdef0123456789abcdef01234567", "main"))
	m.tick()
	m.later(10 * time.Minute)
	if r := m.record(); len(m.merges()) != 0 || len(m.escalations()) != 0 || r.Stage != mergeWaiting || r.Moves != 2 {
		t.Fatalf("two reads: merges %v, record %+v", m.merges(), r)
	}
	m.later(10 * time.Minute)
	if r := m.record(); len(m.merges()) != 0 || r.Code != "head_moving" || len(m.escalations()) != 1 {
		t.Fatalf("the third read: record %+v, escalations %v", r, m.escalations())
	}
}

// Row 11: a merge answered without a merge (the forge accepted it and left
// the pull request open) is read back before anything else; the next look
// reads again and asks once more; a second failure leaves it for a person.
// No two merge calls are sent without a read of the pull request between
// them.
func TestMergeFailedTwice(t *testing.T) {
	m := newMergeEnv(t, forge.GitHub)
	m.f.SetPull(1, func(p *fakeforge.Pull) { p.MergeLater = true })
	m.tick()
	if r := m.record(); r == nil || r.Stage != mergeRequesting || r.Requests != 1 || len(m.escalations()) != 0 {
		t.Fatalf("after the first call: %+v", r)
	}
	m.later(10 * time.Minute)
	m.later(10 * time.Minute)
	r := m.record()
	if r == nil || r.Code != "merge_failed" || r.Requests != 2 || len(m.escalations()) != 1 {
		t.Fatalf("after the second call: %+v, escalations %v", r, m.escalations())
	}
	lastMerge := -1
	for i, req := range m.f.Requests {
		if strings.HasSuffix(req, "/merge") {
			if lastMerge >= 0 {
				read := false
				for _, between := range m.f.Requests[lastMerge+1 : i] {
					read = read || (strings.HasPrefix(between, "GET ") && strings.HasSuffix(between, "/pulls/1"))
				}
				if !read {
					t.Errorf("two merge calls without a read between them: %v", m.f.Requests[lastMerge:i+1])
				}
			}
			lastMerge = i
		}
	}
	m.later(10 * time.Minute)
	if n := strings.Count(strings.Join(m.f.Requests, "\n"), "/merge"); n != 2 {
		t.Errorf("merge calls: %d", n)
	}
}

// Row 12: a pull request a person merged already is recorded as merged by
// another account, never as the product's, with no merge call and no
// escalation.
func TestMergeAlreadyMerged(t *testing.T) {
	m := newMergeEnv(t, forge.GitHub)
	m.f.SetPull(1, func(p *fakeforge.Pull) { p.State, p.MergedBy = "merged", "a-person" })
	m.tick()
	r := m.record()
	if len(m.merges()) != 0 || r == nil || r.Stage != mergeMerged || r.By != mergedByOther || len(m.escalations()) != 0 {
		t.Fatalf("merges %v, record %+v, escalations %v", m.merges(), r, m.escalations())
	}
	if strings.Contains(strings.Join(m.f.Requests, "\n"), "/merge") {
		t.Errorf("a merge call: %v", m.f.Requests)
	}
	// The members share one account: a merge by it that the step did not
	// ask for is still not the product's.
	m = newMergeEnv(t, forge.GitHub)
	m.f.SetPull(1, func(p *fakeforge.Pull) { p.State, p.MergedBy = "merged", fakeforge.Merger })
	m.tick()
	if r := m.record(); r == nil || r.By != mergedByOther {
		t.Fatalf("a merge by the home's account without a request: %+v", r)
	}
}

// Row 18: the launcher restarted after it recorded a merge request. With
// the forge showing the merge, the record is completed from the read and no
// second call is sent; with the pull request still open at the head, the
// read comes first and one more call follows.
func TestMergeRestartAfterTheRequest(t *testing.T) {
	requesting := func(m *mergeEnv) {
		st := readTurnState(m.home)
		st.Merges = map[string]*mergeRecord{testAttempt: {Pull: m.pull, ResultSeq: 2, Task: m.host.open.Attempts[0].Task,
			Worker: "worker-1", Head: fakeforge.HeadCommit, Stage: mergeRequesting, Requests: 1, Since: m.clock}}
		if err := writeTurnState(m.home, st); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("merged before the restart", func(t *testing.T) {
		m := newMergeEnv(t, forge.GitHub)
		requesting(m)
		m.f.SetPull(1, func(p *fakeforge.Pull) { p.State, p.MergedBy = "merged", fakeforge.Merger })
		m.tick()
		r := m.record()
		if r.Stage != mergeMerged || r.By != mergedByProduct || strings.Contains(strings.Join(m.f.Requests, "\n"), "/merge") {
			t.Fatalf("record %+v, requests %v", r, m.f.Requests)
		}
	})
	t.Run("still open", func(t *testing.T) {
		m := newMergeEnv(t, forge.GitHub)
		requesting(m)
		n := len(m.f.Requests)
		m.tick()
		r := m.record()
		if r.Stage != mergeMerged || r.Requests != 2 || len(m.merges()) != 1 {
			t.Fatalf("record %+v, merges %v", r, m.merges())
		}
		if !strings.HasPrefix(m.f.Requests[n], "GET ") || !strings.HasSuffix(m.f.Requests[n], "/pulls/1") {
			t.Errorf("the first request after the restart: %v", m.f.Requests[n:])
		}
	})
	t.Run("after the second call, still open", func(t *testing.T) {
		m := newMergeEnv(t, forge.GitHub)
		requesting(m)
		st := readTurnState(m.home)
		st.Merges[testAttempt].Requests = 2
		writeTurnState(m.home, st)
		m.tick()
		r := m.record()
		if r.Code != "merge_failed" || len(m.merges()) != 0 || len(m.escalations()) != 1 ||
			strings.Contains(strings.Join(m.f.Requests, "\n"), "/merge") {
			t.Fatalf("record %+v, requests %v", r, m.f.Requests)
		}
	})
	t.Run("a left record raised again with its key, in the shape before the result was in it", func(t *testing.T) {
		m := newMergeEnv(t, forge.GitHub)
		st := readTurnState(m.home)
		st.Merges = map[string]*mergeRecord{testAttempt: {Pull: m.pull, ResultSeq: 2, Task: m.host.open.Attempts[0].Task,
			Head: fakeforge.HeadCommit, Stage: mergeLeft, Code: "ci", Key: "merge:att-1:" + fakeforge.HeadCommit + ":ci",
			Since: m.clock}}
		writeTurnState(m.home, st)
		m.tick()
		if keys := m.escalations(); len(keys) != 1 || keys[0] != "merge:att-1:"+fakeforge.HeadCommit+":ci" ||
			len(m.merges()) != 0 {
			t.Fatalf("escalations %v, merges %v", keys, m.merges())
		}
	})
}

// An escalation that did not reach aicrewd is raised again at the next
// look, under the same key.
func TestMergeEscalationRetried(t *testing.T) {
	m := newMergeEnv(t, forge.GitHub)
	m.gates(3, gatesDoc("not_ready", fakeforge.HeadCommit, "main", "ci"))
	m.host.refuse = map[string]*StepError{"escalate": {Code: "unavailable", Message: "down"}}
	m.tick()
	if r := m.record(); r.Stage != mergeLeft || r.Raised {
		t.Fatalf("record: %+v", r)
	}
	m.host.refuse = nil
	m.later(10 * time.Minute)
	r := m.record()
	keys := m.escalations()
	if !r.Raised || len(keys) < 2 || keys[0] != keys[len(keys)-1] {
		t.Fatalf("record %+v, keys %v", r, keys)
	}
}

// Row 15: a worker's launcher never runs the merge step.
func TestMergeNotAWorkers(t *testing.T) {
	m := newMergeEnv(t, forge.GitHub)
	m.host.role = "worker"
	m.tick()
	if len(m.merges()) != 0 || m.record() != nil || len(m.f.Requests) > 1 {
		t.Fatalf("a worker's tick: merges %v, record %+v, requests %v", m.merges(), m.record(), m.f.Requests)
	}
}

// The step reads on its schedule: a tick before the next read sends no
// request to the forge, and a turn since the last read brings it forward.
func TestMergeSchedule(t *testing.T) {
	m := newMergeEnv(t, forge.GitHub)
	m.gates(4, gatesDoc("pending", fakeforge.HeadCommit, "main"))
	m.tick()
	n := len(m.f.Requests)
	m.later(time.Minute)
	if len(m.f.Requests) != n {
		t.Errorf("a tick within the schedule read the forge: %v", m.f.Requests[n:])
	}
	m.later(5 * time.Minute)
	if len(m.f.Requests) == n {
		t.Error("the schedule's read did not come")
	}
}

// parsePullURL takes only a pull request URL of the dialect.
func TestParsePullURL(t *testing.T) {
	for _, tc := range []struct {
		u    string
		kind forge.Kind
		path string
		n    int64
	}{
		{"https://github.com/o/r/pull/7", forge.GitHub, "o/r", 7},
		{"https://git.example.org/o/r/pulls/12", forge.Gitea, "o/r", 12},
		{"https://gitlab.example.org/g/s/r/-/merge_requests/3", forge.GitLab, "g/s/r", 3},
		{"https://github.com/o/r/pulls/7", forge.GitHub, "", 0},
		{"https://git.example.org/o/r/pull/12", forge.Gitea, "", 0},
		{"http://github.com/o/r/pull/7", forge.GitHub, "", 0},
		{"https://github.com/o/r/pull/7?x", forge.GitHub, "", 0},
		{"https://github.com/o/r/pull/7#x", forge.GitHub, "", 0},
		{"https://u@github.com/o/r/pull/7", forge.GitHub, "", 0},
		{"https://github.com/o/r/pull/07", forge.GitHub, "", 0},
		{"https://github.com/o/../pull/7", forge.GitHub, "", 0},
		{"https://github.com/o/r/x/pull/7", forge.GitHub, "", 0},
		{"https://github.com/o/r/pull/7/files", forge.GitHub, "", 0},
	} {
		p, n, err := parsePullURL(tc.u, tc.kind)
		if (err == nil) != (tc.path != "") || p != tc.path || n != tc.n {
			t.Errorf("%s: %q %d %v", tc.u, p, n, err)
		}
	}
}

// Only the merge step changes the merge records: the other writers of the
// turn state write them back unchanged.
func TestMergeRecordOnlyWrittenByTheStep(t *testing.T) {
	m := newMergeEnv(t, forge.GitHub)
	m.gates(3, gatesDoc("not_ready", fakeforge.HeadCommit, "main", "ci"))
	m.tick()
	before, _ := json.Marshal(m.record())
	m.loop.Forge = &forge.Client{HTTP: m.f.Client}
	m.host.open = OpenAttempts{Attempts: m.host.open.Attempts}
	m.host.inbox = []inboxMessage{mergedMessage("m1", testAttempt)}
	m.host.pending = []PendingMessage{{ID: "m1", Seq: 1, Kind: "action.needed", AttemptID: testAttempt}}
	setScript(t, m.loopEnv, fakeVerify{Exit: 4, Stdout: verdictPending})
	m.clock = m.clock.Add(time.Minute)
	m.tick()
	after, _ := json.Marshal(m.record())
	if string(before) != string(after) {
		t.Errorf("another writer changed the record:\n%s\n%s", before, after)
	}
}

// Criterion 2's whole path in one coordinator: the launcher merges the
// accepted attempt's ordinary pull request with no turn, aicrewd's message
// that it was merged arrives, and the delivery check confirms it as it does
// for a person's merge.
func TestMergeThenDelivery(t *testing.T) {
	m := newMergeEnv(t, forge.Gitea)
	m.tick()
	if len(m.merges()) != 1 {
		t.Fatalf("merges: %v", m.merges())
	}
	msg := mergedMessage("m1", testAttempt)
	msg.Action.Subjects[0].Pull = &briefPull{Pull: 1, URL: m.pull, State: "merged"}
	m.host.inbox = []inboxMessage{msg}
	m.host.pending = []PendingMessage{{ID: "m1", Seq: msg.Seq, Kind: "action.needed", AttemptID: testAttempt}}
	setScript(t, m.loopEnv, fakeVerify{Exit: 0, Stdout: verdictConfirmed})
	m.later(time.Minute)
	confirms := m.host.opCalls("confirm-delivery")
	if len(confirms) != 1 || confirms[0].AttemptID != testAttempt {
		t.Fatalf("confirm steps: %+v", confirms)
	}
	if len(m.specs) != 0 || len(m.escalations()) != 0 || len(m.merges()) != 1 {
		t.Errorf("turns %d, escalations %v, merges %v", len(m.specs), m.escalations(), m.merges())
	}
}

// Finding 2 of the break-it pass: a merge call whose answer was not a merge,
// then the attempt sent back (or its result replaced) before the next look.
// The record is only read back: no second merge call, and nothing merged.
func TestMergeRequestingNoLongerAccepted(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(m *mergeEnv)
	}{
		{"sent back", func(m *mergeEnv) { m.host.open.Attempts[0].Phase = "rework" }},
		{"left the open attempts", func(m *mergeEnv) { m.host.open.Attempts = nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMergeEnv(t, forge.Gitea)
			m.f.SetPull(1, func(p *fakeforge.Pull) { p.MergeLater = true })
			m.tick()
			if r := m.record(); r == nil || r.Stage != mergeRequesting {
				t.Fatalf("after the first call: %+v", r)
			}
			m.f.SetPull(1, func(p *fakeforge.Pull) { p.MergeLater = false })
			c.change(m)
			m.later(10 * time.Minute)
			m.later(10 * time.Minute)
			if n := strings.Count(strings.Join(m.f.Requests, "\n"), "/merge"); n != 1 || len(m.merges()) != 0 {
				t.Fatalf("merge calls %d, merged %v", n, m.merges())
			}
			if r := m.record(); r != nil {
				t.Errorf("the record was kept: %+v", r)
			}
		})
	}
	// The result replaced by a newer one the coordinator accepted: the old
	// record makes no call of its own; the new result is evaluated afresh
	// and merged by the step for it, with a read between the two calls.
	t.Run("result replaced", func(t *testing.T) {
		m := newMergeEnv(t, forge.Gitea)
		m.f.SetPull(1, func(p *fakeforge.Pull) { p.MergeLater = true })
		m.tick()
		m.f.SetPull(1, func(p *fakeforge.Pull) { p.MergeLater = false })
		m.host.open.Attempts[0].LatestResult = &LatestResult{ResultSeq: 3, Kind: "pull_request", Ref: m.pull}
		m.later(10 * time.Minute)
		r := m.record()
		if r == nil || r.ResultSeq != 3 || r.Stage != mergeMerged || r.By != mergedByProduct || r.Requests != 1 {
			t.Fatalf("the new result's record: %+v", r)
		}
		if n := strings.Count(strings.Join(m.f.Requests, "\n"), "/merge"); n != 2 {
			t.Errorf("merge calls: %d", n)
		}
	})
	// The forge merged the first call after all: the read-back records it.
	m := newMergeEnv(t, forge.Gitea)
	m.f.SetPull(1, func(p *fakeforge.Pull) { p.MergeLater = true })
	m.tick()
	m.f.SetPull(1, func(p *fakeforge.Pull) { p.MergeLater, p.State, p.MergedBy = false, "merged", fakeforge.Merger })
	m.host.open.Attempts[0].Phase = "rework"
	m.later(10 * time.Minute)
	if r := m.record(); r == nil || r.Stage != mergeMerged || r.By != mergedByProduct {
		t.Fatalf("the read-back of a merge done: %+v", r)
	}
}

// The step server notes a stop before it asks for it, and keeps the note
// whatever aicrewd answers.
func TestStopNotedBeforeTheStep(t *testing.T) {
	home := t.TempDir()
	if err := noteStop(home, "att-9", time.Now()); err != nil {
		t.Fatal(err)
	}
	stops, err := readStops(home)
	if err != nil || stops["att-9"].IsZero() {
		t.Fatalf("stops %v, %v", stops, err)
	}
	os.WriteFile(filepath.Join(home, filepath.FromSlash(StopsFile)), []byte("{"), 0o600)
	if _, err := readStops(home); err == nil {
		t.Error("an unreadable record read as none")
	}
	if err := noteStop(home, "att-10", time.Now()); err == nil {
		t.Error("a note over an unreadable record")
	}
}

// Return 1, B2: the pull request is retargeted after the decision. The
// forge's read before the call names the new base: no merge call, and the
// next look leaves it with base.
func TestMergeRetargetedAfterTheDecision(t *testing.T) {
	m := newMergeEnv(t, forge.GitHub)
	m.f.SetFile("release", ".aicrew/sensitive-paths", testList)
	m.hookForge(func(r *http.Request) error {
		if strings.Contains(r.URL.Path, "/git/blobs/") {
			m.f.SetPull(1, func(p *fakeforge.Pull) { p.Base = "release" })
		}
		return nil
	})
	m.tick()
	if strings.Contains(strings.Join(m.f.Requests, "\n"), "/merge") || len(m.merges()) != 0 {
		t.Fatalf("a merge call into a retargeted pull request: %v", m.f.Requests)
	}
	m.later(10 * time.Minute)
	if r := m.record(); r == nil || r.Code != "base" || len(m.merges()) != 0 || len(m.escalations()) != 1 {
		t.Fatalf("the next look: %+v, escalations %v", r, m.escalations())
	}
}

// Return 1, B3: the attempt is sent back during the look: the open
// attempts read again before the call show it, and no call is made.
func TestMergeAcceptanceReadAgainBeforeTheCall(t *testing.T) {
	m := newMergeEnv(t, forge.GitHub)
	m.host.openHook = func(n int) {
		if n == 2 {
			m.host.open.Attempts[0].Phase = "rework"
		}
	}
	m.tick()
	if m.host.openReads < 2 || strings.Contains(strings.Join(m.f.Requests, "\n"), "/merge") || len(m.merges()) != 0 {
		t.Fatalf("reads %d, requests %v", m.host.openReads, m.f.Requests)
	}
	// Still accepted at the second read: the call is made.
	m = newMergeEnv(t, forge.GitHub)
	m.tick()
	if m.host.openReads < 2 || len(m.merges()) != 1 {
		t.Fatalf("reads %d, merges %v", m.host.openReads, m.merges())
	}
}

// Return 1, B4: a left record is final for its result however long the
// result stays accepted: at day eight, with CI recovered, no merge and no
// second escalation.
func TestMergeLeftRecordKept(t *testing.T) {
	m := newMergeEnv(t, forge.GitHub)
	m.gates(3, gatesDoc("not_ready", fakeforge.HeadCommit, "main", "ci"))
	m.tick()
	if r := m.record(); r == nil || r.Code != "ci" || len(m.escalations()) != 1 {
		t.Fatalf("left: %+v", r)
	}
	m.gates(0, gatesDoc("ready", fakeforge.HeadCommit, "main"))
	for range 8 {
		m.later(24 * time.Hour)
	}
	if r := m.record(); r == nil || r.Code != "ci" || len(m.merges()) != 0 || len(m.escalations()) != 1 {
		t.Fatalf("day eight: %+v, merges %v, escalations %v", r, m.merges(), m.escalations())
	}
}

// The team's projects not read: nothing is left for a person, and the next
// look, with the projects read, merges.
func TestMergeProjectsNotRead(t *testing.T) {
	m := newMergeEnv(t, forge.GitHub)
	m.host.projectsErr = errors.New("aicrewd did not answer")
	m.tick()
	if r := m.record(); (r != nil && r.Stage == mergeLeft) || len(m.escalations()) != 0 || len(m.merges()) != 0 {
		t.Fatalf("after a failed read: %+v, escalations %v", r, m.escalations())
	}
	m.host.projectsErr = nil
	m.later(10 * time.Minute)
	if len(m.merges()) != 1 || len(m.escalations()) != 0 {
		t.Fatalf("the next look: merges %v, escalations %v", m.merges(), m.escalations())
	}
}

// Return 2: two accepted results of one attempt, the first one's escalation
// answered between them, each left for a person, give a second open
// escalation: before the read (the binding refuses) and after it at an
// unchanged head (CI red).
func TestMergeNewResultRaisesItsOwn(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(m *mergeEnv)
		code  string
	}{
		{"the binding refuses before the read", func(m *mergeEnv) { m.host.projects[0].Repository.Access = "read" },
			"repository"},
		{"CI red at an unchanged head", func(m *mergeEnv) {
			m.gates(3, gatesDoc("not_ready", fakeforge.HeadCommit, "main", "ci"))
		}, "ci"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMergeEnv(t, forge.GitHub)
			c.setup(m)
			m.tick()
			first := m.record()
			if first == nil || first.Code != c.code || len(m.host.openEsc) != 1 {
				t.Fatalf("the first result: %+v, open %v", first, m.host.openEsc)
			}
			// A person answers it, and the attempt comes back with result 3.
			m.host.mu.Lock()
			m.host.openEsc = nil
			m.host.open.Attempts[0].LatestResult.ResultSeq = 3
			m.host.mu.Unlock()
			m.later(10 * time.Minute)
			second := m.record()
			if second == nil || second.ResultSeq != 3 || second.Code != c.code || second.Key == first.Key ||
				second.Escalation == first.Escalation || len(m.host.openEsc) != 1 || len(m.merges()) != 0 {
				t.Fatalf("the second result: %+v (first key %s), open %v", second, first.Key, m.host.openEsc)
			}
			// Within one result, a repeat is still a replay.
			m.later(10 * time.Minute)
			if len(m.host.openEsc) != 1 || m.record().Key != second.Key {
				t.Fatalf("a repeat: open %v", m.host.openEsc)
			}
		})
	}
}
