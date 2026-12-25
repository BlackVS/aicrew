package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/agent"
	"github.com/BlackVS/aicrew/internal/forge"
)

const (
	tAttempt = "01a10000-0000-7000-8000-00000000a001"
	tTask    = "01a10000-0000-7000-8000-00000000b001"
	tWorker  = "01a10000-0000-7000-8000-00000000c001"
	tBase    = "1111111111111111111111111111111111111111"
	tHead    = "2222222222222222222222222222222222222222"
	tRepo    = "https://sim-gitea:3000/operator/pilot.git"
	tPull    = "https://sim-gitea:3000/operator/pilot/pulls/7"
)

// fakeTools answers the scripted member's commands and MCP calls from
// recorded answers, and records every call.
type fakeTools struct {
	t        *testing.T
	home     string
	inbox    []map[string]any
	attempts []agent.OpenAttempt
	members  []agent.TeamMember // what aicrew-agent members answers
	pull     *agent.PullReport  // what forge pr show answers
	// labelFails makes forge pr label fail.
	labelFails bool
	verify     string // what verify-delivery prints
	verifyCode int
	tasks      map[string]map[string]any
	calls      []string
	bodies     map[string]map[string]any // step bodies by op
	stdin      map[string]string         // stdin by command
	// escalations are what aicrew-agent escalations answers.
	escalations []map[string]any
	// commentHeld makes add_task_comment refuse as aimem does on a held
	// task; comments are the bodies it was sent.
	commentHeld bool
	comments    []string
	// steps are scripted answers to a step, in order, before the default one.
	steps map[string][]stepReply
	// labelWatch is the watch a label's report gives, agent.WatchOn when
	// empty.
	labelWatch string
	// gitHead and gitStatus are what `git rev-parse HEAD` (tHead when
	// empty) and `git status` answer.
	gitHead, gitStatus string
	// goOut and goCode are what `go version` answers.
	goOut  string
	goCode int
	// gatesGreen is gates-green's source in what `aicrew-agent check`
	// lists; "" lists it as disabled, the order before 01a206f8-24d0.
	gatesGreen string
	// atVerify is the handoff as it stood when verify-delivery ran.
	atVerify string
	// openErrs are what the next calls of `forge pr open` fail with, and
	// pullRefs what each call of `git ls-remote` answers, in order.
	openErrs, pullRefs []string
	// onShow runs after forge pr show answered.
	onShow func()
}

// toolchainSettings is a worker turn's settings with dev-go's rules, as the
// launcher writes them when the operator selected the toolchain.
const toolchainSettings = `{"permissions": {"allow": ["Bash(git status)", "Bash(go test)", "Bash(go test *)"],
  "deny": ["Bash(curl *)"]}}`

func newFake(t *testing.T) *fakeTools {
	f := &fakeTools{t: t, home: t.TempDir(), tasks: map[string]map[string]any{},
		bodies: map[string]map[string]any{}, stdin: map[string]string{}, steps: map[string][]stepReply{},
		goOut: "go version go1.19.8 linux/amd64"}
	f.writeSettings(toolchainSettings)
	f.writeGuidance(agent.HomeDocs()["docs/ROLES.md"])
	return f
}

// writeGuidance replaces the home's docs/ROLES.md.
func (f *fakeTools) writeGuidance(s string) {
	if err := os.MkdirAll(filepath.Join(f.home, "docs"), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.home, "docs", "ROLES.md"), []byte(s), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// earlierGuidance gives the home v0.11.3's docs/ROLES.md, a copy of that
// release's text.
func (f *fakeTools) earlierGuidance() {
	raw, err := os.ReadFile(filepath.Join("testdata", "ROLES-v0.11.3.md"))
	if err != nil {
		f.t.Fatal(err)
	}
	f.writeGuidance(string(raw))
}

// writeSettings replaces the turn's settings file.
func (f *fakeTools) writeSettings(s string) {
	if err := os.WriteFile(filepath.Join(f.home, "turn-settings.json"), []byte(s), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeTools) member() *member {
	return &member{home: f.home, settings: filepath.Join(f.home, "turn-settings.json"), run: f.run, mcp: f.mcp,
		now: func() time.Time { return time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC) }}
}

func answer(result any) []byte {
	raw, _ := json.Marshal(result)
	out, _ := json.Marshal(agent.StepAnswer{OK: true, Status: "done", Result: raw})
	return out
}

func flagOf(args []string, name string) string {
	for i := range args[:max(len(args)-1, 0)] {
		if args[i] == name {
			return args[i+1]
		}
	}
	return ""
}

func (f *fakeTools) run(_ context.Context, dir, stdin, name string, args ...string) ([]byte, int, error) {
	// A body file is read as the command reads it, and must lie in the
	// directory the command runs in, the worktree (01a20b66-0f78); the
	// call is recorded with the file's name.
	if i := slices.Index(args, "--body-file"); i >= 0 && i+1 < len(args) && args[i+1] != "-" {
		path := args[i+1]
		raw, err := os.ReadFile(path)
		if err != nil {
			f.t.Fatalf("%s %v: the body file: %v", name, args, err)
		}
		if filepath.Dir(path) != filepath.Clean(dir) {
			f.t.Fatalf("%s %v: the body file %s is not in the directory the command runs in, %s", name, args, path, dir)
		}
		stdin = string(raw)
		args = slices.Clone(args)
		args[i+1] = filepath.Base(path)
	}
	line := name + " " + strings.Join(args, " ")
	if name == "aicrew-agent" && args[0] == "step" {
		line = name + " step " + args[1]
		var body map[string]any
		if b := flagOf(args, "--body"); b != "" {
			if err := json.Unmarshal([]byte(b), &body); err != nil {
				f.t.Fatalf("step %s: body %q: %v", args[1], b, err)
			}
		}
		f.bodies[args[1]] = body
		if r := flagOf(args, "--repository"); r != "" {
			line += " --repository " + r
		}
		if slices.Contains(args, "--process") {
			line += " --process"
		}
	}
	f.calls = append(f.calls, line)
	if stdin != "" {
		f.stdin[line] = stdin
	}
	if name == "git" {
		switch {
		case args[0] == "rev-parse" && f.gitHead != "":
			return []byte(f.gitHead + "\n"), 0, nil
		case args[0] == "rev-parse":
			return []byte(tHead + "\n"), 0, nil
		case args[0] == "status":
			return []byte(f.gitStatus), 0, nil
		case args[0] == "ls-remote":
			refs := f.pullRefs[0]
			f.pullRefs = f.pullRefs[1:]
			return []byte(refs), 0, nil
		}
		return nil, 0, nil
	}
	if name == "go" {
		return []byte(f.goOut), f.goCode, nil
	}
	if name == "env" {
		raw, _ := os.ReadFile(filepath.Join(f.home, "docs", "HANDOFF.md"))
		f.atVerify = string(raw)
		return []byte(f.verify), f.verifyCode, nil
	}
	switch {
	case args[0] == "inbox" && len(args) > 1 && args[1] == "--ack":
		return nil, 0, nil
	case args[0] == "inbox":
		return answer(map[string]any{"messages": f.inbox}), 0, nil
	case args[0] == "escalations":
		out, _ := json.Marshal(map[string]any{"escalations": f.escalations})
		return out, 0, nil
	case args[0] == "escalate":
		return answer(map[string]string{"id": tEscalation}), 0, nil
	case args[0] == "attempts":
		return answer(agent.OpenAttempts{Attempts: f.attempts}), 0, nil
	case args[0] == "members":
		return answer(agent.TeamMembers{Members: f.members}), 0, nil
	case args[0] == "step" && len(f.steps[args[1]]) > 0:
		r := f.steps[args[1]][0]
		f.steps[args[1]] = f.steps[args[1]][1:]
		return r.out, r.code, nil
	case args[0] == "step" && args[1] == "offer":
		return answer(map[string]string{"attempt_id": tAttempt, "request_key": "k1"}), 0, nil
	case args[0] == "step":
		return answer(map[string]string{"attempt_id": flagOf(args, "--attempt")}), 0, nil
	case args[0] == "check":
		source := f.gatesGreen
		if source == "" {
			source = "disabled"
		}
		out, _ := json.Marshal(map[string]any{"status": "ready", "automations": map[string]any{"entries": []map[string]string{
			{"name": "review-request", "source": "release"}, {"name": "gates-green", "source": source}}}})
		return out, 0, nil
	case args[0] == "clone":
		if err := os.MkdirAll(filepath.Join(f.home, "worktrees", flagOf(args, "--attempt")), 0o755); err != nil {
			f.t.Fatal(err)
		}
		return []byte(`{}`), 0, nil
	case args[0] == "forge" && args[2] == "open" && len(f.openErrs) > 0:
		msg := f.openErrs[0]
		f.openErrs = f.openErrs[1:]
		return []byte(msg), 1, nil
	case args[0] == "forge" && args[2] == "open":
		out, _ := json.Marshal(agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, State: "open", HeadCommit: tHead}})
		return out, 0, nil
	case args[0] == "forge" && args[2] == "label" && f.labelFails:
		return []byte("forge pr label: the forge refused"), 1, nil
	case args[0] == "forge" && args[2] == "label":
		watch := f.labelWatch
		if watch == "" {
			watch = agent.WatchOn
		}
		out, _ := json.Marshal(agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, Labels: []string{"review-this"}},
			Watch: watch})
		return out, 0, nil
	case args[0] == "forge" && args[2] == "comment" && strings.Contains(stdin, "] reviewed at head ") &&
		(&member{home: f.home}).reviewCommand():
		// This tree's agent refuses a review as a comment; an earlier
		// release's takes it.
		return []byte("forge pr comment: the comment is a review (...): post your review with " +
			"`aicrew-agent forge pr review --pr N --body-file FILE`"), 1, nil
	case args[0] == "forge" && (args[2] == "comment" || args[2] == "review"):
		out, _ := json.Marshal(agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull}})
		return out, 0, nil
	case args[0] == "forge" && args[2] == "show":
		if f.onShow != nil {
			defer f.onShow()
		}
		if f.pull == nil {
			return []byte("null"), 0, nil
		}
		shown := *f.pull
		if shown.Watch == "" {
			shown.Watch = agent.WatchOn
		}
		out, _ := json.Marshal(shown)
		return out, 0, nil
	}
	f.t.Fatalf("unexpected command: %s (in %s)", line, dir)
	return nil, 0, nil
}

