package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/automation"
	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/privatefile"
	"github.com/BlackVS/aicrew/internal/store"
)

// A token with no known shape: only the home's own record of it can
// remove it from a text (task 01a257a7).
const redactToken = "0123456789abcdef0123456789abcdef01234567"

// unredactable are the homes no redactor can be built for: #324's three
// documents (absent, with creds/ holding a file), and a credential file
// the readable document names that cannot be read (criterion 7).
var unredactable = []struct {
	name string
	make func(t *testing.T, home string)
}{
	{unreadableDocs[0].name, unreadableDocs[0].make},
	{unreadableDocs[1].name, unreadableDocs[1].make},
	{unreadableDocs[2].name, unreadableDocs[2].make},
	{"a credential file missing", removeCredFiles},
}

// removeCredFiles removes the credential file of every forge entry of the
// home's document, as a rotation does between its remove and its write of
// agent.json.
func removeCredFiles(t *testing.T, home string) {
	t.Helper()
	doc := must(readJoinedDoc(home))
	for _, e := range doc.forgeEntries() {
		if err := os.Remove(filepath.Join(home, "creds", e.File)); err != nil {
			t.Fatal(err)
		}
	}
}

// keepRedaction records the home's document and credential files, and
// returns what puts them back.
func keepRedaction(t *testing.T, home string) func() {
	t.Helper()
	raw := must(os.ReadFile(agentJSONPath(home)))
	creds := map[string][]byte{}
	for _, e := range must(os.ReadDir(filepath.Join(home, "creds"))) {
		creds[e.Name()] = must(os.ReadFile(filepath.Join(home, "creds", e.Name())))
	}
	return func() {
		t.Helper()
		restoreDoc(t, home, raw)
		for name, b := range creds {
			p := filepath.Join(home, "creds", name)
			os.Remove(p)
			f, err := privatefile.Create(p)
			if err != nil {
				t.Fatal(err)
			}
			f.Write(b)
			f.Close()
		}
	}
}

// redactHome is a joined home with a forge credential for one host.
func redactHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	writeAgentDoc(t, home, map[string]any{})
	provisionTestForge(t, home, "git.example.test", redactToken)
	return home
}

// The notice is one fixed sentence that names no path and no credential
// (criterion 4).
func TestWithheldNotice(t *testing.T) {
	n := WithheldNotice
	if strings.Count(n, ".") != 1 || !strings.HasSuffix(n, ".") || strings.ContainsAny(n, "/\\`\n") ||
		strings.Contains(n, "creds") || strings.Contains(n, "agent.json") || tokenShapes.MatchString(n) {
		t.Fatalf("the notice: %q", n)
	}
	if errWithheld.Error() != n {
		t.Fatalf("the failure's text: %q", errWithheld)
	}
}

// With a readable document and readable files, the redactors' output is
// what it was before this task, byte for byte (criterion 3): the old
// functions are kept here as the reference.
func TestRedactionUnchangedWhenReadable(t *testing.T) {
	home := redactHome(t)
	oldForge := func(home, s string) string {
		doc, _, err := readAgentDoc(home)
		if err != nil {
			return s
		}
		for host := range doc.forgeEntries() {
			if _, tok, err := forgeTokenFor(home, doc, host); err == nil && tok != "" {
				s = strings.ReplaceAll(s, tok, redacted)
			}
		}
		return s
	}
	oldText := func(home, s string) string { return tokenShapes.ReplaceAllString(oldForge(home, s), "[redacted]") }
	for _, s := range []string{"", "plain", redactToken, "a " + redactToken + " and ghp_ABCDEFGHIJKLMNOPQRSTUV here",
		redactToken + redactToken, WithheldNotice, "line\n" + redactToken + "\n"} {
		if got, want := RedactForgeTokens(home, s), oldForge(home, s); got != want {
			t.Errorf("forge %q: %q, was %q", s, got, want)
		}
		if got, want := redactText(home, s), oldText(home, s); got != want {
			t.Errorf("text %q: %q, was %q", s, got, want)
		}
		if got, ok := RedactForgeOutput(home, s); !ok || got != oldForge(home, s) {
			t.Errorf("output %q: %q %v", s, got, ok)
		}
	}
	// A home with no document and no credential file has nothing to
	// redact, as before.
	bare := t.TempDir()
	if r, err := loadRedactor(bare); err != nil || r.withheld || RedactForgeTokens(bare, "x") != "x" {
		t.Fatalf("a bare home: %v %+v", err, r)
	}
}

