package server

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/gatecheck"
	"github.com/BlackVS/aicrew/internal/store"
)

// The merge job's table (aicrew task 01a2607b-3504): its states by the
// events that meet them. The gate check's answer is stood in for (its own
// gates are held by the gate check's tests); the forge is a GitHub with
// pull request 7, and the bound check a record of what was set.

const (
	jobHead  = "3333333333333333333333333333333333333333"
	jobHead2 = "5555555555555555555555555555555555555555"
)

// jobForge is a GitHub at any host, as the hub's identity reads and merges
// pull request 7 of crew/project-example.
type jobForge struct {
	mu sync.Mutex
	// head is pull request 7's head; state is "open", "closed" or
	// "merged"; mergedBy who merged it; inBase whether head is in main.
	head, state, mergedBy string
	inBase                bool
	// merge says how a merge call is answered: "" merges, "refuse" is 405,
	// "lost" merges and answers 502, "check" merges only while green(head)
	// says the hub's check is green, as a required check does.
	merge  string
	green  func(head string) bool
	merges int
	reads  int // reads of pull request 7 by the hub's identity
	down   bool
	// compareDown makes the read of the head's place in the base fail,
	// repoDown the read of the repository's default branch.
	compareDown, repoDown bool
	after                 func() // runs once, after the next merge call
	requests              int    // every request the forge answered
	// base is pull request 7's base branch, "main" when "". other is pull
	// request 8, on another branch, merged by someone when "merged", absent
	// when "".
	base, other string
	reads8      int // reads of pull request 8
	inRelease   bool
	// outcomeReads counts the reads of the default branch and of the
	// comparison, which decide a read-back's outcome.
	outcomeReads int
}