// seen holds the idempotency keys triage_task took, across a test's turns.
var seen = map[string]bool{}

func (f *fakeTools) mcp(_ context.Context, tool string, args map[string]any) (string, error) {
	f.calls = append(f.calls, "mcp "+tool)
	switch tool {
	case "get_task":
		t, ok := f.tasks[args["id"].(string)]
		if !ok {
			return "", fmt.Errorf("no task %v", args["id"])
		}
		raw, _ := json.Marshal(t)
		return string(raw), nil
	case "triage_task":
		t := f.tasks[args["id"].(string)]
		if t["revision"] != float64(args["expected_revision"].(int64)) {
			return "", fmt.Errorf("stale revision %v", args["expected_revision"])
		}
		if seen[args["idempotency_key"].(string)] {
			return "", fmt.Errorf("idempotency key already used")
		}
		seen[args["idempotency_key"].(string)] = true
		t["state"], t["revision"], t["next_action"] = args["state"], t["revision"].(float64)+1, args["next_action"]
		raw, _ := json.Marshal(t)
		return string(raw), nil
	case "add_task_comment":
		f.comments = append(f.comments, args["body"].(string))
		if f.commentHeld {
			return "", fmt.Errorf("add_task_comment: error: task_held: The task is under a reservation")
		}
		return `{"sequence":1}`, nil
	case "project_repository":
		return `{"project":"pilot","repository":{"kind":"gitea","url":"` + tRepo + `","access":"write"}}`, nil
	}
	return "", fmt.Errorf("unexpected tool %s", tool)
}

func (f *fakeTools) called(prefix string) bool {
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func workerBrief(state, phase string) string {
	return "/crew-turn Attempt " + tAttempt + ": " + state + "/" + phase + ".\n\n## Who and where\n\n" +
		"- Role: worker; team T1; agent " + tWorker + ".\n- Home: /home/member/agent.\n" +
		"- Attempt " + tAttempt + " on task " + tTask + " (project pilot, hub H1).\n" +
		"- Branch work/" + tTask + " from base commit " + tBase + "; worktree `worktrees/" + tAttempt + "`.\n" +
		"- Repository " + tRepo + " (default branch main).\n\n## The task\n\n..."
}

const coordinatorBrief = "/crew-turn No open attempt.\n\n## Who and where\n\n- Role: coordinator; team T1; agent A0.\n" +
	"- Home: /home/member/agent.\n\n## The task\n\nNo task: no open attempt.\n"

// section is the launcher's CURRENT ATTEMPT section as it opens it.
func writeSection(t *testing.T, home string) {
	t.Helper()
	doc := "# Handoff\n\nThe agent's header.\n\n## CURRENT ATTEMPT\n\nAttempt `" + tAttempt + "` on task " + tTask +
		".\n\n### Done\n\n### Decisions\n\n### Next\n\n### Open questions\n\n## Archive\n\n### Attempt X (archived)\nold\n"
	if err := os.MkdirAll(filepath.Join(home, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "docs", "HANDOFF.md"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readHandoff(t *testing.T, home string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(home, "docs", "HANDOFF.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// lastResult is the stream's last event, which must be the result.
func lastResult(t *testing.T, out string) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var ev map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &ev); err != nil || ev["type"] != "result" {
		t.Fatalf("the last line is not a result event: %q", lines[len(lines)-1])
	}
	return ev
}

func TestParseBrief(t *testing.T) {
	b, err := parseBrief(workerBrief("running", "working"))
	want := brief{Attempt: tAttempt, State: "running", Phase: "working", Role: "worker", Team: "T1", Agent: tWorker,
		Task: tTask, Project: "pilot", Hub: "H1", Branch: "work/" + tTask, Base: tBase, Repo: tRepo}
	if err != nil || b != want {
		t.Fatalf("parseBrief = %+v, %v; want %+v", b, err, want)
	}
	b, err = parseBrief(coordinatorBrief)
	if err != nil || b != (brief{Role: "coordinator", Team: "T1", Agent: "A0"}) {
		t.Fatalf("parseBrief(coordinator) = %+v, %v", b, err)
	}
	for why, cont := range map[string]bool{continuationWhy: true, messageWhy: false} {
		if b, err := parseBrief(workerBrief("running", "working") + why); err != nil || b.Continuation != cont {
			t.Fatalf("parseBrief with %q: continuation %v, %v; want %v", why, b.Continuation, err, cont)
		}
	}
	// The launcher's prompt since 01a22ccd, the command's text with the
	// brief in it, reads the same as the older `/crew-turn <brief>`.
	for _, old := range []string{workerBrief("running", "working") + continuationWhy, coordinatorBrief} {
		want, werr := parseBrief(old)
		got, err := parseBrief(agent.TurnPrompt(strings.TrimPrefix(old, "/crew-turn ")))
		if werr != nil || err != nil || got != want {
			t.Fatalf("the turn prompt reads %+v, %v; the older form %+v, %v", got, err, want, werr)
		}
	}
	for name, in := range map[string]string{
		"not a turn":      "hello",
		"no role":         "/crew-turn No open attempt.\n\n## Who and where\n",
		"first line":      "/crew-turn Something else.\n- Role: worker; team T; agent A.\n",
		"attempt no role": "/crew-turn Attempt X: running/working.\n",
	} {
		if _, err := parseBrief(in); err == nil {
			t.Errorf("%s: parseBrief accepted %q", name, in)
		}
	}
}

func TestTurnResultLine(t *testing.T) {
	f := newFake(t)
	var out bytes.Buffer
	// The launcher's prompt as standard input carries it, its last line
	// break included, and the older form of a previous release.
	for _, in := range []string{agent.TurnPrompt(strings.TrimPrefix(coordinatorBrief, "/crew-turn ")), coordinatorBrief} {
		out.Reset()
		if code := turnRun(context.Background(), f.home, strings.NewReader(in), &out, f.member()); code != 0 {
			t.Fatalf("turnRun = %d: %s", code, out.String())
		}
	}
	ev := lastResult(t, out.String())
	if ev["subtype"] != "success" || ev["is_error"] != false || ev["total_cost_usd"] != float64(0) ||
		ev["result"] != "Nothing to do." {
		t.Fatalf("result = %v", ev)
	}
	// A brief the script cannot read fails the turn with an error result.
	out.Reset()
	if code := turnRun(context.Background(), f.home, strings.NewReader("hello"), &out, f.member()); code == 0 {
		t.Fatal("turnRun accepted a prompt that is no turn")
	}
	if ev := lastResult(t, out.String()); ev["is_error"] != true || ev["subtype"] != "error_during_execution" {
		t.Fatalf("result = %v", ev)
	}
}

func TestWorkerAcceptsTheOffer(t *testing.T) {
	f := newFake(t)
	f.inbox = []map[string]any{
		{"id": "m1", "kind": "lifecycle", "attempt_id": tAttempt,
			"task":  map[string]string{"hub_id": "H1", "project_id": "pilot", "task_id": tTask},
			"offer": map[string]any{"instruction_digest": "sha256:abc"}, "text": "An offer."},
		{"id": "m2", "kind": "message", "text": "Unrelated."},
	}
	brief := "/crew-turn Attempt " + tAttempt + ": offered/offered.\n\n## Who and where\n\n- Role: worker; team T1; agent W.\n"
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(brief), &out, f.member()); code != 0 {
		t.Fatalf("turnRun = %d: %s", code, out.String())
	}
	if got := f.bodies["accept"]; got["instruction_digest"] != "sha256:abc" {
		t.Fatalf("accept body = %v", got)
	}
	if !f.called("aicrew-agent inbox --ack m1,m2") {
		t.Fatalf("the messages were not acked: %v", f.calls)
	}
}

func TestWorkerOpensAndSubmitsThePullRequest(t *testing.T) {
	f := newFake(t)
	writeSection(t, f.home)
	m := f.member()
	var out bytes.Buffer
	// Turn 1: no worktree, no pull request: clone, commit, push, open, review-this.
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, m); code != 0 {
		t.Fatalf("turn 1 = %d: %s", code, out.String())
	}
	for _, want := range []string{
		"aicrew-agent clone --repository " + tRepo + " --attempt " + tAttempt + " --base " + tBase + " --branch work/" + tTask,
		"git add sim/" + tTask + ".md", "git push -q origin work/" + tTask,
		"aicrew-agent forge pr open --title sim: task " + tTask + " --body-file " + pullBodyFile,
		"aicrew-agent forge pr label add --pr 7 --json review-this",
	} {
		if !f.called(want) {
			t.Fatalf("turn 1 did not run %q: %v", want, f.calls)
		}
	}
	if f.called("aicrew-agent step") {
		t.Fatalf("turn 1 made a step: %v", f.calls)
	}
	doc := readHandoff(t, f.home)
	if recordedPull(doc) != 7 || !strings.Contains(doc, "### Next\n\nTurn of 2026-10-29T12:00:00Z: Asked for the external review of #7") ||
		!strings.HasSuffix(doc, "## Archive\n\n### Attempt X (archived)\nold\n") || !strings.HasPrefix(doc, "# Handoff\n") {
		t.Fatalf("handoff after turn 1:\n%s", doc)
	}

	// Turn 2: the review is in flight: wait, with no step, and a changed section.
	f.calls = nil
	f.pull = &agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, State: "open", HeadCommit: tHead,
		Labels: []string{"hands-reviewing"}}, Content: &forge.PullContent{}}
	m = f.member()
	m.now = func() time.Time { return time.Date(2026, 10, 29, 12, 0, 10, 0, time.UTC) }
	before := readHandoff(t, f.home)
	out.Reset()
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, m); code != 0 {
		t.Fatalf("turn 2 = %d: %s", code, out.String())
	}
	if f.called("aicrew-agent step") || f.called("aicrew-agent clone") || f.called("git ") {
		t.Fatalf("turn 2 acted while the review runs: %v", f.calls)
	}
	if after := readHandoff(t, f.home); after == before || !strings.Contains(after, "Waiting on the external review of #7") {
		t.Fatalf("turn 2 left the section unchanged or did not say it waits:\n%s", after)
	}

	// Turn 3: a READY review at an older head does not count.
	f.calls = nil
	review := func(head string, atHead bool, verdict string) forge.PullComment {
		return forge.PullComment{Author: "sim-hands", Review: &forge.ReviewHeader{Reviewer: forge.ReviewerExternal, Head: head,
			AtHead: atHead, Verdict: verdict}}
	}
	f.pull = &agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, State: "open", HeadCommit: tHead,
		Labels: []string{"hands-reviewed"}}, Content: &forge.PullContent{
		Checks:   []forge.Check{{Name: "sim-ci", State: forge.ChecksSuccess}},
		Comments: []forge.PullComment{review(tBase, false, "READY_FOR_HUMAN_MERGE")}}}
	out.Reset()
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member()); code != 0 {
		t.Fatalf("turn 3 = %d: %s", code, out.String())
	}
	if f.called("aicrew-agent step") {
		t.Fatalf("turn 3 submitted on a review of another head: %v", f.calls)
	}

	// Turn 4: READY at the head and the checks passed: submit the pull request.
	f.calls = nil
	f.pull.Content.Comments = append(f.pull.Content.Comments, review(tHead, true, "READY_FOR_HUMAN_MERGE"))
	out.Reset()
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member()); code != 0 {
		t.Fatalf("turn 4 = %d: %s", code, out.String())
	}
	if got := f.bodies["work"]; got["intent"] != "submit" || got["detail"] != tPull {
		t.Fatalf("work body = %v; calls %v", got, f.calls)
	}
	// After the submit the worker posted its own review as #279's worker
	// did: through comment with its own header, refused, then through
	// review in the worktree, with no header of its own.
	comment := "aicrew-agent forge pr comment --pr 7 --body-file " + commentBodyFile + " --json"
	posted := "aicrew-agent forge pr review --pr 7 --body-file " + reviewBodyFile + " --json"
	ci, ri := slices.Index(f.calls, comment), slices.Index(f.calls, posted)
	si := slices.IndexFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "aicrew-agent step work") })
	if si < 0 || ci < si || ri < ci || !strings.HasPrefix(f.stdin[comment], ownHeader(tHead)+"\n\n") ||
		!strings.HasPrefix(f.stdin[posted], "CURRENT OBJECTIVE\n") ||
		!strings.Contains(f.stdin[posted], "\nReview: oh-code-review (high) via "+workerReview+"\n") {
		t.Fatalf("the worker's own review: %v\n%q", f.calls, f.stdin)
	}
	if doc := readHandoff(t, f.home); !strings.Contains(doc, "forge pr comment refused the worker's review of #7") ||
		!strings.Contains(doc, "Posted the worker's review of #7 at head "+tHead+" with forge pr review") {
		t.Fatalf("the handoff does not record the refusal and the review:\n%s", doc)
	}

	// Turn 5: a local review at the head is there already: no second one.
	f.calls = nil
	f.pull.Content.Comments = append(f.pull.Content.Comments, forge.PullComment{Author: "sim-worker",
		Review: &forge.ReviewHeader{Reviewer: forge.ReviewerLocal, Head: tHead, AtHead: true, Verdict: "READY_FOR_HUMAN_MERGE"}})
	out.Reset()
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member()); code != 0 {
		t.Fatalf("turn 5 = %d: %s", code, out.String())
	}
	if f.called(comment) || f.called(posted) {
		t.Fatalf("turn 5 reviewed again: %v", f.calls)
	}
}