// Every home that cannot be redacted withholds every text that is not
// empty, also a text that is the notice already (a second pass).
func TestRedactorWithholds(t *testing.T) {
	for _, c := range unredactable {
		home := redactHome(t)
		c.make(t, home)
		if _, err := loadRedactor(home); err == nil {
			t.Fatalf("%s: the redactor was built", c.name)
		}
		for _, s := range []string{redactToken, "a " + redactToken, WithheldNotice} {
			if RedactForgeTokens(home, s) != WithheldNotice || redactText(home, s) != WithheldNotice {
				t.Errorf("%s: %q passed", c.name, s)
			}
		}
		if got, ok := RedactForgeOutput(home, redactToken); ok || got != WithheldNotice {
			t.Errorf("%s: the output: %q %v", c.name, got, ok)
		}
		if RedactForgeTokens(home, "") != "" {
			t.Errorf("%s: an empty text became the notice", c.name)
		}
	}
	// A redactor that was never built fails closed too.
	if s := (redactor{}).text("a " + redactToken + " ghp_ABCDEFGHIJKLMNOPQRSTUV"); s != WithheldNotice {
		t.Errorf("the zero redactor: %q", s)
	}
	if s := (redactor{}).forge(redactToken); s != WithheldNotice {
		t.Errorf("the zero redactor's forge: %q", s)
	}
	// The notice through a working redactor stays the notice.
	if s := redactText(redactHome(t), WithheldNotice); s != WithheldNotice {
		t.Errorf("a second pass: %q", s)
	}
}

// Two hosts, one credential file that cannot be read: neither token
// passes, the other host's nor the first's, whatever route brought either
// into the text.
func TestRedactorTwoHostsOneFileUnreadable(t *testing.T) {
	home := redactHome(t)
	const other = "fedcba9876543210fedcba9876543210fedcba98"
	provisionTestForge(t, home, "git.other.test", other)
	text := "a " + redactToken + " b " + other
	if got := redactText(home, text); strings.Contains(got, redactToken) || strings.Contains(got, other) {
		t.Fatalf("readable: %q", got)
	}
	doc := must(readJoinedDoc(home))
	os.Remove(filepath.Join(home, "creds", doc.forgeEntries()["git.example.test"].File))
	if got := redactText(home, text); got != WithheldNotice {
		t.Fatalf("one file unreadable: %q", got)
	}
}

// A rotation to another account beside the service: the new file is
// written, the old one removed, and agent.json not yet rewritten. A text
// redacted in that moment is withheld; after the rewrite, the new token is
// removed.
func TestRedactorDuringARotation(t *testing.T) {
	home := redactHome(t)
	doc := must(readJoinedDoc(home))
	e := doc.forgeEntries()["git.example.test"]
	const next = "1111111111222222222233333333334444444444"
	tokenFile(t, filepath.Join(home, "creds"), "git-example-test.rotated.repo-write", next)
	os.Remove(filepath.Join(home, "creds", e.File))
	if got := redactText(home, "x "+redactToken+" "+next); got != WithheldNotice {
		t.Fatalf("between the remove and the rewrite: %q", got)
	}
	var forgeMap map[string]map[string]any
	json.Unmarshal(doc.top["forge"], &forgeMap)
	forgeMap["git.example.test"]["file"] = "git-example-test.rotated.repo-write"
	doc.top["forge"] = must(json.Marshal(forgeMap))
	if err := doc.write(home); err != nil {
		t.Fatal(err)
	}
	if got := redactText(home, "x "+next); got != "x "+redacted {
		t.Fatalf("after the rewrite: %q", got)
	}
}