func (f *jobForge) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	root := "/api/v3/repos/crew/project-example"
	f.requests++
	if f.down {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	if p := r.URL.Path; p == root || strings.HasPrefix(p, root+"/compare/") {
		f.outcomeReads++
	}
	switch p := r.URL.Path; {
	case p == "/api/v3/user":
		answer(map[string]any{"login": "crew-hub"})
	case p == root && f.repoDown:
		w.WriteHeader(http.StatusBadGateway)
	case p == root:
		answer(map[string]any{"default_branch": "main"})
	case p == "/api/v1/repos/crew/project-example/pulls/7":
		// The accept's read, on the fixture's Gitea binding.
		answer(map[string]any{"number": 7, "html_url": "https://git.example.test/crew/project-example/pulls/7",
			"title": "the change", "state": "open", "merged": false, "user": map[string]any{"login": "dev"},
			"head": map[string]any{"ref": "work/task-1", "sha": f.head}, "base": map[string]any{"ref": "main"}})
	case p == "/api/v1/user":
		answer(map[string]any{"login": "crew-hub"})
	case p == root+"/pulls/7" && r.Method == http.MethodGet:
		f.reads++
		st, merged := "open", false
		switch f.state {
		case "closed":
			st = "closed"
		case "merged":
			st, merged = "closed", true
		}
		v := map[string]any{"number": 7, "html_url": "https://git.example.test/crew/project-example/pull/7",
			"title": "the change", "state": st, "draft": false, "merged": merged, "user": map[string]any{"login": "dev"},
			"head": map[string]any{"ref": "work/task-1", "sha": f.head, "repo": map[string]any{"full_name": "crew/project-example"}},
			"base": map[string]any{"ref": first(f.base, "main")}}
		if merged {
			v["merged_by"] = map[string]any{"login": f.mergedBy}
			v["merge_commit_sha"] = strings.Repeat("9", 40)
		}
		answer(v)
	case p == root+"/pulls/8" && r.Method == http.MethodGet && f.other != "":
		f.reads8++
		answer(map[string]any{"number": 8, "html_url": "https://git.example.test/crew/project-example/pull/8",
			"title": "another change", "state": "closed", "draft": false, "merged": f.other == "merged",
			"user": map[string]any{"login": "dev"}, "merged_by": map[string]any{"login": "someone"},
			"merge_commit_sha": strings.Repeat("8", 40),
			"head":             map[string]any{"ref": "other-branch", "sha": jobHead2, "repo": map[string]any{"full_name": "crew/project-example"}},
			"base":             map[string]any{"ref": "main"}})
	case p == root+"/pulls/7/merge" && r.Method == http.MethodPut:
		f.merges++
		if f.after != nil {
			defer func() { a := f.after; f.after = nil; f.mu.Unlock(); a(); f.mu.Lock() }()
		}
		mode := f.merge
		if mode == "check" {
			mode = "refuse"
			if f.green(f.head) {
				mode = ""
			}
		}
		switch mode {
		case "refuse":
			w.WriteHeader(http.StatusMethodNotAllowed)
			w.Write([]byte(`{"message":"Required status check is expected"}`))
		case "lost":
			f.state, f.mergedBy = "merged", "crew-hub"
			w.WriteHeader(http.StatusBadGateway)
		default:
			f.state, f.mergedBy = "merged", "crew-hub"
			answer(map[string]any{"merged": true})
		}
	case strings.HasPrefix(p, root+"/compare/") && f.compareDown:
		w.WriteHeader(http.StatusBadGateway)
	case strings.HasPrefix(p, root+"/compare/"):
		// inBase is the head's place in main; inRelease in branch release.
		status := "ahead"
		if f.inBase && strings.HasPrefix(p, root+"/compare/main...") ||
			f.inRelease && strings.HasPrefix(p, root+"/compare/release...") {
			status = "behind"
		}
		answer(map[string]any{"status": status})
	default:
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"message":"Not Found"}`))
	}
}

// fakeBound records the hub's check by head.
type fakeBound struct {
	mu        sync.Mutex
	green     map[string]bool
	sets      []string
	withdrawn []string
	failSet   bool
	failDraw  bool
	// sticky is a withdrawal the forge answers without effect.
	sticky bool
	// onDraw runs at every withdrawal, before its answer.
	onDraw func()
}

func (b *fakeBound) Set(_ context.Context, _, _, _, head string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failSet {
		return errors.New("the forge refused the check")
	}
	b.green[head] = true
	b.sets = append(b.sets, head)
	return nil
}

func (b *fakeBound) Withdraw(_ context.Context, _, _, _, head string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.onDraw != nil {
		b.onDraw()
	}
	if b.failDraw {
		return errors.New("the forge did not answer")
	}
	if b.sticky {
		return nil
	}
	b.green[head] = false
	b.withdrawn = append(b.withdrawn, head)
	return nil
}

func (b *fakeBound) Green(_ context.Context, _, _, _, head string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.green[head], nil
}

func (b *fakeBound) isGreen(head string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.green[head]
}

// jobEnv is an accepted attempt on GitHub whose gate answer the test sets.
type jobEnv struct {
	*coordEnv
	f     *jobForge
	b     *fakeBound
	id    string
	seq   int64
	mu    sync.Mutex
	ans   gatecheck.Answer
	gerr  error
	onAsk func()
}

func (e *jobEnv) answer(word, head string, results ...gatecheck.Result) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ans = gatecheck.Answer{Repository: "crew/project-example", Number: 7, Head: head, Answer: word, Results: results}
}

func newJobEnv(t *testing.T, identity bool, opts ...Option) *jobEnv {
	t.Helper()
	f := &jobForge{head: jobHead, state: "open"}
	fs := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(fs.Close)
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, fs.Listener.Addr().String())
	}
	client := &forge.Client{HTTP: &http.Client{Transport: &http.Transport{DialContext: dial,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}}
	b := &fakeBound{green: map[string]bool{}}
	f.green = b.isGreen
	je := &jobEnv{f: f, b: b}
	gate := func(ctx context.Context, c store.Caller, id string) (gatecheck.Answer, store.Attempt, error) {
		je.mu.Lock()
		ans, err, on := je.ans, je.gerr, je.onAsk
		je.onAsk = nil
		je.mu.Unlock()
		if on != nil {
			on()
		}
		return ans, store.Attempt{}, err
	}
	e := setupCoordinationWith(t, true, append([]Option{WithGateForge(client), WithMergeEvery(0),
		WithBoundCheck(func(*forge.Client, int64) forge.BoundCheck { return b }),
		func(s *Server) { s.gateFn = gate }}, opts...)...)
	ctx := context.Background()
	id := e.runningOffer(t)
	if _, err := e.store.ObservePullWithToken(ctx, e.worker.token, store.PullObservation{Host: "git.example.test",
		Repository: "crew/project-example", Number: 7, URL: "https://git.example.test/crew/project-example/pull/7",
		State: "open", Head: "work/task-1", HeadCommit: jobHead, Checks: forge.ChecksNone, Baseline: true}); err != nil {
		t.Fatal(err)
	}
	seq := e.submit(t, id, "submit-1")
	e.setIdentity(t, "gitea", "git.example.test")
	if got := e.call(t, e.lead.token, AttemptsPath+"/"+id+"/review", "review-1",
		map[string]any{"result_seq": seq, "decision": "accept", "head": jobHead}); got.status != 200 {
		t.Fatalf("accept: %d %s", got.status, got.raw)
	}
	// The fixture's binding is Gitea; the job merges on GitHub only, so the
	// attempt is moved to the same repository on GitHub, and the identity
	// with it.
	db, err := sql.Open("sqlite", e.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `UPDATE attempts SET repository_kind = 'github',
		repository_url = 'https://git.example.test/crew/project-example' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	e.setIdentity(t, "github", "git.example.test")
	if !identity {
		if _, err := e.srv.ForgeIdentities().Remove(ctx, e.op, "remove-1", "project-example"); err != nil {
			t.Fatal(err)
		}
	}
	je.coordEnv, je.id, je.seq = e, id, seq
	return je
}