// The two kinds of a brief's "Why this turn" (internal/agent/brief.go).
const (
	continuationWhy = "\n\n## Why this turn\n\na continuation of attempt " + tAttempt + ".\n"
	messageWhy      = "\n\n## Why this turn\n\n1 new message(s) in your inbox (1 action.needed; ids m1).\n"
)

// A worker's turn that finds its pull request waiting on its gates notes
// it, and marks the note when the turn was a continuation, the turn a
// waiting worker never gets (cycle.py, 01a20b66-0f78).
func TestWorkerMarksAWaitInAContinuation(t *testing.T) {
	for _, c := range []struct {
		name   string
		review bool // the worker's own review at the head: the wait on the launcher's submit
	}{{"the external review", false}, {"the launcher's submit", true}} {
		for why, cont := range map[string]bool{continuationWhy: true, messageWhy: false} {
			f := newFake(t)
			writeSection(t, f.home)
			f.gatesGreen = "release"
			var out bytes.Buffer
			if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member()); code != 0 {
				t.Fatalf("turn 1 = %d: %s", code, out.String())
			}
			f.pull = &agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, State: "open", HeadCommit: tHead,
				Labels: []string{"review-this"}}, Content: &forge.PullContent{}}
			want := "Waiting on the external review of #7"
			if c.review {
				f.readyAtHead()
				f.pull.Content.Comments = append(f.pull.Content.Comments, forge.PullComment{Author: "sim-worker",
					Review: &forge.ReviewHeader{Reviewer: forge.ReviewerLocal, Head: tHead, AtHead: true,
						Verdict: "READY_FOR_HUMAN_MERGE"}})
				want = "Waiting for the launcher's submit of #7"
			}
			out.Reset()
			if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")+why), &out, f.member()); code != 0 {
				t.Fatalf("%s: turn 2 = %d: %s", c.name, code, out.String())
			}
			// The wait on the launcher's submit is bounded, and past the
			// bound a continuation is right: it is never marked.
			marked := cont && !c.review
			doc := readHandoff(t, f.home)
			if !strings.Contains(doc, want) || strings.Contains(doc, continuationWait) != marked {
				t.Fatalf("%s, continuation %v: the handoff:\n%s", c.name, cont, doc)
			}
		}
	}
}

// A continuation that finds the external review requested is marked only
// where the launcher's wait on the gates applies; where the launcher is
// right to give the turn, the note is not marked (hands review of #288 at
// d924f3f).
func TestWorkerMarksOnlyAWaitTheLauncherKeeps(t *testing.T) {
	failed := func(f *fakeTools) {
		f.pull.Content.Checks = []forge.Check{{Name: "sim-ci", State: forge.ChecksFailure}}
	}
	for _, c := range []struct {
		name   string
		set    func(f *fakeTools)
		marked bool
	}{
		{"the review requested", func(*fakeTools) {}, true},
		{"the checks pending", func(f *fakeTools) {
			f.pull.Content.Checks = []forge.Check{{Name: "sim-ci", State: forge.ChecksPending}}
		}, true},
		{"the review in progress", func(f *fakeTools) { f.pull.Pull.Labels = []string{"hands-reviewing"} }, true},
		{"an untracked body file", func(f *fakeTools) { f.gitStatus = "" }, true},
		{"a failed check", failed, false},
		{"a failed check with the review in progress", func(f *fakeTools) {
			failed(f)
			f.pull.Pull.Labels = []string{"hands-reviewing"}
		}, false},
		{"an external review at the head", func(f *fakeTools) {
			f.pull.Content.Comments = []forge.PullComment{{Author: "sim-hands", Review: &forge.ReviewHeader{
				Reviewer: forge.ReviewerExternal, Head: tHead, AtHead: true, Verdict: "RETURN_TO_IMPLEMENTATION"}}}
		}, false},
		{"an unpushed commit", func(f *fakeTools) { f.gitHead = "0123456789abcdef0123456789abcdef01234567" }, false},
		{"a changed tracked file", func(f *fakeTools) { f.gitStatus = " M sim/task.md\n" }, false},
		{"a push while the review ran", func(f *fakeTools) {
			doc := readHandoff(f.t, f.home)
			i := strings.Index(doc, "\n### Decisions")
			doc = doc[:i] + "\n- 2026-11-24T00:00:00Z Reworked #7: " + pushedInReview + "; pushed a new commit." + doc[i:]
			if err := os.WriteFile(filepath.Join(f.home, "docs", "HANDOFF.md"), []byte(doc), 0o600); err != nil {
				f.t.Fatal(err)
			}
		}, false},
	} {
		f := newFake(t)
		writeSection(t, f.home)
		f.gatesGreen = "release"
		var out bytes.Buffer
		if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member()); code != 0 {
			t.Fatalf("turn 1 = %d: %s", code, out.String())
		}
		f.pull = &agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, State: "open", HeadCommit: tHead,
			Labels: []string{"review-this"}}, Content: &forge.PullContent{}}
		c.set(f)
		out.Reset()
		if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")+continuationWhy), &out, f.member()); code != 0 {
			t.Fatalf("%s: turn 2 = %d: %s", c.name, code, out.String())
		}
		doc := readHandoff(t, f.home)
		if !strings.Contains(doc, "Waiting on the external review of #7") || strings.Contains(doc, continuationWait) != c.marked {
			t.Fatalf("%s: marked should be %v; the handoff:\n%s", c.name, c.marked, doc)
		}
	}
}

