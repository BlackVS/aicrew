package server

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/forgeident"
	"github.com/BlackVS/aicrew/internal/hubteams"
	"github.com/BlackVS/aicrew/internal/store"
)

// The merge on the hub as one scenario (aicrew task 01a2607b-3504,
// criterion 3): the coordinator accepts the worker's pull request on GitHub,
// and aicrewd's merge job runs the real gate check (G1 to G14) with the
// project's GitHub App identity, sets its bound check, merges and reads the
// merge back; a pull request that touches a sensitive path is left for a
// person with one escalation instead. Only the forge and the hub are
// stand-ins: a GitHub that answers what the gate check, the bound check and
// the merge call ask, and a hub that answers the review gates record and the
// task's size.

const (
	scnApp     = 77
	scnInst    = 9
	scnCIApp   = 15368
	scnHubTok  = "ghs_scenarioinstallationtoken0"
	scnTree    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	scnBlob    = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	scnMerge   = "9999999999999999999999999999999999999999"
	scnBotName = "crew-hub-app[bot]"
)

// scnForge is a GitHub for repository crew/project-example and its pull
// request 7, which the worker's account "dev" opened at jobHead.
type scnForge struct {
	mu     sync.Mutex
	t      *testing.T
	files  []string
	state  string // "open" or "merged"
	runs   []map[string]any
	merges []string // the head each merge call named
	// greenAtCall says, for each merge call, whether the hub's check was
	// green at its head then, as GitHub's required check needs.
	greenAtCall []bool
	unknown     []string
	// mergedBy is who the forge says merged, the hub's app unless set;
	// appDown fails the read of the app's own account.
	mergedBy string
	appDown  bool
	appReads int
	requests int
}