// job is the attempt's record after one tick.
func (e *jobEnv) tick(t *testing.T) store.MergeJob {
	t.Helper()
	e.srv.mergeTick(context.Background())
	return e.job(t)
}

func (e *jobEnv) job(t *testing.T) store.MergeJob {
	t.Helper()
	jobs, err := e.store.MergeJobs(context.Background(), store.ReconcilerCaller(), e.id)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		return store.MergeJob{}
	}
	return jobs[0]
}

func (e *jobEnv) merges() int {
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	return e.f.merges
}

// escalations are the team's open ones.
func (e *jobEnv) escalations(t *testing.T) []store.Escalation {
	t.Helper()
	list, err := e.store.ListEscalations(context.Background(), e.op, e.team.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// S1 to S6: merge at H sets the check, makes one call, reads it back and
// records the product's merge; the check needs no withdrawal then.
func TestMergeJobMerges(t *testing.T) {
	e := newJobEnv(t, true)
	e.answer(gatecheck.Merge, jobHead)
	j := e.tick(t)
	if j.State != store.MergeMerged || !j.ByProduct || j.MergedHow != store.MergedThroughPull || j.Calls != 1 ||
		j.CheckState != "" || e.merges() != 1 || len(e.b.sets) != 1 || e.b.sets[0] != jobHead {
		t.Fatalf("%+v, %d merge calls, sets %v", j, e.merges(), e.b.sets)
	}
	// Final: another tick asks nothing and changes nothing.
	e.stillFinal(t)
	if len(e.escalations(t)) != 0 {
		t.Fatalf("after the merge: %v", e.escalations(t))
	}
}

// Person: no check is set, no call is made, and one escalation names the
// gate's sentence; the record keeps reading, and a person's merge is
// recorded as another's.
func TestMergeJobLeavesForAPerson(t *testing.T) {
	e := newJobEnv(t, true)
	e.answer(gatecheck.Person, jobHead, gatecheck.Result{Gate: "G12 merge rule A", Value: gatecheck.Person,
		Text: "the pull request touches a sensitive surface"})
	j := e.tick(t)
	if j.State != store.MergeLeft || j.Code != "person" || j.EscalationID == "" || e.merges() != 0 || len(e.b.sets) != 0 {
		t.Fatalf("%+v", j)
	}
	list := e.escalations(t)
	if len(list) != 1 || !strings.Contains(list[0].Question, "G12 merge rule A: the pull request touches a sensitive surface") ||
		list[0].Category != "merge" || list[0].AttemptID != e.id {
		t.Fatalf("the escalation: %+v", list)
	}
	e.tick(t)
	if len(e.escalations(t)) != 1 {
		t.Fatal("a second escalation")
	}
	// Left is final for the product's merge: a later merge answer merges
	// nothing.
	e.answer(gatecheck.Merge, jobHead)
	if j := e.tick(t); j.State != store.MergeLeft || e.merges() != 0 || len(e.b.sets) != 0 {
		t.Fatalf("a merge answer after left: %+v, %d calls", j, e.merges())
	}
	// A merge by the hub's own account that the job never asked for is
	// not the product's.
	e.f.mu.Lock()
	e.f.state, e.f.mergedBy = "merged", "crew-hub"
	e.f.mu.Unlock()
	if j := e.tick(t); j.State != store.MergeMerged || j.ByProduct || j.MergedBy != "crew-hub" {
		t.Fatalf("a merge outside the job: %+v", j)
	}
	e.stillFinal(t)
}

// No forge identity: the gate's own G2 answers person in the product, and
// the job's escalation names what the operator sets when the answer is
// merge without one (the upgrade without its two steps).
func TestMergeJobNamesTheMissingIdentity(t *testing.T) {
	e := newJobEnv(t, false)
	e.answer(gatecheck.Merge, jobHead)
	j := e.tick(t)
	if j.State != store.MergeLeft || j.Code != "identity" || e.merges() != 0 {
		t.Fatalf("%+v", j)
	}
	if list := e.escalations(t); len(list) != 1 || !strings.Contains(list[0].Question, "aicrew forge-identity set") {
		t.Fatalf("the escalation: %+v", list)
	}
}

// A repository on another forge than GitHub is left for a person at once,
// before any gate is read: the gate check never answers merge there.
func TestMergeJobLeavesAnotherForge(t *testing.T) {
	e := newJobEnv(t, true)
	db, err := sql.Open("sqlite", e.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE attempts SET repository_kind = 'gitea' WHERE id = ?`, e.id); err != nil {
		t.Fatal(err)
	}
	asked := false
	e.mu.Lock()
	e.onAsk = func() { asked = true }
	e.mu.Unlock()
	e.answer(gatecheck.Merge, jobHead)
	j := e.tick(t)
	if j.State != store.MergeLeft || j.Code != "forge_kind" || asked || e.merges() != 0 || len(e.b.sets) != 0 {
		t.Fatalf("%+v, gate asked %v", j, asked)
	}
	list := e.escalations(t)
	if len(list) != 1 || !strings.Contains(list[0].Question, "merges only on GitHub") {
		t.Fatalf("the escalation: %+v", list)
	}
	// A numbered accept on Gitea is never read back: the delivery check
	// records a person's merge (aicrew task 01a287ca-a316).
	if j.PullNumber == 0 {
		t.Fatalf("the fixture's accept has no number: %+v", j)
	}
	if c := list[0].Options[0].Consequence; !strings.Contains(c, "the delivery check records the merge") ||
		!strings.Contains(c, "gitea repository") || strings.Contains(c, "reads the merge back") {
		t.Fatalf("the consequence of a person's merge: %q", c)
	}
}

// Which component records a person's merge, for each forge and record.
func TestMergeYourselfPerForge(t *testing.T) {
	for _, c := range []struct {
		pull       int64
		kind, code string
		readsBack  bool
	}{
		{7, "github", "person", true},
		{7, "github", "identity", true},
		{7, "gitea", "forge_kind", false},
		{7, "gitlab", "forge_kind", false},
		{0, "github", "person", false},
		{0, "gitea", "forge_kind", false},
	} {
		got := mergeYourself(c.pull, c.kind, c.code)
		back := strings.Contains(got, "reads the merge back")
		if back != c.readsBack || back == strings.Contains(got, "the delivery check records the merge") {
			t.Fatalf("%d %s %s: %q", c.pull, c.kind, c.code, got)
		}
		if c.code == "identity" && !strings.Contains(got, "aicrew forge-identity set") {
			t.Fatalf("the identity case names no remedy: %q", got)
		}
	}
}

// S2: a gate that can hold later waits, and after a day the record is
// left with what it waited on.
func TestMergeJobWaitsADay(t *testing.T) {
	e := newJobEnv(t, true)
	now := time.Now().UTC()
	e.store.SetClock(func() time.Time { return now })
	e.answer(gatecheck.Unknown, jobHead, gatecheck.Result{Gate: "G10 size", Value: gatecheck.Unknown,
		Text: "the hub binding has no task.read credential: move it to one peer credential (aicrew hub add)"})
	if j := e.tick(t); j.State != store.MergeWaiting || !strings.Contains(j.Reason, "aicrew hub add") {
		t.Fatalf("%+v", j)
	}
	now = now.Add(mergeDay + time.Minute)
	j := e.tick(t)
	if j.State != store.MergeLeft || j.Code != "waiting" {
		t.Fatalf("after a day: %+v", j)
	}
	if list := e.escalations(t); len(list) != 1 || !strings.Contains(list[0].Question, "aicrew hub add") {
		t.Fatalf("the escalation: %+v", list)
	}
}

// E8 and the limit: a refused call is read back and retried once; the
// second refusal leaves it with the check withdrawn.
func TestMergeJobRefusedCall(t *testing.T) {
	e := newJobEnv(t, true)
	e.f.merge = "refuse"
	e.answer(gatecheck.Merge, jobHead)
	if j := e.tick(t); j.State != store.MergeRequesting || j.Calls != 1 || j.LastError == "" || !e.b.isGreen(jobHead) {
		t.Fatalf("first: %+v", j)
	}
	if j := e.tick(t); j.Calls != 2 || e.merges() != 2 {
		t.Fatalf("second: %+v", j)
	}
	j := e.tick(t)
	if j.State != store.MergeLeft || j.Code != "merge_failed" || e.merges() != 2 || e.b.isGreen(jobHead) || j.CheckState != "" {
		t.Fatalf("at the limit: %+v, %d calls", j, e.merges())
	}
}

// E5 and E6: a merge whose answer was lost, then a restart in requesting,
// is read back first: merged, and no second call.
func TestMergeJobReadsBackALostAnswer(t *testing.T) {
	e := newJobEnv(t, true)
	e.f.merge = "lost"
	e.answer(gatecheck.Merge, jobHead)
	if j := e.tick(t); j.State != store.MergeMerged || !j.ByProduct || e.merges() != 1 {
		t.Fatalf("%+v, %d calls", j, e.merges())
	}
	e.stillFinal(t)
	// A restart in requesting with the forge down: nothing, and no call.
	e2 := newJobEnv(t, true)
	if _, err := e2.store.PutMergeJob(context.Background(), store.ReconcilerCaller(), store.MergeJob{AttemptID: e2.id,
		ResultSeq: e2.seq, TeamID: e2.team.ID, PullNumber: 7, Head: jobHead, State: store.MergeRequesting, Calls: 1,
		CheckHead: jobHead, CheckState: store.CheckSet, HubAccount: "crew-hub"}); err != nil {
		t.Fatal(err)
	}
	e2.f.down = true
	e2.answer(gatecheck.Merge, jobHead)
	if j := e2.tick(t); j.State != store.MergeRequesting || j.Calls != 1 || e2.merges() != 0 {
		t.Fatalf("restart, forge down: %+v", j)
	}
	e2.f.mu.Lock()
	e2.f.down, e2.f.state, e2.f.mergedBy = false, "merged", "crew-hub"
	e2.f.mu.Unlock()
	if j := e2.tick(t); j.State != store.MergeMerged || !j.ByProduct || e2.merges() != 0 {
		t.Fatalf("restart, merged: %+v", j)
	}
	e2.stillFinal(t)
}

// E1: the head moved after the check was set: the check is withdrawn at
// the old head and the record checks again; three moves in a row leave it.
func TestMergeJobHeadMoved(t *testing.T) {
	e := newJobEnv(t, true)
	e.f.merge = "refuse"
	e.answer(gatecheck.Merge, jobHead)
	e.tick(t)
	e.f.mu.Lock()
	e.f.head = jobHead2
	e.f.mu.Unlock()
	e.answer(gatecheck.Fail, jobHead2, gatecheck.Result{Gate: "G2 accepted result", Value: gatecheck.Fail, Text: "moved"})
	j := e.tick(t)
	if e.b.isGreen(jobHead) || j.State != store.MergeWaiting || j.Head != jobHead2 || j.Moves != 1 {
		t.Fatalf("moved: %+v, green %v", j, e.b.isGreen(jobHead))
	}
	for i, h := range []string{jobHead, jobHead2} {
		e.answer(gatecheck.Fail, h)
		j = e.tick(t)
		if i == 1 && (j.State != store.MergeLeft || j.Code != "head_moving") {
			t.Fatalf("third move: %+v", j)
		}
	}
}

// E1 with E11: the head moved after the call was refused, and the old head
// is in the base through another pull request: merged outside, and the
// check needs no withdrawal.
func TestMergeJobMovedHeadInTheBase(t *testing.T) {
	e := newJobEnv(t, true)
	e.f.merge = "refuse"
	e.answer(gatecheck.Merge, jobHead)
	e.tick(t)
	e.f.mu.Lock()
	e.f.head, e.f.inBase = jobHead2, true
	e.f.mu.Unlock()
	e.answer(gatecheck.Fail, jobHead2)
	// The withdrawal after the merge fails once: the pull request still
	// reads open, so only the record's end keeps the next look from asking
	// the gate check again and writing over the merge.
	e.b.mu.Lock()
	e.b.failDraw = true
	e.b.mu.Unlock()
	if j := e.tick(t); j.State != store.MergeMerged || j.MergedHow != store.MergedOutside || j.ByProduct || j.CheckState != store.CheckWithdraw {
		t.Fatalf("%+v", j)
	}
	e.b.mu.Lock()
	e.b.failDraw = false
	e.b.mu.Unlock()
	asked := false
	e.mu.Lock()
	e.onAsk = func() { asked = true }
	e.mu.Unlock()
	if j := e.tick(t); j.State != store.MergeMerged || j.MergedHow != store.MergedOutside || j.CheckState != "" || asked || e.b.isGreen(jobHead) {
		t.Fatalf("after the withdrawal: %+v, gate asked %v", j, asked)
	}
	e.stillFinal(t)
}

// E3 and E11: closed with the head not in the base is closed, with the
// check withdrawn; closed with the head in the base is merged outside.
func TestMergeJobClosed(t *testing.T) {
	for _, inBase := range []bool{false, true} {
		e := newJobEnv(t, true)
		e.f.merge = "refuse"
		e.answer(gatecheck.Merge, jobHead)
		e.tick(t)
		e.f.mu.Lock()
		e.f.state, e.f.inBase = "closed", inBase
		e.f.mu.Unlock()
		j := e.tick(t)
		switch {
		case inBase && (j.State != store.MergeMerged || j.MergedHow != store.MergedOutside || j.ByProduct):
			t.Fatalf("in the base: %+v", j)
		case !inBase && (j.State != store.MergeClosed || e.b.isGreen(jobHead)):
			t.Fatalf("closed: %+v", j)
		}
		e.stillFinal(t)
	}
}

// The store's last check: the coordinator sends the attempt back between
// the gate's answer and the call: no call, and the check is withdrawn;
// the record then leaves the accepted ones and is dropped.
func TestMergeJobAcceptChangedBeforeTheCall(t *testing.T) {
	e := newJobEnv(t, true)
	e.answer(gatecheck.Merge, jobHead)
	e.mu.Lock()
	e.onAsk = func() {
		if got := e.call(t, e.lead.token, AttemptsPath+"/"+e.id+"/review", "rework-1",
			map[string]any{"result_seq": e.seq, "decision": "rework"}); got.status != 200 {
			t.Errorf("rework: %d %s", got.status, got.raw)
		}
	}
	e.mu.Unlock()
	j := e.tick(t)
	if e.merges() != 0 || e.b.isGreen(jobHead) || j.State != store.MergeChecking {
		t.Fatalf("%+v, %d calls", j, e.merges())
	}
	if j := e.tick(t); j.State != "" {
		t.Fatalf("not dropped: %+v", j)
	}
}

// A withdrawal that fails keeps its intent in the record and is tried at
// every tick until a read shows the check is not green.
func TestMergeJobWithdrawalIsKept(t *testing.T) {
	e := newJobEnv(t, true)
	e.f.merge = "refuse"
	e.answer(gatecheck.Merge, jobHead)
	e.tick(t)
	e.b.mu.Lock()
	e.b.failDraw = true
	e.b.mu.Unlock()
	e.answer(gatecheck.Person, jobHead, gatecheck.Result{Gate: "G7 external review", Value: gatecheck.Person, Text: "x"})
	if j := e.tick(t); j.CheckState != store.CheckWithdraw || !e.b.isGreen(jobHead) {
		t.Fatalf("a failed withdrawal: %+v", j)
	}
	// A withdrawal the forge answers but that leaves the check green is
	// not one: the read decides.
	e.b.mu.Lock()
	e.b.failDraw, e.b.sticky = false, true
	e.b.mu.Unlock()
	if j := e.tick(t); j.CheckState != store.CheckWithdraw || !e.b.isGreen(jobHead) {
		t.Fatalf("a withdrawal without effect: %+v", j)
	}
	e.b.mu.Lock()
	e.b.sticky = false
	e.b.mu.Unlock()
	if j := e.tick(t); j.CheckState != "" || e.b.isGreen(jobHead) || j.State != store.MergeLeft {
		t.Fatalf("withdrawn: %+v", j)
	}
}

// An accept made before the worker's launcher reported the pull request (its
// forge read failed once, or it restarted): with a forge identity the accept
// is refused, since the head cannot be read; without one the accept stands,
// and the job takes the attempt up and leaves it for a person with an
// escalation, instead of never seeing it.
func TestMergeJobAcceptBeforeThePullRow(t *testing.T) {
	for _, identity := range []bool{true, false} {
		t.Run(fmt.Sprintf("identity=%v", identity), func(t *testing.T) {
			e := setupCoordinationWith(t, true, WithMergeEvery(0))
			ctx := context.Background()
			id := e.runningOffer(t)
			seq := e.submit(t, id, "submit-1")
			if identity {
				e.setIdentity(t, "gitea", "git.example.test")
			}
			got := e.call(t, e.lead.token, AttemptsPath+"/"+id+"/review", "review-1",
				map[string]any{"result_seq": seq, "decision": "accept", "head": jobHead})
			if identity {
				if got.status == 200 {
					t.Fatalf("an accept with no pull row and an identity was taken: %s", got.raw)
				}
				return
			}
			if got.status != 200 {
				t.Fatalf("accept: %d %s", got.status, got.raw)
			}
			// The attempt is on GitHub, where the product merges.
			db, err := sql.Open("sqlite", e.storePath)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.ExecContext(ctx, `UPDATE attempts SET repository_kind = 'github' WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
			e.srv.mergeTick(ctx)
			jobs, err := e.store.MergeJobs(ctx, store.ReconcilerCaller(), id)
			if err != nil {
				t.Fatal(err)
			}
			if len(jobs) != 1 || jobs[0].State != store.MergeLeft || jobs[0].EscalationID == "" {
				t.Fatalf("the accepted attempt with no pull row: %+v", jobs)
			}
			list, err := e.store.ListEscalations(ctx, e.op, e.team.ID, true)
			if err != nil {
				t.Fatal(err)
			}
			if len(list) != 1 || list[0].Category != "merge" || list[0].AttemptID != id {
				t.Fatalf("the escalations: %+v", list)
			}
		})
	}
}