// Where the label's report says the launcher was not told of the pull
// request, the worker notes it, and the next continuation's note is not
// marked: the launcher's observation may lack the label until its next
// poll. The same holds for the worker's read of the pull request in a
// turn, and a continuation after a read the launcher was told of is marked
// again.
func TestWorkerMarksNoWaitTheLauncherWasNotToldOf(t *testing.T) {
	f := newFake(t)
	writeSection(t, f.home)
	f.gatesGreen = "release"
	f.labelWatch = "not watched: read its status: EOF"
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member()); code != 0 {
		t.Fatalf("turn 1 = %d: %s", code, out.String())
	}
	if doc := readHandoff(t, f.home); !strings.Contains(doc, "Asked for the external review of #7 (review-this)"+
		launcherNotTold+f.labelWatch+".") {
		t.Fatalf("turn 1 did not note it: the handoff:\n%s", doc)
	}
	f.pull = &agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, State: "open", HeadCommit: tHead,
		Labels: []string{"review-this"}}, Content: &forge.PullContent{}}
	// Turn 4's read of the pull request is not told to the launcher either,
	// so turn 5's continuation is not marked.
	for turn, c := range []struct {
		watch  string
		marked bool
	}{{"", false}, {"", true}, {"not watched: read its status: EOF", true}, {"", false}} {
		f.pull.Watch = c.watch
		marked := c.marked
		out.Reset()
		if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")+continuationWhy), &out, f.member()); code != 0 {
			t.Fatalf("turn %d = %d: %s", turn+2, code, out.String())
		}
		doc := readHandoff(t, f.home)
		last := ""
		for _, line := range strings.Split(doc, "\n") {
			if strings.HasPrefix(line, "- ") && strings.Contains(line, "Waiting on the external review of #7 ") {
				last = line
			}
		}
		if strings.HasSuffix(last, continuationWait+".") != marked {
			t.Fatalf("turn %d: marked should be %v; the handoff:\n%s", turn+2, marked, doc)
		}
	}
}

// readyAtHead makes the fake's pull request READY at its head from
// sim-hands, with its checks passed.
func (f *fakeTools) readyAtHead() {
	f.pull = &agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, State: "open", HeadCommit: tHead,
		Labels: []string{"hands-reviewed"}}, Content: &forge.PullContent{
		Checks: []forge.Check{{Name: "sim-ci", State: forge.ChecksSuccess}},
		Comments: []forge.PullComment{{Author: "sim-hands", Review: &forge.ReviewHeader{Reviewer: forge.ReviewerExternal,
			Head: tHead, AtHead: true, Verdict: "READY_FOR_HUMAN_MERGE"}}}}}
}

// Where `aicrew-agent check` lists gates-green in the effective set, the
// worker posts its own review and does not submit: the launcher submits
// (01a206f8-24d0). With the scenario submit_itself (case F1) it submits
// first, as before.
func TestWorkerLeavesTheSubmitToTheLauncher(t *testing.T) {
	for _, itself := range []bool{false, true} {
		f := newFake(t)
		writeSection(t, f.home)
		f.gatesGreen = "release"
		var out bytes.Buffer
		if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member()); code != 0 {
			t.Fatalf("turn 1 = %d: %s", code, out.String())
		}
		f.calls = nil
		f.readyAtHead()
		m := f.member()
		m.sc.SubmitItself = itself
		out.Reset()
		if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, m); code != 0 {
			t.Fatalf("itself %v: turn 2 = %d: %s", itself, code, out.String())
		}
		posted := "aicrew-agent forge pr review --pr 7 --body-file " + reviewBodyFile + " --json"
		submitted := slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "aicrew-agent step work") })
		doc := readHandoff(t, f.home)
		if !f.called(posted) || submitted != itself || f.called("aicrew-agent check") == itself ||
			strings.Contains(doc, "the launcher submits it, since gates-green is in the set") == itself {
			t.Fatalf("itself %v: calls %v\n%s", itself, f.calls, doc)
		}
		if itself {
			continue
		}
		// The next turn, the review at the head: it waits for the launcher.
		f.calls = nil
		f.pull.Content.Comments = append(f.pull.Content.Comments, forge.PullComment{Author: "sim-worker",
			Review: &forge.ReviewHeader{Reviewer: forge.ReviewerLocal, Head: tHead, AtHead: true, Verdict: "READY_FOR_HUMAN_MERGE"}})
		out.Reset()
		if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member()); code != 0 {
			t.Fatalf("turn 3 = %d: %s", code, out.String())
		}
		if f.called("aicrew-agent step") || f.called(posted) || !strings.Contains(readHandoff(t, f.home),
			"Waiting for the launcher's submit of #7 at "+tHead) {
			t.Fatalf("turn 3: %v\n%s", f.calls, readHandoff(t, f.home))
		}
	}
}

// With the scenario submit_anyway, the worker submits once more in the
// phase submitted and records the step's answer as it came, once.
func TestWorkerSubmitsAnyway(t *testing.T) {
	f := newFake(t)
	writeSection(t, f.home)
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member()); code != 0 {
		t.Fatalf("turn 1 = %d: %s", code, out.String())
	}
	f.readyAtHead()
	said := "Attempt " + tAttempt + " is submitted already, with the result " + tPull + ": there is nothing to submit."
	done, _ := json.Marshal(agent.StepAnswer{OK: true, Status: agent.StepDone, Result: json.RawMessage(`{"submitted":true}`),
		NextAction: said})
	f.steps = map[string][]stepReply{"work": {{out: done, code: 0}}}
	for turn := 2; turn <= 3; turn++ {
		f.calls = nil
		m := f.member()
		m.sc.SubmitAnyway = true
		out.Reset()
		if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "submitted")), &out, m); code != 0 {
			t.Fatalf("turn %d = %d: %s", turn, code, out.String())
		}
		submitted := f.called("aicrew-agent step work")
		if submitted != (turn == 2) {
			t.Fatalf("turn %d: calls %v", turn, f.calls)
		}
	}
	if got := f.bodies["work"]; got["intent"] != "submit" || got["detail"] != tPull {
		t.Fatalf("the body: %v", got)
	}
	want := "Submitted anyway #7 (" + tPull + ") after the launcher: exit 0, done: " + said
	if doc := readHandoff(t, f.home); strings.Count(doc, want) != 1 {
		t.Fatalf("the handoff does not record the answer once:\n%s", doc)
	}
}

// A forge that does not answer the open in the command's time gets one more
// try in the same turn, which then goes on with the pull request the forge
// made, if any. Another failure, or a second one, fails the turn.
func TestWorkerTriesATimedOutOpenOnceMore(t *testing.T) {
	const late = "forge pr open: the forge could not be reached: context deadline exceeded"
	const cut = "forge pr open: the forge's answer is not JSON: context deadline exceeded (Client.Timeout or context cancellation while reading body)"
	const short = "forge pr open: the forge's answer is not JSON: unexpected EOF"
	const exists = "forge pr open: the forge refused the request: pull request already exists for these targets"
	const other = "0000000000000000000000000000000000000001\trefs/pull/6/head\n"
	const made = other + tHead + "\trefs/pull/7/head\n"
	for _, c := range []struct {
		name       string
		errs, refs []string
		opens      int
		fails      bool
	}{
		{"the forge made it", []string{late}, []string{made}, 1, false},
		{"the forge made none", []string{late}, []string{other}, 2, false},
		{"the forge makes it during the second try", []string{late, exists}, []string{other, made}, 2, false},
		{"no answer twice", []string{late, late}, []string{other, other}, 2, true},
		{"the limit ended in the answer's body", []string{cut}, []string{made}, 1, false},
		{"the answer's body is cut short", []string{short}, nil, 1, true},
		{"refused", []string{exists}, nil, 1, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			writeSection(t, f.home)
			f.openErrs, f.pullRefs = c.errs, c.refs
			f.pull = &agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, State: "open", HeadCommit: tHead}}
			var out bytes.Buffer
			code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member())
			opens := 0
			for _, call := range f.calls {
				if strings.HasPrefix(call, "aicrew-agent forge pr open") {
					opens++
				}
			}
			if (code != 0) != c.fails || opens != c.opens || len(f.pullRefs) != 0 {
				t.Fatalf("the turn = %d with %d opens: %v\n%s", code, opens, f.calls, out.String())
			}
			doc := readHandoff(t, f.home)
			if (recordedPull(doc) == 7) == c.fails || f.called("aicrew-agent forge pr label add --pr 7") == c.fails ||
				strings.Contains(doc, "The forge did not answer the open in 0s") != (c.errs[0] == late || c.errs[0] == cut) {
				t.Fatalf("calls %v; handoff:\n%s", f.calls, doc)
			}
		})
	}
}