// Row 1: a tick whose brief cannot be redacted starts no turn, sets no hold
// and writes no turn record, says so once per stretch, and turns start
// again once the home is read. With the turn limits unreadable first
// (#324's row 1) and the credential file after, each stretch is said once.
func TestTickWithUnredactableBrief(t *testing.T) {
	for _, c := range unredactable {
		e := newLoopEnv(t)
		provisionTestForge(t, e.home, "git.example.test", redactToken)
		logs := new(lockedBuffer)
		e.loop.Log = logTo(logs)
		restore := keepRedaction(t, e.home)
		e.host.pending = []PendingMessage{msg("m1", "lifecycle")}
		c.make(t, e.home)
		for range 3 {
			e.tick(t)
			e.clock = e.clock.Add(time.Minute)
		}
		if len(e.specs) != 0 || len(e.host.holds) != 0 {
			t.Errorf("%s: %d turns, holds %v", c.name, len(e.specs), e.host.holds)
		}
		if _, err := os.Stat(filepath.Join(e.home, filepath.FromSlash(TurnLogFile))); err == nil {
			t.Errorf("%s: a turn record was written", c.name)
		}
		said := strings.Count(logs.String(), "the turn limits could not be read") +
			strings.Count(logs.String(), "the brief could not be redacted")
		if said != 1 {
			t.Errorf("%s: said %d times over three ticks\n%s", c.name, said, logs.String())
		}
		restore()
		e.tick(t)
		if len(e.specs) != 1 || strings.Contains(e.specs[0].Prompt, WithheldNotice) {
			t.Errorf("%s: after the home is back: %d turns\n%s", c.name, len(e.specs), logs.String())
		}
	}

	// Both stretches, one after the other.
	e := newLoopEnv(t)
	provisionTestForge(t, e.home, "git.example.test", redactToken)
	logs := new(lockedBuffer)
	e.loop.Log = logTo(logs)
	restore := keepRedaction(t, e.home)
	e.host.pending = []PendingMessage{msg("m1", "lifecycle")}
	step := func() { e.tick(t); e.clock = e.clock.Add(time.Minute) }
	unreadableDocs[0].make(t, e.home)
	step()
	step()
	restore()
	removeCredFiles(t, e.home)
	step()
	step()
	restore()
	step()
	for _, line := range []string{"the turn limits could not be read", "the turn limits are read again",
		"the brief could not be redacted", "the home's settings and credentials are read again"} {
		if n := strings.Count(logs.String(), line); n != 1 {
			t.Errorf("%q said %d times\n%s", line, n, logs.String())
		}
	}
	if len(e.specs) != 1 {
		t.Errorf("%d turns", len(e.specs))
	}
}

// Criterion 8: the brief's pieces are redacted with the tokens the tick
// read once. A home that turns unredactable while the brief is written
// gives a brief with neither the notice nor the token.
func TestBriefReadsTheHomeOnce(t *testing.T) {
	e := newLoopEnv(t)
	provisionTestForge(t, e.home, "git.example.test", redactToken)
	m := msg("m1", "message")
	e.host.pending = []PendingMessage{m}
	e.host.inbox = []inboxMessage{{ID: m.ID, Seq: m.Seq, Kind: m.Kind, Text: "the token " + redactToken + " in a message"}}
	opens := 0
	old := openAgent
	openAgent = func(p string) (*os.File, error) {
		opens++
		if opens > 2 { // the limits' read and the redactor's: then the home fails
			return nil, errors.New("refused in the middle of the brief")
		}
		return old(p)
	}
	t.Cleanup(func() { openAgent = old })
	e.tick(t)
	if len(e.specs) != 1 {
		t.Fatalf("%d turns", len(e.specs))
	}
	p := e.specs[0].Prompt
	if strings.Contains(p, redactToken) || strings.Contains(p, WithheldNotice) || !strings.Contains(p, "the token "+redacted) {
		t.Fatalf("the brief:\n%s", p)
	}
}