// F1: a set of the hub's check that failed once leaves the intent recorded
// and the check not green; the next look reads it, sets it, and the merge
// goes through instead of two refused calls.
func TestMergeJobSetFailedOnce(t *testing.T) {
	e := newJobEnv(t, true)
	e.f.mu.Lock()
	e.f.merge = "check"
	e.f.mu.Unlock()
	e.b.mu.Lock()
	e.b.failSet = true
	e.b.mu.Unlock()
	e.answer(gatecheck.Merge, jobHead)
	if j := e.tick(t); j.CheckState != store.CheckSet || e.merges() != 0 {
		t.Fatalf("after the failed set: %+v, %d calls", j, e.merges())
	}
	e.b.mu.Lock()
	e.b.failSet = false
	e.b.mu.Unlock()
	j := e.tick(t)
	if j.State != store.MergeMerged || !j.ByProduct || e.merges() != 1 || len(e.b.sets) != 1 {
		t.Fatalf("the next look: %+v, %d calls, sets %v", j, e.merges(), e.b.sets)
	}
	e.stillFinal(t)
}

// F2: a refused call at H, then the head moves to H2 and a person merges
// it: the record names H2 as merged, not the decided head, and the check at
// H is withdrawn.
func TestMergeJobMergedAtAnotherHead(t *testing.T) {
	e := newJobEnv(t, true)
	e.f.mu.Lock()
	e.f.merge = "refuse"
	e.f.mu.Unlock()
	e.answer(gatecheck.Merge, jobHead)
	if j := e.tick(t); j.State != store.MergeRequesting || j.Calls != 1 {
		t.Fatalf("after the refused call: %+v", j)
	}
	e.f.mu.Lock()
	e.f.head, e.f.state, e.f.mergedBy = jobHead2, "merged", "someone"
	e.f.mu.Unlock()
	j := e.tick(t)
	if j.State != store.MergeMerged || j.MergedHow != store.MergedOtherHead || j.Head != jobHead2 || j.ByProduct ||
		j.MergedBy != "someone" || j.CheckState != "" || e.b.isGreen(jobHead) {
		t.Fatalf("the record: %+v, green at H %v", j, e.b.isGreen(jobHead))
	}
	e.stillFinal(t)
}