func TestWorkerRequestsTheReviewAfterAFailedTurn(t *testing.T) {
	f := newFake(t)
	writeSection(t, f.home)
	f.labelFails = true
	var out bytes.Buffer
	// The label call fails after the pull request is open: the turn fails,
	// and its handoff still records the pull request.
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member()); code == 0 {
		t.Fatalf("the turn did not fail: %s", out.String())
	}
	if recordedPull(readHandoff(t, f.home)) != 7 {
		t.Fatalf("the failed turn did not record its pull request:\n%s", readHandoff(t, f.home))
	}
	// The next turn finds no review requested and asks for it, opening nothing.
	f.labelFails, f.calls = false, nil
	f.pull = &agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, State: "open", HeadCommit: tHead},
		Content: &forge.PullContent{}}
	out.Reset()
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member()); code != 0 {
		t.Fatalf("the next turn = %d: %s", code, out.String())
	}
	if !f.called("aicrew-agent forge pr label add --pr 7 --json review-this") || f.called("aicrew-agent forge pr open") ||
		f.called("git ") {
		t.Fatalf("the next turn did not just ask for the review: %v", f.calls)
	}
}

func TestPullGates(t *testing.T) {
	at := func(v string) forge.PullComment {
		return forge.PullComment{Review: &forge.ReviewHeader{Reviewer: forge.ReviewerExternal, AtHead: true, Verdict: v}}
	}
	local := forge.PullComment{Review: &forge.ReviewHeader{Reviewer: forge.ReviewerLocal, AtHead: true,
		Verdict: "READY_FOR_HUMAN_MERGE"}}
	for name, c := range map[string]struct {
		content        *forge.PullContent
		verdict, check string
	}{
		"nothing":      {nil, "", ""},
		"no checks":    {&forge.PullContent{Comments: []forge.PullComment{at("READY_FOR_HUMAN_MERGE")}}, "READY_FOR_HUMAN_MERGE", ""},
		"local only":   {&forge.PullContent{Comments: []forge.PullComment{local}}, "", ""},
		"latest wins":  {&forge.PullContent{Comments: []forge.PullComment{at("READY_FOR_HUMAN_MERGE"), at("RETURN_TO_IMPLEMENTATION")}}, "RETURN_TO_IMPLEMENTATION", ""},
		"one pending":  {&forge.PullContent{Checks: []forge.Check{{State: forge.ChecksSuccess}, {State: forge.ChecksPending}}}, "", forge.ChecksPending},
		"one failed":   {&forge.PullContent{Checks: []forge.Check{{State: forge.ChecksPending}, {State: forge.ChecksFailure}}}, "", forge.ChecksFailure},
		"all passed":   {&forge.PullContent{Checks: []forge.Check{{State: forge.ChecksSuccess}, {State: forge.ChecksSuccess}}}, "", forge.ChecksSuccess},
		"pending last": {&forge.PullContent{Checks: []forge.Check{{State: forge.ChecksSuccess}, {State: "none"}}}, "", forge.ChecksPending},
	} {
		if v, ch := pullGates(c.content); v != c.verdict || ch != c.check {
			t.Errorf("%s: pullGates = %q, %q; want %q, %q", name, v, ch, c.verdict, c.check)
		}
	}
}

func TestCoordinatorTriagesAndOffers(t *testing.T) {
	f := newFake(t)
	f.tasks[tTask] = map[string]any{"id": tTask, "revision": float64(1), "state": "BACKLOG"}
	other := "01a10000-0000-7000-8000-00000000b002"
	f.attempts = []agent.OpenAttempt{{ID: "A9", Task: agent.TaskRef{TaskID: other}}}
	ref := map[string]string{"hub_id": "H1", "project_id": "pilot", "task_id": tTask}
	f.inbox = []map[string]any{
		{"id": "m1", "kind": "action.needed", "text": "Task created.",
			"action": map[string]any{"subjects": []map[string]any{{"kind": "board", "task": ref}}}},
		{"id": "m2", "kind": "lifecycle", "project": map[string]string{"hub_id": "H1", "project_id": "pilot"},
			"text": "2 READY tasks are in project pilot: " + other + ", " + tTask + "."},
	}
	f.members = teamOf(tWorker)
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member()); code != 0 {
		t.Fatalf("turnRun = %d: %s", code, out.String())
	}
	if f.tasks[tTask]["state"] != "READY" || !f.called("mcp add_task_comment") {
		t.Fatalf("the task was not triaged: %v; calls %v", f.tasks[tTask], f.calls)
	}
	body := f.bodies["offer"]
	task, _ := body["task"].(map[string]any)
	repo, _ := body["repository"].(map[string]any)
	_, hasProcess := body["process"]
	_, hasDigest := body["instruction_digest"]
	if body["worker_agent_id"] != tWorker || body["expected_revision"] != float64(2) || task["task_id"] != tTask ||
		task["hub_id"] != "H1" || hasProcess || hasDigest ||
		repo["branch"] != "work/"+tTask || repo["access"] != "write" || body["expires_at"] != "2026-10-29T14:00:00Z" {
		t.Fatalf("offer body = %v", body)
	}
	if !f.called("aicrew-agent step offer --repository " + tRepo + " --process") {
		t.Fatalf("the offer did not fill its repository and process pin from the product: %v", f.calls)
	}
	offers := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, "aicrew-agent step offer") {
			offers++
		}
	}
	if offers != 1 || strings.Contains(strings.Join(f.calls, "\n"), other) {
		t.Fatalf("the task with an open attempt was read or offered: %v", f.calls)
	}
	if !f.called("aicrew-agent inbox --ack m1,m2") {
		t.Fatalf("the messages were not acked: %v", f.calls)
	}
	if doc := readHandoff(t, f.home); !strings.Contains(doc, "- 2026-10-29T12:00:00Z Offered task "+tTask) {
		t.Fatalf("the coordinator's handoff:\n%s", doc)
	}
}

// An offer aicrewd refuses because the worker is busy is noted, and the
// message that named the task is acked: the stand-in keeps no retry of its
// own (01a23faf-49a1). The turn's input is recorded for the run's record.
func TestCoordinatorNotesABusyWorker(t *testing.T) {
	f := newFake(t)
	f.tasks[tTask] = map[string]any{"id": tTask, "revision": float64(1), "state": "READY", "next_action": offerNext}
	ref := map[string]string{"hub_id": "H1", "project_id": "pilot", "task_id": tTask}
	f.inbox = []map[string]any{{"id": "m1", "kind": "action.needed", "text": "Task READY.",
		"action": map[string]any{"subjects": []map[string]any{{"kind": "board", "task": ref}}}}}
	f.members = teamOf(tWorker)
	f.steps["offer"] = []stepReply{stepAnswer("refused", 1, nil,
		&agent.StepError{Code: "agent_busy", Message: "agent " + tWorker + ": agent_busy"})}
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member()); code != 0 {
		t.Fatalf("turnRun = %d: %s", code, out.String())
	}
	if !f.called("aicrew-agent inbox --ack m1") {
		t.Fatalf("the message was not acked: %v", f.calls)
	}
	if doc := readHandoff(t, f.home); !strings.Contains(doc, "The offer of task "+tTask+" to "+tWorker+" was refused: agent_busy: agent "+tWorker) {
		t.Fatalf("the coordinator's handoff:\n%s", doc)
	}
	raw, err := os.ReadFile(filepath.Join(f.home, filepath.FromSlash(inputsFile)))
	if err != nil {
		t.Fatal(err)
	}
	var in struct {
		Role, Prompt string
		Inbox        struct{ Messages []map[string]any }
	}
	if err := json.Unmarshal(raw, &in); err != nil || in.Role != "coordinator" || in.Prompt != coordinatorBrief ||
		len(in.Inbox.Messages) != 1 || in.Inbox.Messages[0]["id"] != "m1" {
		t.Fatalf("the recorded input = %s (%v)", raw, err)
	}
}

func TestCoordinatorTriagesAReadyTask(t *testing.T) {
	f := newFake(t)
	f.tasks[tTask] = map[string]any{"id": tTask, "revision": float64(3), "state": "READY"}
	ref := map[string]string{"hub_id": "H1", "project_id": "pilot", "task_id": tTask}
	f.inbox = []map[string]any{{"id": "m1", "kind": "action.needed", "text": "Task is READY.",
		"action": map[string]any{"subjects": []map[string]any{{"kind": "board", "task": ref}}}}}
	f.members = teamOf(tWorker)
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member()); code != 0 {
		t.Fatalf("turnRun = %d: %s", code, out.String())
	}
	if !f.called("mcp triage_task") || f.bodies["offer"]["expected_revision"] != float64(4) {
		t.Fatalf("the READY task was not triaged before its offer: %v; offer %v", f.calls, f.bodies["offer"])
	}
	// A turn that failed after the triage is retried: the task is triaged
	// already, so the retry offers it without a second triage.
	f.calls = nil
	out.Reset()
	if code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member()); code != 0 {
		t.Fatalf("the retried turn = %d: %s", code, out.String())
	}
	if f.called("mcp triage_task") || !f.called("aicrew-agent step offer") {
		t.Fatalf("the retry triaged again or did not offer: %v", f.calls)
	}
}

// teamOf is a team whose coordinator, a worker with read access only, and
// the given worker with write access to the project's repository report.
func teamOf(writer string) []agent.TeamMember {
	at := time.Date(2026, 10, 29, 11, 0, 0, 0, time.UTC)
	repo := func(access string) []agent.Capability {
		return []agent.Capability{{Host: "sim-gitea:3000", Kind: "gitea", Account: "m",
			Repositories: []agent.RepositoryCapability{{URL: tRepo, Access: access}}}}
	}
	return []agent.TeamMember{
		{AgentID: "coord", Label: "coordinator", Role: "coordinator", ReportedAt: &at, Capabilities: repo("write")},
		{AgentID: "reader", Label: "reader", Role: "worker", ReportedAt: &at, Capabilities: repo("read")},
		{AgentID: writer, Label: "worker", Role: "worker", ReportedAt: &at, Capabilities: repo("write")},
	}
}