// Row 2: a handoff that cannot be redacted is not pushed, and the next
// push carries it. Rows 3 and 4: the ledger's summary and the turn
// record's texts become the notice. Row 6: the hold's summary.
func TestTurnLoopTextsWithUnredactableHome(t *testing.T) {
	for _, c := range unredactable {
		e := newLoopEnv(t)
		provisionTestForge(t, e.home, "git.example.test", redactToken)
		restore := keepRedaction(t, e.home)
		os.MkdirAll(filepath.Dir(handoffPath(e.home)), 0o700)
		if err := os.WriteFile(handoffPath(e.home), []byte("# Handoff\n\nthe token "+redactToken+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		c.make(t, e.home)
		a := &attemptTurns{}
		e.loop.pushHandoff(context.Background(), "att-1", a)
		if e.host.pushes != 0 || a.Pushed != "" {
			t.Errorf("%s: pushed %d times", c.name, e.host.pushes)
		}
		e.loop.appendLedger("att-1", ledgerEntry{Turn: "t1", Summary: "did " + redactToken})
		if l := readLedger(e.home, "att-1"); len(l) != 1 || l[0].Summary != WithheldNotice {
			t.Errorf("%s: the ledger: %+v", c.name, l)
		}
		if err := appendTurnRecord(e.home, TurnRecord{ID: "t1", Summary: "s " + redactToken, Error: "e " + redactToken}); err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(filepath.Join(e.home, filepath.FromSlash(TurnLogFile)))
		if strings.Contains(string(raw), redactToken) || strings.Count(string(raw), WithheldNotice) != 2 {
			t.Errorf("%s: the turn record: %s", c.name, raw)
		}
		if s := holdSummary(e.home, "s "+redactToken); s != WithheldNotice {
			t.Errorf("%s: the hold's summary: %q", c.name, s)
		}
		restore()
		e.loop.pushHandoff(context.Background(), "att-1", a)
		if e.host.pushes != 1 || strings.Contains(e.host.handoffs["att-1"], redactToken) ||
			!strings.Contains(e.host.handoffs["att-1"], "the token "+redacted) {
			t.Errorf("%s: the next push: %d %q", c.name, e.host.pushes, e.host.handoffs["att-1"])
		}
	}
}

// Rows 5, 7 to 14 and 18, through the step server of an automation.
func TestAutomationTextsWithUnredactableHome(t *testing.T) {
	for _, c := range unredactable {
		a := setupAutomation(t)
		home := a.cfg.Home
		restore := keepRedaction(t, home)
		leak := "token " + automationForgeToken + " leaked"
		run := &liveRun{ctx: context.Background(), id: "run-x", attempt: a.id, pull: 7, worktree: a.worktree,
			allow: must(TurnAllowList(home, nil))}
		c.make(t, home)

		// Row 7: the event; the run fails before the script starts.
		_, err := a.srv.RunAutomation(context.Background(), AutomationRun{AttemptID: a.id, Pull: 7, Name: "e.star",
			Source: []byte("def main(event):\n    return None\n"),
			Event:  automation.Event{Kinds: []string{"forge.changed"}, IDs: []string{"pull#7@" + leak}}})
		if err == nil || strings.Contains(err.Error(), automationForgeToken) ||
			(c.name == "a credential file missing" && !errors.Is(err, errWithheld)) {
			t.Errorf("%s: the event: %v", c.name, err)
		}
		// Row 11: that failure as runScript reports it.
		rep := automationReport{AttemptID: a.id, Pull: 7}
		a.srv.runScript(context.Background(), &rep, AutomationEntry{Entry: automation.Entry{Script: "e.star"}, Code: []byte("def main(event):\n    return None\n")},
			automation.Event{Kinds: []string{"forge.changed"}, IDs: []string{"pull#7@" + leak}})
		if rep.Outcome != runFailed || rep.Error != WithheldNotice {
			t.Errorf("%s: runScript: %s %q", c.name, rep.Outcome, rep.Error)
		}
		// Row 9: a step.
		a.srv.recordStep(run, stepAutomationFailed, leak)
		if len(run.steps) != 1 || run.steps[0].Text != WithheldNotice {
			t.Errorf("%s: the step: %+v", c.name, run.steps)
		}
		// Row 10: a host call's error.
		if ans := a.srv.hostErr(errors.New(leak)); ans.Error == nil || ans.Error.Message != WithheldNotice {
			t.Errorf("%s: hostErr: %+v", c.name, ans.Error)
		}
		// Row 14: a base update's texts; its facts stay.
		res, _ := a.srv.updateBaseResult(run, automation.UpdateBaseResult{Reason: leak, OldHead: "a", NewHead: "b",
			Conflict: &automation.Conflict{Base: "main", Files: []string{"a.txt"}, Hunks: leak}})
		if res.Reason != WithheldNotice || res.Conflict.Hunks != WithheldNotice || res.OldHead != "a" || res.Conflict.Base != "main" {
			t.Errorf("%s: the base update: %+v %+v", c.name, res, res.Conflict)
		}
		// Row 13: a run() command's output; its exit stands.
		os.WriteFile(filepath.Join(a.worktree, "c.txt"), []byte("c\n"), 0o600)
		git(t, a.worktree, "add", "c.txt")
		git(t, a.worktree, "commit", "-q", "-m", leak)
		out, err := a.srv.hostRun(context.Background(), run, "git", []string{"log", "-1", "--format=%B"})
		if err != nil || out.Exit != 0 || out.Output != WithheldNotice {
			t.Errorf("%s: run(): %+v %v", c.name, out, err)
		}
		// Row 18: a submit's link is not recorded.
		path := filepath.Join(submitsDir(home), a.id+".json")
		if writeSubmitRecord(path, a.id, "https://git.example.test/crew/project-t/pulls/7", home) {
			t.Errorf("%s: the submit was recorded", c.name)
		}
		logRaw, _ := os.ReadFile(filepath.Join(home, filepath.FromSlash(AutomationLogFile)))
		if strings.Contains(string(logRaw), automationForgeToken) {
			t.Errorf("%s: the log holds the token:\n%s", c.name, logRaw)
		}
		restore()
		if !writeSubmitRecord(path, a.id, "https://git.example.test/crew/project-t/pulls/7", home) {
			t.Errorf("%s: the readable submit was not recorded", c.name)
		}
	}
}

// Row 8, and row 5 after it: the home turns unredactable between the pull
// request's read and its redaction; the call fails with the notice, and
// the script's failure that quotes the token is withheld too.
func TestAutomationPRWithUnredactableHome(t *testing.T) {
	for _, c := range unredactable {
		a := setupAutomation(t)
		a.forge.content.Checks[0].Log.Excerpt = "token " + automationForgeToken
		home := a.cfg.Home
		a.forge.afterContent = func() { c.make(t, home) }
		res := a.run(t, `
def main(event):
    p = pr()
    return None
`, AutomationRun{})
		if res.Failed != WithheldNotice {
			t.Errorf("%s: the run: %+v", c.name, res)
		}
		raw, _ := os.ReadFile(filepath.Join(home, filepath.FromSlash(AutomationLogFile)))
		if strings.Contains(string(raw), automationForgeToken) {
			t.Errorf("%s: the log holds the token:\n%s", c.name, raw)
		}
	}
}

// Row 12: a declared command's output. With the document unreadable the
// allow list refuses the command first; with a credential file missing it
// runs, and its output is withheld while its exit stands.
func TestDeclaredCommandWithUnredactableHome(t *testing.T) {
	for _, c := range unredactable {
		a := setupAutomation(t)
		leak := "token " + automationForgeToken
		os.WriteFile(filepath.Join(a.worktree, "c.txt"), []byte("c\n"), 0o600)
		git(t, a.worktree, "add", "c.txt")
		git(t, a.worktree, "commit", "-q", "-m", leak)
		c.make(t, a.cfg.Home)
		rep := automationReport{AttemptID: a.id, Point: automation.PointBeforeSubmit, Name: "c", Source: automation.SourceCommand, Pull: 7}
		a.srv.runCommand(context.Background(), &rep, []string{"git", "log", "-1", "--format=%B"})
		raw, _ := json.Marshal(rep)
		logRaw, _ := os.ReadFile(filepath.Join(a.cfg.Home, filepath.FromSlash(AutomationLogFile)))
		if strings.Contains(string(raw)+string(logRaw), automationForgeToken) || !strings.Contains(string(raw), WithheldNotice) {
			t.Errorf("%s: the report %s\nthe log %s", c.name, raw, logRaw)
		}
		if c.name == "a credential file missing" && (rep.Exit == nil || *rep.Exit != 0) {
			t.Errorf("%s: the exit: %v", c.name, rep.Exit)
		}
	}
}

// Rows 15 to 17: the service log's errors. pollPulls reads its own token
// first, so the home fails between that read and the error's redaction.
func TestPollErrorWithUnredactableHome(t *testing.T) {
	for _, c := range unredactable {
		s := setupStepsWith(t, crewOptions{role: store.RoleIndependent, steps: true, shortHome: true})
		s.claimed(t)
		provisionTestForge(t, s.cfg.Home, "git.example.test", "member-forge-token")
		fake := &fakeStatus{token: "member-forge-token", st: forge.PullStatus{Pull: forge.Pull{Number: 4,
			URL: "https://git.example.test/crew/project-t/pulls/4", State: forge.PullOpen, Head: "work/task-1",
			HeadCommit: "0123456789abcdef0123456789abcdef01234567", Labels: []string{"review-this"}}, Checks: forge.ChecksFailure},
			contentErr: errors.New("the forge quoted member-forge-token")}
		fake.beforeErr = func() { c.make(t, s.cfg.Home) }
		oldAPI := newPullStatusAPI
		newPullStatusAPI = func() PullStatusAPI { return fake }
		t.Cleanup(func() { newPullStatusAPI = oldAPI })
		srv := s.serve(t)
		var answers []byte
		obs, _ := json.Marshal(observation("git.example.test", "crew/project-t", fake.st))
		if ans := s.call(t, &answers, StepCall{Op: "watch-pull", Body: obs}); !ans.OK {
			t.Fatalf("the baseline: %+v", ans)
		}
		srv.pollPulls(context.Background())
		if fake.contentReads() == 0 || strings.Contains(s.logs.String(), "member-forge-token") ||
			!strings.Contains(s.logs.String(), WithheldNotice) {
			t.Errorf("%s: %d content reads, the log:\n%s", c.name, fake.contentReads(), s.logs.String())
		}
	}
}

// Rows 15 and 16: an effective set or a process manifest that cannot be
// read logs its error; git's error quotes the token, and the home cannot
// be redacted.
func TestAutomationReadErrorsWithUnredactableHome(t *testing.T) {
	for _, c := range unredactable {
		failGit := func(ctx context.Context, dir string, env []string, args ...string) (string, error) {
			return "", errors.New("git quoted " + redactToken)
		}

		// Row 16.
		a := setupAutomationSources(t)
		home := redactHome(t)
		logs := new(lockedBuffer)
		srv := &StepServer{home: home, log: logTo(logs)}
		oldGit := automationGit
		automationGit = failGit
		c.make(t, home)
		if names := srv.AutomationNames(t.Context(), a.sources("0123456789abcdef0123456789abcdef01234567")); names != nil {
			t.Errorf("%s: names %v", c.name, names)
		}
		automationGit = oldGit
		if strings.Contains(logs.String(), redactToken) || !strings.Contains(logs.String(), WithheldNotice) {
			t.Errorf("%s: the manifest's error:\n%s", c.name, logs.String())
		}

		// Row 15.
		e := setupAutomation(t)
		provisionTestForge(t, e.cfg.Home, "git.other.test", redactToken)
		automationGit = failGit
		c.make(t, e.cfg.Home)
		_, err := e.srv.effectiveSet(context.Background(), &pullPoints{Attempt: e.id, Number: 7, Base: "main"}, automation.PointAfterPush)
		automationGit = oldGit
		if err == nil || strings.Contains(err.Error(), redactToken) || !strings.Contains(err.Error(), WithheldNotice) {
			t.Errorf("%s: the effective set: %v", c.name, err)
		}
	}
}

// A home that turns unredactable between two operations of one tick: the
// brief was redacted at the tick's start, the turn's record after the turn
// carries the notice in place of its error, and the next tick starts no
// turn until the home is read again.
func TestHomeFailsBetweenTwoOperationsOfATick(t *testing.T) {
	for _, c := range unredactable {
		e := newLoopEnv(t)
		provisionTestForge(t, e.home, "git.example.test", redactToken)
		logs := new(lockedBuffer)
		e.loop.Log = logTo(logs)
		restore := keepRedaction(t, e.home)
		e.host.pending = []PendingMessage{msg("m1", "lifecycle")}
		e.next = func(TurnSpec, *fakeHost) TurnResult {
			c.make(t, e.home)
			return TurnResult{Outcome: TurnFailed, Error: "the client quoted " + redactToken, Denials: []string{}}
		}
		e.tick(t)
		raw, _ := os.ReadFile(filepath.Join(e.home, filepath.FromSlash(TurnLogFile)))
		if len(e.specs) != 1 || strings.Contains(string(raw), redactToken) || !strings.Contains(string(raw), WithheldNotice) {
			t.Errorf("%s: %d turns, the record: %s", c.name, len(e.specs), raw)
		}
		e.clock = e.clock.Add(time.Hour)
		e.host.pending = []PendingMessage{msg("m2", "lifecycle")}
		e.tick(t)
		if len(e.specs) != 1 {
			t.Errorf("%s: a turn started on an unredactable home", c.name)
		}
		restore()
	}
}

// Row 18 for every input: a submit settled while the home cannot be
// redacted writes no record and removes the earlier one, also when the
// submitted ref is the notice itself (#325, external review 1).
func TestSubmitRecordWithUnredactableHome(t *testing.T) {
	const id, link = "att-1", "https://git.example.test/crew/project-t/pulls/7"
	for _, c := range unredactable {
		home := redactHome(t)
		restore := keepRedaction(t, home)
		d := &Driver{Home: home}
		note := func(ref string) {
			body, _ := json.Marshal(map[string]string{"intent": "submit", "detail": ref})
			d.noteSubmit(&pendingStep{AttemptID: id, Request: StepRequest{Path: attemptsPath + "/" + id + "/work", Body: body}})
		}
		note(link)
		if got := d.submittedRef(id); got != link {
			t.Fatalf("%s: the readable record: %q", c.name, got)
		}
		c.make(t, home)
		note(WithheldNotice)
		if got := d.submittedRef(id); got != "" {
			t.Errorf("%s: the record after a submit of the notice: %q", c.name, got)
		}
		restore()
		note(WithheldNotice)
		if got := d.submittedRef(id); got != WithheldNotice {
			t.Errorf("%s: a readable home records the notice as submitted: %q", c.name, got)
		}
	}
}

// Row 12 reads the home once for a command's output: the report and the
// record share one redactor. The command opens agent.json as often as its
// toolchains, its allow list and one redactor do, and no more.
func TestDeclaredCommandRecordReadsOnce(t *testing.T) {
	a := setupAutomation(t)
	opens := 0
	old := openAgent
	openAgent = func(p string) (*os.File, error) { opens++; return old(p) }
	t.Cleanup(func() { openAgent = old })
	names, _, err := teamToolchains(a.cfg.Home)
	if err != nil {
		t.Fatal(err)
	}
	must(TurnAllowList(a.cfg.Home, names))
	must(loadRedactor(a.cfg.Home))
	want := opens
	opens = 0
	rep := automationReport{AttemptID: a.id, Point: automation.PointBeforeSubmit, Name: "c", Source: automation.SourceCommand, Pull: 7}
	a.srv.runCommand(context.Background(), &rep, []string{"git", "log", "-1", "--format=%B"})
	if rep.Exit == nil || *rep.Exit != 0 || opens != want {
		t.Fatalf("the command opened agent.json %d times, its readers %d: %+v", opens, want, rep)
	}
}