// F3: a pull request a person merged, or closed, while the record waits, or
// before the job's first look, is read back as such, not left waiting.
func TestMergeJobReadsBackBeforeTheGate(t *testing.T) {
	for _, c := range []struct{ name, state, want string }{
		{"merged while waiting", "merged", store.MergeMerged},
		{"closed while waiting", "closed", store.MergeClosed},
		{"merged before the first look", "merged", store.MergeMerged},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newJobEnv(t, true)
			e.answer(gatecheck.Fail, jobHead, gatecheck.Result{Gate: "G11 CI", Value: gatecheck.Fail, Text: "pending"})
			if c.name != "merged before the first look" {
				if j := e.tick(t); j.State != store.MergeWaiting || j.PullNumber != 7 {
					t.Fatalf("the first look: %+v", j)
				}
			}
			e.f.mu.Lock()
			e.f.state, e.f.mergedBy = c.state, "someone"
			e.f.mu.Unlock()
			j := e.tick(t)
			if j.State != c.want || j.ByProduct || e.merges() != 0 || len(e.escalations(t)) != 0 {
				t.Fatalf("the record: %+v, %d escalations", j, len(e.escalations(t)))
			}
			if c.want == store.MergeMerged && (j.MergedHow != store.MergedThroughPull || j.MergedBy != "someone") {
				t.Fatalf("merged how: %+v", j)
			}
			e.stillFinal(t)
		})
	}
}