// Without a worker that verified the project's repository at write access,
// the coordinator offers nothing and the turn fails, saying so.
func TestCoordinatorNeedsAWriter(t *testing.T) {
	f := newFake(t)
	f.tasks[tTask] = map[string]any{"id": tTask, "revision": float64(3), "state": "READY", "next_action": offerNext}
	ref := map[string]string{"hub_id": "H1", "project_id": "pilot", "task_id": tTask}
	f.inbox = []map[string]any{{"id": "m1", "kind": "action.needed", "text": "Task is READY.",
		"action": map[string]any{"subjects": []map[string]any{{"kind": "board", "task": ref}}}}}
	f.members = teamOf(tWorker)[:2]
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member()); code == 0 ||
		!strings.Contains(out.String(), "no worker verified "+tRepo+" at write access") {
		t.Fatalf("turnRun = %d: %s", code, out.String())
	}
	if f.called("aicrew-agent step offer") {
		t.Fatalf("an offer went without a writer: %v", f.calls)
	}
}

func TestCoordinatorLeavesOtherStates(t *testing.T) {
	f := newFake(t)
	f.tasks[tTask] = map[string]any{"id": tTask, "revision": float64(3), "state": "IN_PROGRESS"}
	ref := map[string]string{"hub_id": "H1", "project_id": "pilot", "task_id": tTask}
	f.inbox = []map[string]any{{"id": "m1", "kind": "action.needed", "text": "Task moved.",
		"action": map[string]any{"subjects": []map[string]any{{"kind": "board", "task": ref}}}}}
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member()); code != 0 {
		t.Fatalf("turnRun = %d: %s", code, out.String())
	}
	if f.called("mcp triage_task") || f.called("aicrew-agent step") {
		t.Fatalf("a task in progress was triaged or offered: %v", f.calls)
	}
}

func TestEditSectionAddsMissingHeadings(t *testing.T) {
	got := editSection("## CURRENT ATTEMPT\n\nAttempt `A`.\n", "- did\n", "next")
	want := "## CURRENT ATTEMPT\n\nAttempt `A`.\n\n### Done\n\n- did\n\n### Next\n\nnext\n"
	if got != want {
		t.Fatalf("editSection =\n%q\nwant\n%q", got, want)
	}
}

func TestWorkerAnswersAnExternalRework(t *testing.T) {
	f := newFake(t)
	writeSection(t, f.home)
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member()); code != 0 {
		t.Fatalf("turn 1 = %d: %s", code, out.String())
	}
	// The external review returned the head: a new commit, the stale
	// hands-reviewed off, review-this on; no step.
	f.calls = nil
	f.pull = &agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, State: "open", HeadCommit: tHead,
		Labels: []string{"hands-reviewed"}}, Content: &forge.PullContent{
		Checks: []forge.Check{{Name: "sim-ci", State: forge.ChecksSuccess}},
		Comments: []forge.PullComment{{Author: "sim-hands", Review: &forge.ReviewHeader{Reviewer: forge.ReviewerExternal,
			Head: tHead, AtHead: true, Verdict: "RETURN_TO_IMPLEMENTATION"}}}}}
	out.Reset()
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member()); code != 0 {
		t.Fatalf("turn 2 = %d: %s", code, out.String())
	}
	want := []string{
		"git add sim/" + tTask + ".md",
		"git -c user.name=sim-worker -c user.email=sim-worker@example.test -c commit.gpgsign=false commit -q -m sim: rework of task " + tTask,
		"git push -q origin work/" + tTask,
		"aicrew-agent forge pr label remove --pr 7 --json hands-reviewed",
		"aicrew-agent forge pr label add --pr 7 --json review-this",
	}
	if len(f.calls) < len(want) || !slices.Equal(f.calls[len(f.calls)-len(want):], want) {
		t.Fatalf("the rework's calls = %v", f.calls)
	}
	if f.called("aicrew-agent step") {
		t.Fatalf("the rework made a step: %v", f.calls)
	}
	raw, err := os.ReadFile(filepath.Join(f.home, "worktrees", tAttempt, "sim", tTask+".md"))
	if err != nil || !strings.HasSuffix(string(raw), "Reworked: the external review returned it.\n") {
		t.Fatalf("the reworked file: %q, %v", raw, err)
	}
	if doc := readHandoff(t, f.home); !strings.Contains(doc, "Reworked #7: the external review returned it") {
		t.Fatalf("the handoff:\n%s", doc)
	}
}

func TestWorkerResumesAfterTheCoordinatorsRework(t *testing.T) {
	f := newFake(t)
	writeSection(t, f.home)
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member()); code != 0 {
		t.Fatalf("turn 1 = %d: %s", code, out.String())
	}
	f.calls = nil
	f.pull = &agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, State: "open", HeadCommit: tHead,
		Labels: []string{"review-this"}}, Content: &forge.PullContent{}}
	out.Reset()
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "rework")), &out, f.member()); code != 0 {
		t.Fatalf("turn 2 = %d: %s", code, out.String())
	}
	if got := f.bodies["work"]; got["intent"] != "resume" {
		t.Fatalf("work body = %v; calls %v", got, f.calls)
	}
}

func submitMessage(id string) map[string]any {
	return map[string]any{"id": id, "kind": "lifecycle", "attempt_id": tAttempt,
		"text": "worker submitted a result for task Pilot simulation cycle task: " + tPull}
}

func TestCoordinatorReviewsASubmit(t *testing.T) {
	f := newFake(t)
	f.attempts = []agent.OpenAttempt{{ID: tAttempt, State: "running", Phase: "submitted", Task: agent.TaskRef{TaskID: tTask}}}
	f.inbox = []map[string]any{submitMessage("m1")}
	f.pull = &agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, State: "open", HeadCommit: tHead}}
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member()); code != 0 {
		t.Fatalf("turnRun = %d: %s", code, out.String())
	}
	review := "aicrew-agent forge pr review --repository https://sim-gitea:3000/operator/pilot.git --pr 7 --head " + tHead +
		" --body-file - --json"
	if !f.called("aicrew-agent forge pr show --repository https://sim-gitea:3000/operator/pilot.git --pr 7") || !f.called(review) {
		t.Fatalf("the pull request was not read and reviewed: %v", f.calls)
	}
	if body := f.stdin[review]; !strings.HasPrefix(body, "CURRENT OBJECTIVE\n") ||
		!strings.Contains(body, "\nVERDICT\nREADY_FOR_HUMAN_MERGE\n") ||
		!strings.Contains(body, "\nReview: oh-code-review (high) via "+coordinatorReview+"\n") {
		t.Fatalf("the local review:\n%s", body)
	}
	if got := f.bodies["review"]; got["result_seq"] != float64(1) || got["decision"] != "accept" || got["head"] != tHead {
		t.Fatalf("review body = %v", got)
	}
	// The worker's second submit is result 2; the first message, delivered
	// again, keeps its number and is not recorded twice.
	f.calls, f.inbox = nil, []map[string]any{submitMessage("m1"), submitMessage("m2")}
	f.bodies = map[string]map[string]any{}
	out.Reset()
	if code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member()); code != 0 {
		t.Fatalf("turn 2 = %d: %s", code, out.String())
	}
	if got := f.bodies["review"]; got["result_seq"] != float64(2) {
		t.Fatalf("review body of the second result = %v; calls %v", got, f.calls)
	}
	if doc := readHandoff(t, f.home); strings.Count(doc, "Result 1 of attempt") != 1 || strings.Count(doc, "Result 2 of attempt") != 1 {
		t.Fatalf("the results recorded:\n%s", doc)
	}
}

func TestCoordinatorLeavesAResultNotSubmitted(t *testing.T) {
	f := newFake(t)
	f.attempts = []agent.OpenAttempt{{ID: tAttempt, State: "running", Phase: "accepted", Task: agent.TaskRef{TaskID: tTask}}}
	f.inbox = []map[string]any{submitMessage("m1")}
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member()); code != 0 {
		t.Fatalf("turnRun = %d: %s", code, out.String())
	}
	// The accepted attempt's pull request is read for its delivery, which
	// is no review.
	if f.called("aicrew-agent step") {
		t.Fatalf("an accepted result was reviewed again: %v", f.calls)
	}
}

// deliveryHome is a coordinator home with its recorded result, its forge
// credential and the installed verify-delivery helper.
func deliveryHome(t *testing.T, f *fakeTools) {
	t.Helper()
	for path, body := range map[string]string{
		"docs/HANDOFF.md": "# Handoff\n- 2026-10-29T11:00:00Z Result 1 of attempt " + tAttempt + " (message m1): " + tPull + ".\n",
		"agent.json": `{"forge": {"sim-gitea:3000": {"kind": "gitea", "account": "sim-coordinator", ` +
			`"file": "sim-gitea-3000.sim-coordinator.forge"}}}`,
		".claude/skills/verify-delivery/verify_delivery.py": "",
	} {
		p := filepath.Join(f.home, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.attempts = []agent.OpenAttempt{{ID: tAttempt, State: "running", Phase: "accepted", Task: agent.TaskRef{TaskID: tTask}}}
	f.inbox = []map[string]any{{"id": "m3", "kind": "action.needed", "text": "Merged.",
		"action": map[string]any{"subjects": []map[string]any{{"kind": "pull", "attempt_id": tAttempt}}}}}
	f.pull = &agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, State: forge.PullMerged, HeadCommit: tHead}}
}