func (f *scnForge) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	root := "/api/v3/repos/crew/project-example"
	f.requests++
	answer := func(code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	byApp := r.URL.Path == "/api/v3/app/installations/9/access_tokens" || r.URL.Path == "/api/v3/app"
	if byApp && !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ey") {
		f.t.Errorf("%s %s without the app's JWT", r.Method, r.URL.Path)
	}
	if !byApp && r.Header.Get("Authorization") != "Bearer "+scnHubTok {
		f.t.Errorf("%s %s without the installation token", r.Method, r.URL.Path)
	}
	p := r.URL.Path
	switch {
	case p == "/api/v3/app/installations/9/access_tokens" && r.Method == http.MethodPost:
		answer(201, map[string]any{"token": scnHubTok, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	case p == "/api/v3/app" && r.Method == http.MethodGet:
		f.appReads++
		if f.appDown {
			answer(502, map[string]any{"message": "Bad Gateway"})
			return
		}
		answer(200, map[string]any{"id": scnApp, "slug": strings.TrimSuffix(scnBotName, "[bot]")})
	case p == root && r.Method == http.MethodGet:
		answer(200, map[string]any{"default_branch": "main", "owner": map[string]any{"type": "User"}})
	case p == root+"/pulls/7" && r.Method == http.MethodGet:
		v := map[string]any{"number": 7, "html_url": "https://git.example.test/crew/project-example/pull/7",
			"title": "the change", "state": "open", "draft": false, "merged": false, "changed_files": len(f.files),
			"user": map[string]any{"login": "dev"},
			"head": map[string]any{"ref": "work/task-1", "sha": jobHead, "repo": map[string]any{"full_name": "crew/project-example"}},
			"base": map[string]any{"ref": "main"}}
		if f.state == "merged" {
			v["state"], v["merged"], v["merge_commit_sha"] = "closed", true, scnMerge
			v["merged_by"] = map[string]any{"login": first(f.mergedBy, scnBotName)}
		}
		answer(200, v)
	case p == root+"/pulls/7/files":
		list := []map[string]any{}
		if r.URL.Query().Get("page") == "1" {
			for _, name := range f.files {
				list = append(list, map[string]any{"filename": name, "status": "modified"})
			}
		}
		answer(200, list)
	case p == root+"/pulls/7/merge" && r.Method == http.MethodPut:
		var in struct {
			SHA    string `json:"sha"`
			Method string `json:"merge_method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.merges = append(f.merges, in.SHA)
		green := false
		for _, run := range f.runs {
			green = green || run["name"] == "hub-gate" && run["conclusion"] == "success" && run["head_sha"] == in.SHA
		}
		f.greenAtCall = append(f.greenAtCall, green)
		if in.SHA != jobHead || in.Method != "squash" {
			answer(409, map[string]any{"message": "Head branch was modified"})
			return
		}
		f.state = "merged"
		answer(200, map[string]any{"merged": true, "sha": scnMerge})
	case p == root+"/branches/main":
		answer(200, map[string]any{"name": "main", "protected": true, "protection": map[string]any{"enabled": true,
			"required_status_checks": map[string]any{"enforcement_level": "everyone", "checks": []any{
				map[string]any{"context": "hub-gate", "app_id": scnApp}, map[string]any{"context": "build", "app_id": scnCIApp}}}}})
	case p == root+"/rules/branches/main":
		answer(200, []any{})
	case p == root+"/issues/7/comments":
		list := []map[string]any{}
		if r.URL.Query().Get("page") == "1" {
			list = append(list, map[string]any{"id": 1, "user": map[string]any{"login": "hands-bot"},
				"body":       "[hands-bot review] reviewed at head " + jobHead + "\n\nVERDICT\nREADY_FOR_HUMAN_MERGE\n",
				"created_at": "2026-12-16T10:00:00Z", "updated_at": "2026-12-16T10:00:00Z"})
		}
		answer(200, list)
	case p == root+"/commits/"+jobHead+"/check-runs":
		runs := []map[string]any{}
		if r.URL.Query().Get("page") == "1" || r.URL.Query().Get("page") == "" {
			runs = f.runs
		}
		answer(200, map[string]any{"total_count": len(f.runs), "check_runs": runs})
	case p == root+"/commits/"+jobHead+"/status":
		answer(200, map[string]any{"sha": jobHead, "total_count": 0, "statuses": []any{}})
	case p == root+"/check-runs" && r.Method == http.MethodPost:
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		run := map[string]any{"id": int64(len(f.runs) + 100), "name": in["name"], "head_sha": in["head_sha"],
			"status": "completed", "conclusion": in["conclusion"], "app": map[string]any{"id": scnApp}}
		f.runs = append(f.runs, run)
		answer(201, run)
	case strings.HasPrefix(p, root+"/check-runs/") && r.Method == http.MethodPatch:
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		for _, run := range f.runs {
			if fmt.Sprint(run["id"]) == strings.TrimPrefix(p, root+"/check-runs/") {
				run["conclusion"] = in["conclusion"]
			}
		}
		answer(200, map[string]any{})
	case p == root+"/git/trees/main":
		answer(200, map[string]any{"tree": []any{map[string]any{"path": ".aicrew", "mode": "040000", "sha": scnTree}}})
	case p == root+"/git/trees/"+scnTree:
		answer(200, map[string]any{"tree": []any{map[string]any{"path": "sensitive-paths", "mode": "100644", "sha": scnBlob}}})
	case p == root+"/git/blobs/"+scnBlob:
		w.WriteHeader(200)
		_, _ = w.Write([]byte("release CHANGELOG.md ^## v\ninternal/store/\n"))
	case strings.HasPrefix(p, root+"/compare/"):
		answer(200, map[string]any{"status": "ahead"})
	default:
		f.unknown = append(f.unknown, r.Method+" "+p)
		answer(404, map[string]any{"message": "Not Found"})
	}
}

func (f *scnForge) green() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.runs {
		if r["name"] == "hub-gate" && r["conclusion"] == "success" {
			out = append(out, fmt.Sprint(r["head_sha"]))
		}
	}
	return out
}

// scnHub is the coordination fixture's hub with the two reads the gate
// check's G7 and G10 make through one peer credential.
type scnHub struct {
	*grantingHub
}

func (h scnHub) ReadTeam(ctx context.Context, id string) (hubteams.Team, error) {
	t, err := h.grantingHub.ReadTeam(ctx, id)
	if err != nil {
		return t, err
	}
	t.Answer = json.RawMessage(`{"team_id":"` + id + `","team_name":"crew","enabled":true,"projects":[{"project":` +
		`"project-example","repository":{"kind":"github","url":"https://git.example.test/crew/project-example.git",` +
		`"access":"write"},"review_gates":{"status":"set","external_review":"required","external_reviewer":"hands-bot"}}]}`)
	return t, nil
}

func (h scnHub) CanReadTasks() bool { return true }

func (h scnHub) ReadTaskSize(_ context.Context, project, taskID string) (hubteams.TaskSize, error) {
	return hubteams.TaskSize{Size: json.RawMessage(`"S"`)}, nil
}

// scnEnv runs the coordination fixture's attempt to an accept at jobHead on
// the scenario's GitHub, changing files.
func scnEnv(t *testing.T, every time.Duration, files ...string) (*coordEnv, *scnForge, string) {
	t.Helper()
	return scnEnvIdentity(t, every, true, files...)
}

// scnEnvIdentity is scnEnv with the project's forge identity set only when
// withIdentity: without it the keeper is open and holds none, as on a hub
// upgraded before the operator ran aicrew forge-identity set.
func scnEnvIdentity(t *testing.T, every time.Duration, withIdentity bool, files ...string) (*coordEnv, *scnForge, string) {
	t.Helper()
	f := &scnForge{t: t, files: files, state: "open", runs: []map[string]any{
		{"id": int64(1), "name": "build", "head_sha": jobHead, "status": "completed", "conclusion": "success",
			"app": map[string]any{"id": scnCIApp}}}}
	fs := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(fs.Close)
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, fs.Listener.Addr().String())
	}
	client := &forge.Client{HTTP: &http.Client{Transport: &http.Transport{DialContext: dial,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}}
	e := setupCoordinationWith(t, true, WithGateForge(client), WithMergeEvery(every))
	ctx := context.Background()
	id := e.runningOffer(t)
	// The project's repository is on GitHub from here on: the hub binds it
	// so, with the reads G7 and G10 need, and the attempt names it so.
	e.hub.mu.Lock()
	e.hub.repoKind, e.hub.reviewRead = "github", true
	e.hub.mu.Unlock()
	e.srv.hubs[coordHubAlias] = hubBinding{id: coordHub, teams: scnHub{e.hub}}
	db, err := sql.Open("sqlite", e.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `UPDATE attempts SET repository_kind = 'github' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.ObservePullWithToken(ctx, e.worker.token, store.PullObservation{Host: "git.example.test",
		Repository: "crew/project-example", Number: 7, URL: "https://git.example.test/crew/project-example/pull/7",
		State: "open", Head: "work/task-1", HeadCommit: jobHead, Checks: forge.ChecksNone, Baseline: true}); err != nil {
		t.Fatal(err)
	}
	seq := e.submit(t, id, "submit-1")
	// The project's identity is the hub's GitHub App, whose token the
	// keeper exchanges at the scenario's forge.
	k, err := forgeident.Open(ctx, e.storePath, e.store, client, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.srv.forgeIDs = k
	if !withIdentity {
		if got := e.call(t, e.lead.token, AttemptsPath+"/"+id+"/review", "review-1",
			map[string]any{"result_seq": seq, "decision": "accept", "head": jobHead}); got.status != http.StatusOK {
			t.Fatalf("accept: %d %s", got.status, got.raw)
		}
		return e, f, id
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "app.pem")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0o600); err != nil {
		t.Fatal(err)
	}
	pemBytes, _ := os.ReadFile(keyFile)
	if _, err := k.Set(ctx, e.op, "set-app", forgeident.SetInput{ProjectID: "project-example", Forge: "github",
		Host: "git.example.test", Kind: store.IdentityApp, AppID: scnApp, InstallationID: scnInst, Secret: pemBytes}); err != nil {
		t.Fatal(err)
	}
	if got := e.call(t, e.lead.token, AttemptsPath+"/"+id+"/review", "review-1",
		map[string]any{"result_seq": seq, "decision": "accept", "head": jobHead}); got.status != http.StatusOK {
		t.Fatalf("accept: %d %s", got.status, got.raw)
	}
	return e, f, id
}

// scnStillFinal is one more tick on a final record: the row stays as it
// was, and the forge is asked nothing.
func scnStillFinal(t *testing.T, e *coordEnv, f *scnForge, id string) {
	t.Helper()
	before := scnJob(t, e, id)
	if !before.Final() {
		t.Fatalf("not final: %+v", before)
	}
	f.mu.Lock()
	seen := f.requests
	f.mu.Unlock()
	e.srv.mergeTick(context.Background())
	after := scnJob(t, e, id)
	f.mu.Lock()
	seen = f.requests - seen
	f.mu.Unlock()
	if !sameRow(before, after) || seen != 0 {
		t.Fatalf("one more tick on a final record: %+v\nnow %+v\n%d forge requests", before, after, seen)
	}
}

func scnJob(t *testing.T, e *coordEnv, id string) store.MergeJob {
	t.Helper()
	jobs, err := e.store.MergeJobs(context.Background(), store.ReconcilerCaller(), id)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("the records: %+v %v", jobs, err)
	}
	return jobs[0]
}

// An ordinary change: the gate check answers merge, the bound check is set
// green at the head, one squash merge names it, the record is the product's
// merge and the check is withdrawn after it; no escalation.
func TestMergeScenarioMerges(t *testing.T) {
	e, f, id := scnEnv(t, 0, "internal/agent/x.go")
	gate, _, err := e.srv.gateAnswer(context.Background(), store.ReconcilerCaller(), id)
	if err != nil || gate.Answer != "merge" {
		t.Fatalf("the gate check: %v\n%+v", err, gate)
	}
	e.srv.mergeTick(context.Background())
	j := scnJob(t, e, id)
	if j.State != store.MergeMerged || !j.ByProduct || j.MergedHow != store.MergedThroughPull || j.MergeCommit != scnMerge ||
		j.MergedBy != scnBotName || j.Calls != 1 || j.CheckState != "" {
		t.Fatalf("the record: %+v", j)
	}
	// Green at the head when the merge was asked, and withdrawn after it:
	// the check belongs to the commit, which another pull request may name.
	if len(f.merges) != 1 || f.merges[0] != jobHead || len(f.greenAtCall) != 1 || !f.greenAtCall[0] {
		t.Fatalf("the merge calls: %v, green at the call %v", f.merges, f.greenAtCall)
	}
	if green := f.green(); len(green) != 0 {
		t.Fatalf("the hub's check after the merge: %v", green)
	}
	list, err := e.store.ListEscalations(context.Background(), e.op, e.team.ID, true)
	if err != nil || len(list) != 0 {
		t.Fatalf("escalations: %+v %v", list, err)
	}
	if len(f.unknown) != 0 {
		t.Errorf("paths the scenario's forge does not serve: %v", f.unknown)
	}
	scnStillFinal(t, e, f, id)
}

// A change of a sensitive path: G12 answers person, nothing is set or
// called, and one escalation names merge rule A's reason. The job runs in
// the background here, on a tick of an hour: the accept wakes it.
func TestMergeScenarioEscalates(t *testing.T) {
	e, f, id := scnEnv(t, time.Hour, "internal/store/x.go")
	var j store.MergeJob
	for deadline := time.Now().Add(hangGuard); ; time.Sleep(20 * time.Millisecond) {
		jobs, err := e.store.MergeJobs(context.Background(), store.ReconcilerCaller(), id)
		if err != nil {
			t.Fatal(err)
		}
		if len(jobs) == 1 && jobs[0].State == store.MergeLeft && jobs[0].EscalationID != "" {
			j = jobs[0]
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the accept did not wake the merge job: %+v", jobs)
		}
	}
	e.srv.mergeTick(context.Background())
	if j.State != store.MergeLeft || j.Code != "person" || j.EscalationID == "" {
		t.Fatalf("the record: %+v", j)
	}
	if len(f.merges) != 0 || len(f.green()) != 0 {
		t.Fatalf("calls %v, checks %v", f.merges, f.green())
	}
	list, err := e.store.ListEscalations(context.Background(), e.op, e.team.ID, true)
	if err != nil || len(list) != 1 || list[0].Category != "merge" || !strings.Contains(list[0].Question, "internal/store/x.go") {
		t.Fatalf("escalations: %+v %v", list, err)
	}
}

// A hub without a forge identity for the project (an upgrade before the
// operator set one): the gate check's G1 answers person, no check is set
// and no merge is called, and the one escalation tells the operator the
// command that ends it and that a person merges until then.
func TestMergeScenarioNoIdentity(t *testing.T) {
	e, f, id := scnEnvIdentity(t, 0, false, "internal/agent/x.go")
	e.srv.mergeTick(context.Background())
	j := scnJob(t, e, id)
	if j.State != store.MergeLeft || j.Code != "person" || j.EscalationID == "" {
		t.Fatalf("the record: %+v", j)
	}
	if len(f.merges) != 0 || len(f.green()) != 0 {
		t.Fatalf("calls %v, checks %v", f.merges, f.green())
	}
	list, err := e.store.ListEscalations(context.Background(), e.op, e.team.ID, true)
	if err != nil || len(list) != 1 {
		t.Fatalf("escalations: %+v %v", list, err)
	}
	want := "the hub has no forge identity for project project-example: the operator sets it with " +
		"aicrew forge-identity set, and a person merges until then"
	if q := list[0].Question; list[0].Category != "merge" || !strings.Contains(q, "G1 identity: "+want) {
		t.Fatalf("the escalation: %q", q)
	}
}

// Return 2, B2: the hub's App login is read before the call and written with
// it. After a restart in requesting, with the check set, the App's merge is
// the product's and a person's merge of the same head is not, and neither
// reads the login again, so a login that cannot be read then changes
// nothing: the merge is recorded and the check withdrawn.
func TestMergeScenarioAppMergeAfterRestart(t *testing.T) {
	for _, c := range []struct {
		name, by string
		product  bool
	}{
		{"the app merged", "", true},
		{"a person merged", "someone", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, f, id := scnEnv(t, 0, "internal/agent/x.go")
			ctx := context.Background()
			jobs, err := e.store.MergeWork(ctx, store.ReconcilerCaller())
			if err != nil || len(jobs.Accepted) != 1 {
				t.Fatalf("the work: %+v %v", jobs, err)
			}
			// The hub stopped after its call: the record says requesting, with
			// the account written before the call and the check set.
			if _, err := e.store.PutMergeJob(ctx, store.ReconcilerCaller(), store.MergeJob{AttemptID: id,
				ResultSeq: jobs.Accepted[0].ResultSeq, TeamID: e.team.ID, PullNumber: 7, Head: jobHead,
				State: store.MergeRequesting, Calls: 1, CheckHead: jobHead, CheckState: store.CheckSet,
				HubAccount: scnBotName}); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			f.state, f.mergedBy, f.appDown = "merged", c.by, true
			f.mu.Unlock()
			e.srv.mergeTick(ctx)
			j := scnJob(t, e, id)
			f.mu.Lock()
			reads := f.appReads
			f.mu.Unlock()
			if j.State != store.MergeMerged || j.ByProduct != c.product || j.CheckState != "" || len(f.merges) != 0 ||
				reads != 0 {
				t.Fatalf("the record: %+v, calls %v, %d reads of the app's login", j, f.merges, reads)
			}
			scnStillFinal(t, e, f, id)
		})
	}
}

// Return 2, B2: an App login that cannot be read makes no call. With the
// hub's check already green, the look counts as waiting and nothing is
// merged; the next look, with the login read, merges as the product and
// withdraws the check.
func TestMergeScenarioAppLoginBeforeTheCall(t *testing.T) {
	e, f, id := scnEnv(t, 0, "internal/agent/x.go")
	ctx := context.Background()
	f.mu.Lock()
	f.appDown = true
	f.mu.Unlock()
	e.srv.mergeTick(ctx)
	j := scnJob(t, e, id)
	if j.State != store.MergeSignalled || j.CheckState != store.CheckSet || j.Calls != 0 || len(f.merges) != 0 || j.WaitSince.IsZero() ||
		!strings.Contains(j.LastError, "account was not read") {
		t.Fatalf("the login not read: %+v, calls %v", j, f.merges)
	}
	f.mu.Lock()
	f.appDown = false
	f.mu.Unlock()
	e.srv.mergeTick(ctx)
	j = scnJob(t, e, id)
	if j.State != store.MergeMerged || !j.ByProduct || j.HubAccount != scnBotName || len(f.merges) != 1 || j.CheckState != "" {
		t.Fatalf("the next look: %+v, calls %v", j, f.merges)
	}
	scnStillFinal(t, e, f, id)
}

// A merge that cannot be the product's (no call was made) never reads the
// App's login: its read failing does not hold the record back.
func TestMergeScenarioNoCallNoAppRead(t *testing.T) {
	e, f, id := scnEnv(t, 0, "internal/store/x.go")
	ctx := context.Background()
	e.srv.mergeTick(ctx)
	if j := scnJob(t, e, id); j.State != store.MergeLeft {
		t.Fatalf("left: %+v", j)
	}
	f.mu.Lock()
	f.state, f.mergedBy, f.appDown = "merged", "someone", true
	f.mu.Unlock()
	e.srv.mergeTick(ctx)
	j := scnJob(t, e, id)
	f.mu.Lock()
	reads := f.appReads
	f.mu.Unlock()
	if j.State != store.MergeMerged || j.ByProduct || reads != 0 {
		t.Fatalf("the record: %+v, %d reads of the app's login", j, reads)
	}
	scnStillFinal(t, e, f, id)
}