// F4: after the merge the hub's check is withdrawn too, since another pull
// request may name the same commit; a withdrawal that fails stays recorded,
// and the next look ends it without asking the gate check again.
func TestMergeJobWithdrawsAfterMerge(t *testing.T) {
	e := newJobEnv(t, true)
	e.b.mu.Lock()
	e.b.failDraw = true
	e.b.mu.Unlock()
	e.answer(gatecheck.Merge, jobHead)
	j := e.tick(t)
	if j.State != store.MergeMerged || !j.ByProduct || j.CheckState != store.CheckWithdraw || !e.b.isGreen(jobHead) {
		t.Fatalf("after the merge with a failed withdrawal: %+v", j)
	}
	e.b.mu.Lock()
	e.b.failDraw = false
	e.b.mu.Unlock()
	asked := false
	e.mu.Lock()
	e.onAsk = func() { asked = true }
	e.mu.Unlock()
	e.f.mu.Lock()
	reads := e.f.reads
	e.f.mu.Unlock()
	j = e.tick(t)
	// The look ends with the withdrawal: a read of the merge again would
	// record it anew, without this look's knowledge of the call.
	e.f.mu.Lock()
	reads = e.f.reads - reads
	e.f.mu.Unlock()
	if j.State != store.MergeMerged || !j.ByProduct || j.CheckState != "" || e.b.isGreen(jobHead) || asked || e.merges() != 1 || reads != 0 {
		t.Fatalf("the next look: %+v, gate asked %v, %d reads of the pull request", j, asked, reads)
	}
	e.stillFinal(t)
}