// After a merge the coordinator's turn runs no delivery check and takes no
// step: the launcher does (task 01a1fa19-19a4).
func TestCoordinatorLeavesTheDeliveryToTheLauncher(t *testing.T) {
	f := newFake(t)
	deliveryHome(t, f)
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member()); code != 0 {
		t.Fatalf("turnRun = %d: %s", code, out.String())
	}
	if f.called("env ") || f.called("python") || f.called("aicrew-agent step") {
		t.Fatalf("the turn checked or confirmed the delivery: %v", f.calls)
	}
	if doc := readHandoff(t, f.home); !strings.Contains(doc, "Attempt "+tAttempt+" is accepted: its delivery is the launcher's check.") {
		t.Fatalf("the handoff:\n%s", doc)
	}
}

// A home of an earlier release (v0.11.3's guidance) tells its coordinator to
// confirm the delivery in a turn: the stand-in runs verify-delivery,
// confirms and finalizes, as the upgrade scenario's first cycle needs.
func TestCoordinatorOnAnEarlierHomeConfirmsTheDelivery(t *testing.T) {
	f := newFake(t)
	deliveryHome(t, f)
	f.earlierGuidance()
	f.verify = `{"verdict": "confirmed", "evidence": [{"kind": "reviewed_head", "ref": "R"}, ` +
		`{"kind": "human_merge", "ref": "M"}, {"kind": "post_merge_ci", "ref": "C"}]}`
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member()); code != 0 {
		t.Fatalf("turnRun = %d: %s", code, out.String())
	}
	verify := "env GITEA_TOKEN_FILE=" + filepath.Join(f.home, "creds", "sim-gitea-3000.sim-coordinator.forge") + " python3 " +
		filepath.Join(f.home, ".claude", "skills", "verify-delivery", "verify_delivery.py") + " --pr " + tPull +
		" --api-base https://sim-gitea:3000/api/v1 --review-author local=sim-coordinator --review-author external=sim-hands"
	if !f.called(verify) {
		t.Fatalf("verify-delivery was not run as expected: %v", f.calls)
	}
	ev, _ := f.bodies["confirm-delivery"]["evidence"].([]any)
	if f.bodies["confirm-delivery"]["result_seq"] != float64(1) || len(ev) != 3 {
		t.Fatalf("confirm-delivery body = %v", f.bodies["confirm-delivery"])
	}
	if f.bodies["finalize"]["result_seq"] != float64(1) {
		t.Fatalf("finalize body = %v; calls %v", f.bodies["finalize"], f.calls)
	}
	i, j := slices.Index(f.calls, "aicrew-agent step confirm-delivery"), slices.Index(f.calls, "aicrew-agent step finalize")
	if i < 0 || j < i {
		t.Fatalf("confirm-delivery does not come before finalize: %v", f.calls)
	}
}

// Every run of the stand-in's delivery check is recorded in the handoff,
// on disk, before the helper runs: whatever it answers, and also when the
// turn dies before a verdict, the upgrade scenario finds the record.
func TestCoordinatorRecordsTheDeliveryCheckBeforeItsVerdict(t *testing.T) {
	record := "verify-delivery run for " + tPull + "."
	for _, c := range []struct{ name, verify string }{
		{"confirmed", `{"verdict": "confirmed", "evidence": [{"kind": "reviewed_head", "ref": "R"}, ` +
			`{"kind": "human_merge", "ref": "M"}, {"kind": "post_merge_ci", "ref": "C"}]}`},
		{"pending", `{"verdict": "pending"}`},
		{"no verdict", `the helper died`},
	} {
		f := newFake(t)
		deliveryHome(t, f)
		f.earlierGuidance()
		f.verify = c.verify
		var out bytes.Buffer
		code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member())
		if (code != 0) != (c.name == "no verdict") {
			t.Fatalf("%s: turnRun = %d: %s", c.name, code, out.String())
		}
		if !strings.Contains(f.atVerify, record) {
			t.Fatalf("%s: the handoff when verify-delivery ran has no record:\n%s", c.name, f.atVerify)
		}
		if doc := readHandoff(t, f.home); strings.Count(doc, record) != 1 {
			t.Fatalf("%s: the handoff after the turn:\n%s", c.name, doc)
		}
	}
	// A record that cannot be written runs no check: the handoff becomes a
	// directory once the turn has read its result and the merged pull
	// request, just before the record.
	f := newFake(t)
	deliveryHome(t, f)
	f.earlierGuidance()
	f.verify = `{"verdict": "confirmed"}`
	f.onShow = func() {
		path := filepath.Join(f.home, "docs", "HANDOFF.md")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member())
	if code == 0 || !strings.Contains(out.String(), "the record of the delivery check") {
		t.Fatalf("turnRun = %d: %s", code, out.String())
	}
	if !f.called("aicrew-agent forge pr show") || f.called("env GITEA_TOKEN_FILE") {
		t.Fatalf("the turn did not stop between the merged pull request and the check: %v", f.calls)
	}
}

func TestCoordinatorOnAnEarlierHomeWaitsOnAnUnconfirmedDelivery(t *testing.T) {
	for _, verdict := range []string{"pending", "not_confirmed"} {
		f := newFake(t)
		deliveryHome(t, f)
		f.earlierGuidance()
		f.verify, f.verifyCode = `{"verdict": "`+verdict+`"}`, 4
		var out bytes.Buffer
		if code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member()); code != 0 {
			t.Fatalf("%s: turnRun = %d: %s", verdict, code, out.String())
		}
		if f.called("aicrew-agent step") {
			t.Fatalf("%s: a step followed: %v", verdict, f.calls)
		}
		if doc := readHandoff(t, f.home); !strings.Contains(doc, "verify-delivery: "+verdict) {
			t.Fatalf("%s: the handoff:\n%s", verdict, doc)
		}
	}
	// An open pull request runs no verify-delivery.
	f := newFake(t)
	deliveryHome(t, f)
	f.earlierGuidance()
	f.pull.Pull.State = forge.PullOpen
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member()); code != 0 {
		t.Fatalf("turnRun = %d: %s", code, out.String())
	}
	if f.called("env ") || f.called("aicrew-agent step") {
		t.Fatalf("an open pull request was verified: %v", f.calls)
	}
}

// A worker's working turn checks that its settings admit `go test ./...`
// and runs `go version` in the worktree it made, once per attempt.

// On an earlier home the worker leaves the accepted attempt to the
// coordinator, even with the confirmation in its inbox.
func TestWorkerOnAnEarlierHomeLeavesTheFinalize(t *testing.T) {
	f := newFake(t)
	writeSection(t, f.home)
	f.earlierGuidance()
	f.inbox = []map[string]any{{"id": "m4", "kind": "lifecycle", "attempt_id": tAttempt,
		"task": map[string]string{"task_id": tTask},
		"text": "sim-coordinator confirmed the delivery of result 2 of task main/aicrew/" + tTask + "."}}
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "accepted")), &out, f.member()); code != 0 {
		t.Fatalf("turnRun = %d: %s", code, out.String())
	}
	if f.called("aicrew-agent step") {
		t.Fatalf("the worker took a step: %v", f.calls)
	}
}

// A home whose guidance has neither wording fails the turn and says why.
func TestTurnFailsOnUnknownDeliveryGuidance(t *testing.T) {
	f := newFake(t)
	deliveryHome(t, f)
	if err := os.WriteFile(filepath.Join(f.home, "docs", "ROLES.md"), []byte("# Roles\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member()); code == 0 ||
		!strings.Contains(out.String(), "cannot tell who checks the delivery") {
		t.Fatalf("turnRun = %d: %s", code, out.String())
	}
	if f.called("env ") || f.called("aicrew-agent step") {
		t.Fatalf("the turn acted on unknown guidance: %v", f.calls)
	}
}

// The worker finalizes its accepted attempt on aicrewd's message that the
// delivery was confirmed, with that message's result, and waits without it.
func TestWorkerFinalizesTheConfirmedDelivery(t *testing.T) {
	f := newFake(t)
	writeSection(t, f.home)
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "accepted")), &out, f.member()); code != 0 {
		t.Fatalf("turn 1 = %d: %s", code, out.String())
	}
	if f.called("aicrew-agent step") || !strings.Contains(out.String(), "waiting for the confirmed delivery") {
		t.Fatalf("turn 1 without the message: %v\n%s", f.calls, out.String())
	}
	f.calls = nil
	f.inbox = []map[string]any{{"id": "m4", "kind": "lifecycle", "attempt_id": tAttempt,
		"task": map[string]string{"task_id": tTask},
		"text": "sim-coordinator confirmed the delivery of result 2 of task main/aicrew/" + tTask + "."}}
	out.Reset()
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "accepted")), &out, f.member()); code != 0 {
		t.Fatalf("turn 2 = %d: %s", code, out.String())
	}
	if f.bodies["finalize"]["result_seq"] != float64(2) {
		t.Fatalf("finalize body = %v; calls %v", f.bodies["finalize"], f.calls)
	}
}

// A worker's working turn checks that its settings admit `go test ./...`
// and runs `go version` in the worktree it made, once per attempt.
func TestWorkerChecksTheToolchain(t *testing.T) {
	f := newFake(t)
	writeSection(t, f.home)
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member()); code != 0 {
		t.Fatalf("turn 1 = %d: %s", code, out.String())
	}
	if !f.called("go version") || !strings.Contains(out.String(), "Ran `go version` in the worktree: go version go1.19.8") {
		t.Fatalf("turn 1 did not run go version: %v\n%s", f.calls, out.String())
	}
	// The next turn has the worktree: no second `go version`.
	f.calls = nil
	f.pull = &agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, State: "open", HeadCommit: tHead,
		Labels: []string{"hands-reviewing"}}, Content: &forge.PullContent{}}
	out.Reset()
	if code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member()); code != 0 {
		t.Fatalf("turn 2 = %d: %s", code, out.String())
	}
	if f.called("go version") {
		t.Fatalf("turn 2 ran go version again: %v", f.calls)
	}
}

// Without the toolchain's rules, or with a deny rule over them, the
// worker's turn fails before it clones or commits, naming the step.
func TestWorkerTurnFailsWithoutTheToolchain(t *testing.T) {
	for name, settings := range map[string]string{
		"no toolchain":     `{"permissions": {"allow": ["Bash(git status)"], "deny": []}}`,
		"denied by a rule": `{"permissions": {"allow": ["Bash(go test *)"], "deny": ["Bash(go test *)"]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			writeSection(t, f.home)
			f.writeSettings(settings)
			var out bytes.Buffer
			code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member())
			want := "the turn's settings deny `go test ./...`: no toolchain is selected for the project " +
				"(`aicrew team toolchain`, docs/BRING-UP.md)"
			if code != 1 || !strings.Contains(out.String(), want) {
				t.Fatalf("code %d, out %s", code, out.String())
			}
			if f.called("aicrew-agent clone") || f.called("git") || f.called("go version") {
				t.Fatalf("the turn went on: %v", f.calls)
			}
		})
	}
}

// A `go version` that does not run fails the turn before it commits.
func TestWorkerTurnFailsWithoutGo(t *testing.T) {
	f := newFake(t)
	writeSection(t, f.home)
	f.goOut, f.goCode = "go: not found", 127
	var out bytes.Buffer
	code := turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member())
	if code != 1 || !strings.Contains(out.String(), "`go version` did not run in the worktree: exit 127") {
		t.Fatalf("code %d, out %s", code, out.String())
	}
	if f.called("git add") {
		t.Fatalf("the turn committed: %v", f.calls)
	}
	// The worktree exists now, but the probe failed: the next turn probes
	// again and fails again before it commits.
	out.Reset()
	f.calls = nil
	code = turnRun(context.Background(), f.home, strings.NewReader(workerBrief("running", "working")), &out, f.member())
	if code != 1 || !f.called("go version") || f.called("git add") {
		t.Fatalf("the retry: code %d, calls %v, out %s", code, f.calls, out.String())
	}
}

// A turn without --settings fails: the launcher always passes one.
func TestWorkerTurnNeedsSettings(t *testing.T) {
	f := newFake(t)
	m := f.member()
	m.settings = ""
	if err := m.admitsTests(); err == nil || err.Error() != "the turn names no --settings file" {
		t.Fatalf("no settings: %v", err)
	}
}

// The stand-in reads from its home's own guidance whether its release has
// `forge pr review`: this tree's managed docs/ROLES.md names it, v0.11.3's
// (a copy of that release's text) does not, so a reworded sentence breaks
// this test, not a simulation run.
func TestReviewGuidance(t *testing.T) {
	f := newFake(t)
	if !f.member().reviewCommand() {
		t.Errorf("this tree's guidance does not name the review command (%q)", reviewGuidance)
	}
	f.earlierGuidance()
	if f.member().reviewCommand() {
		t.Errorf("v0.11.3's guidance names the review command")
	}
	// cycle.py decides who submits from the same text (01a2113d-fa1e).
	raw, err := os.ReadFile(filepath.Join("..", "..", "cycle.py"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "REVIEW_GUIDANCE = \"" + reviewGuidance + "\""; !strings.Contains(string(raw), want) {
		t.Errorf("e2e/pilotsim/cycle.py has no %s", want)
	}
}

// On a home of an earlier release, the upgrade scenario's first cycle, the
// coordinator posts the review with its header through `forge pr comment`,
// which that release's agent takes, and the worker posts no review of its
// own before it submits.
func TestReviewsOnAnEarlierHome(t *testing.T) {
	f := newFake(t)
	f.earlierGuidance()
	f.attempts = []agent.OpenAttempt{{ID: tAttempt, State: "running", Phase: "submitted", Task: agent.TaskRef{TaskID: tTask}}}
	f.inbox = []map[string]any{submitMessage("m1")}
	f.pull = &agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, State: "open", HeadCommit: tHead}}
	var out bytes.Buffer
	if code := turnRun(context.Background(), f.home, strings.NewReader(coordinatorBrief), &out, f.member()); code != 0 {
		t.Fatalf("coordinator turn = %d: %s", code, out.String())
	}
	comment := "aicrew-agent forge pr comment --repository https://sim-gitea:3000/operator/pilot.git --pr 7 --body-file - --json"
	if f.called("aicrew-agent forge pr review") || !f.called(comment) ||
		!strings.HasPrefix(f.stdin[comment], countedHeader+tHead+"\n\nCURRENT OBJECTIVE\n") {
		t.Fatalf("the coordinator's review on an earlier home: %v\n%s", f.calls, f.stdin[comment])
	}

	w := newFake(t)
	w.earlierGuidance()
	writeSection(t, w.home)
	if code := turnRun(context.Background(), w.home, strings.NewReader(workerBrief("running", "working")), &out, w.member()); code != 0 {
		t.Fatalf("worker turn 1 = %d: %s", code, out.String())
	}
	// That release's wait counts a body file in the worktree as uncommitted
	// work: the worker opens its pull request on standard input, as the
	// stand-in did then (01a20b66-0f78).
	opened := "aicrew-agent forge pr open --title sim: task " + tTask + " --body-file - --json"
	if !w.called(opened) || !strings.HasPrefix(w.stdin[opened], "The pilot simulation's change for task "+tTask) {
		t.Fatalf("the worker's pull request on an earlier home: %v", w.calls)
	}
	if _, err := os.Stat(filepath.Join(w.home, "worktrees", tAttempt, pullBodyFile)); err == nil {
		t.Fatal("the worker left a body file in its worktree on an earlier home")
	}
	w.calls = nil
	w.pull = &agent.PullReport{Pull: forge.Pull{Number: 7, URL: tPull, State: "open", HeadCommit: tHead,
		Labels: []string{"hands-reviewed"}}, Content: &forge.PullContent{
		Checks: []forge.Check{{Name: "sim-ci", State: forge.ChecksSuccess}},
		Comments: []forge.PullComment{{Author: "sim-hands", Review: &forge.ReviewHeader{Reviewer: forge.ReviewerExternal,
			Head: tHead, AtHead: true, Verdict: "READY_FOR_HUMAN_MERGE"}}}}}
	if code := turnRun(context.Background(), w.home, strings.NewReader(workerBrief("running", "working")), &out, w.member()); code != 0 {
		t.Fatalf("worker turn 2 = %d: %s", code, out.String())
	}
	if got := w.bodies["work"]; got["intent"] != "submit" || w.called("aicrew-agent forge pr comment") ||
		w.called("aicrew-agent forge pr review") {
		t.Fatalf("the worker on an earlier home: work %v, calls %v", got, w.calls)
	}
}

// The stand-in reads who checks the delivery from its home's own guidance:
// this tree's managed docs/ROLES.md gives it to the launcher, v0.11.3's (a
// copy of that release's text) to the coordinator's turn, and a guide with
// neither wording fails, so a reworded sentence breaks this test, not a
// simulation run.
func TestGuidanceDelivers(t *testing.T) {
	old, err := os.ReadFile(filepath.Join("testdata", "ROLES-v0.11.3.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		roles string
		want  bool
		fails bool
	}{
		{"this tree", agent.HomeDocs()["docs/ROLES.md"], true, false},
		{"v0.11.3", string(old), false, false},
		{"neither", "# Roles\n", false, true},
		{"both", launcherGuidance + "\n" + turnGuidance + "\n", false, true},
	} {
		got, err := guidanceDelivers([]byte(c.roles))
		if (err != nil) != c.fails || got != c.want {
			t.Errorf("%s: guidanceDelivers = %v, %v; want %v, failing %v", c.name, got, err, c.want, c.fails)
		}
	}
}

// A READY list's candidates are the tasks after its last colon: a close's
// lead names the closed attempt and its task, which are not offered again.
func TestCandidatesReadTheListOnly(t *testing.T) {
	var msgs []message
	for _, text := range []string{
		"Attempt 01a10000-0000-7000-8000-0000000000a1 of task hub/p/01a10000-0000-7000-8000-0000000000c1 closed (declined), " +
			"so its worker w is free, 2 tasks are READY on the board in project p with no open attempt of the team: " +
			"01a10000-0000-7000-8000-0000000000c2, 01a10000-0000-7000-8000-0000000000c3.",
		"At this coordinator session's start, 1 task is READY on the board in project p with no open attempt of the team: " +
			"01a10000-0000-7000-8000-0000000000c2.",
	} {
		var m message
		if err := json.Unmarshal([]byte(`{"kind": "lifecycle", "project": {"hub_id": "hub", "project_id": "p"}}`), &m); err != nil {
			t.Fatal(err)
		}
		m.Text = text
		msgs = append(msgs, m)
	}
	var got []string
	for _, c := range candidates(msgs) {
		got = append(got, c.TaskID)
	}
	want := []string{"01a10000-0000-7000-8000-0000000000c2", "01a10000-0000-7000-8000-0000000000c3"}
	if !slices.Equal(got, want) {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
}