// E5, a pull request the hub can no longer read: a look that could not read
// counts as waiting, and after a day the record is left for a person, from
// waiting as from requesting, where no call is made without a read, and for
// a pull request first known from the gate's answer.
func TestMergeJobNotReadForADay(t *testing.T) {
	for _, from := range []string{"waiting", "requesting", "first known"} {
		t.Run(from, func(t *testing.T) {
			e := newJobEnv(t, true)
			now := time.Now().UTC()
			e.store.SetClock(func() time.Time { return now })
			state, calls := store.MergeWaiting, 0
			switch from {
			case "requesting":
				e.f.merge = "refuse"
				e.answer(gatecheck.Merge, jobHead)
				state, calls = store.MergeRequesting, 1
			default:
				e.answer(gatecheck.Fail, jobHead, gatecheck.Result{Gate: "G11 CI", Value: gatecheck.Fail, Text: "pending"})
			}
			if from == "first known" {
				// The forge is down from the first look: the pull request
				// is known only from the gate's answer.
				e.f.mu.Lock()
				e.f.down = true
				e.f.mu.Unlock()
				j := e.tick(t)
				if j.PullNumber != 7 || !strings.Contains(j.LastError, "not read") || j.WaitSince.IsZero() {
					t.Fatalf("the first look: %+v", j)
				}
				state = j.State
			} else if j := e.tick(t); j.State != state || j.Calls != calls {
				t.Fatalf("the first look: %+v", j)
			}
			e.f.mu.Lock()
			e.f.down = true
			e.f.mu.Unlock()
			for _, step := range []time.Duration{time.Hour, mergeDay - time.Hour} {
				now = now.Add(step)
				if j := e.tick(t); j.State != state || j.Calls != calls || !strings.Contains(j.LastError, "not read") {
					t.Fatalf("not read, before a day: %+v", j)
				}
			}
			if list := e.escalations(t); len(list) != 0 {
				t.Fatalf("an escalation before a day: %+v", list)
			}
			// A waiting record counts from its first wait, a requesting one,
			// whose decision cleared the count, from its first failed read,
			// and one first known from the gate's answer from its first look.
			now = now.Add(time.Hour + 2*time.Minute)
			j := e.tick(t)
			if j.State != store.MergeLeft || j.Code != "waiting" || !strings.Contains(j.Reason, "not read for a day") || e.merges() != calls {
				t.Fatalf("after a day: %+v, %d calls", j, e.merges())
			}
			if list := e.escalations(t); len(list) != 1 {
				t.Fatalf("the escalation: %+v", list)
			}
		})
	}
}
