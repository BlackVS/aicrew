package server

import (
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

// A settle request's read-scope lookups share one deadline (task
// 01a2694d-2df0, part 3). The claim was replayed, so settling it reads two
// proofs: the first answers, the second is held by the fake until its
// context ends. The reply arrives, refused outcome_unknown as any failed
// lookup is, and both lookups carried the same deadline: the request's, not
// one per lookup. Nothing here depends on how fast the test runs.
func TestSettleLookupsShareOneDeadline(t *testing.T) {
	saved := settleReadBudget
	settleReadBudget = 100 * time.Millisecond
	t.Cleanup(func() { settleReadBudget = saved })
	e := setupCoordination(t)
	var claim store.Step
	var id string
	for range 2 {
		got := e.call(t, e.indep.token, ClaimPath, "claim-1", e.claimBody("task-1"))
		claim, id = stepOf(t, got), attemptOf(t, got)
	}
	e.aimem.mu.Lock()
	e.aimem.holdFrom, e.aimem.lookups, e.aimem.deadlines = 2, 0, nil
	e.aimem.mu.Unlock()
	refused(t, e.settleAs(t, e.indep, id, claim, "unknown", ""), http.StatusServiceUnavailable, "outcome_unknown")
	e.aimem.mu.Lock()
	lookups, deadlines := e.aimem.lookups, e.aimem.deadlines
	e.aimem.holdFrom = 0
	e.aimem.mu.Unlock()
	if lookups != 2 || len(deadlines) != 2 || deadlines[0].IsZero() || !deadlines[0].Equal(deadlines[1]) {
		t.Fatalf("%d lookups with deadlines %v, want two with one deadline", lookups, deadlines)
	}
	// With the scope answering again, the same step settles.
	if code := e.aimem.send(t, e.task("task-1"), claim); code != "" {
		t.Fatalf("aimem refused the newest proof: %s", code)
	}
	settled(t, e.settleAs(t, e.indep, id, claim, "unknown", ""), "committed", "running")
}

// The settle route's read budget leaves its reply time inside the server's
// write deadline.
func TestStepReadBudgetInsideWriteDeadline(t *testing.T) {
	if stepReadBudget > writeTimeout/2 {
		t.Fatalf("the settle read budget %v leaves too little of the write deadline %v", stepReadBudget, writeTimeout)
	}
}

// The hub reads' budget starts at the request's entry, before its
// authentication and its body are read. The service's clock advances on
// every read here, so a budget started by any later reading of the clock
// (after stepRequest in settle, after the operator's authentication in a
// team state) carries a later deadline than the entry's. No real clock
// reading is compared.
func TestReadBudgetsStartAtEntry(t *testing.T) {
	base := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	var mu sync.Mutex
	var readings []time.Time
	saved := requestNow
	requestNow = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now := base.Add(time.Duration(len(readings)+1) * time.Minute)
		readings = append(readings, now)
		return now
	}
	t.Cleanup(func() { requestNow = saved })
	// entry gives the first reading since the last reset or entry: one
	// request's entry.
	entry := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		if len(readings) == 0 {
			t.Helper()
			t.Fatal("the request did not read the clock")
		}
		first := readings[0]
		base, readings = readings[len(readings)-1], nil
		return first
	}
	reset := func() {
		mu.Lock()
		defer mu.Unlock()
		readings = nil
	}
	e := setupCoordination(t)
	got := e.call(t, e.indep.token, ClaimPath, "claim-2", e.claimBody("task-2"))
	claim, id := stepOf(t, got), attemptOf(t, got)
	e.aimem.mu.Lock()
	e.aimem.lookups, e.aimem.deadlines = 0, nil
	e.aimem.mu.Unlock()
	reset()
	e.settleAs(t, e.indep, id, claim, "unknown", "")
	at := entry()
	e.aimem.mu.Lock()
	deadlines := e.aimem.deadlines
	e.aimem.mu.Unlock()
	if len(deadlines) == 0 {
		t.Fatal("the settle made no lookup")
	}
	for _, d := range deadlines {
		if !d.Equal(at.Add(settleReadBudget)) {
			t.Fatalf("a settle lookup's deadline %v, want the entry %v + %v", d, at, settleReadBudget)
		}
	}

	// The worker's open attempt with a pull request, read by the team state.
	offer := e.runningOffer(t)
	obs := map[string]any{"host": "git.example.test", "repository": "crew/project-example", "number": 7,
		"url": "https://git.example.test/crew/project-example/pulls/7", "state": "open", "head": "work/task-1",
		"head_commit": "0123456789abcdef0123456789abcdef01234567", "labels": []string{}, "checks": "pending", "comments": 0}
	if got := e.call(t, e.worker.token, PullsPath, "", obs); got.status != http.StatusOK {
		t.Fatalf("the pull request of %s: %d %s", offer, got.status, got.raw)
	}
	e.hub.mu.Lock()
	e.hub.reviewRead, e.hub.reviewDeadlines = true, nil
	e.hub.mu.Unlock()
	for _, path := range []string{opapi.TeamStatesPath, opapi.TeamStatePath} {
		q := url.Values{}
		if path == opapi.TeamStatePath {
			q.Set("id", e.team.ID)
		}
		reset()
		if got := e.adminCall(t, http.MethodGet, path, e.opToken, q, nil, nil); got.status != http.StatusOK {
			t.Fatalf("%s: %d %s", path, got.status, got.raw)
		}
		at := entry()
		e.hub.mu.Lock()
		reads := e.hub.reviewDeadlines
		e.hub.reviewDeadlines = nil
		e.hub.mu.Unlock()
		if len(reads) < 2 {
			t.Fatalf("%s: %d review reads, want the holders and the task", path, len(reads))
		}
		for _, d := range reads {
			if !d.Equal(at.Add(internalReviewBudget)) {
				t.Fatalf("%s: a review read's deadline %v, want the entry %v + %v", path, d, at, internalReviewBudget)
			}
		}
	}
}

// A team-state request whose steps before the hub reads (the operator's
// authentication among them) took the whole budget leaves the reads
// nothing: the stalled hub is not waited for, the reply arrives with the
// reads unknown, and the rest of the state is the same. The entry is fixed
// two budgets in the past, so the budget is spent however fast the test
// runs; a budget started after the entry would wait on the stalled hub
// for an hour.
func TestTeamStateBudgetSpentBeforeReads(t *testing.T) {
	savedBudget, savedNow := internalReviewBudget, requestNow
	internalReviewBudget = time.Hour
	t.Cleanup(func() { internalReviewBudget, requestNow = savedBudget, savedNow })
	e := setupCoordination(t)
	id := e.runningOffer(t)
	obs := map[string]any{"host": "git.example.test", "repository": "crew/project-example", "number": 7,
		"url": "https://git.example.test/crew/project-example/pulls/7", "state": "open", "head": "work/task-1",
		"head_commit": "0123456789abcdef0123456789abcdef01234567", "labels": []string{}, "checks": "pending", "comments": 0}
	if got := e.call(t, e.worker.token, PullsPath, "", obs); got.status != http.StatusOK {
		t.Fatalf("the pull request: %d %s", got.status, got.raw)
	}
	var before opapi.TeamState
	if got := e.adminCall(t, http.MethodGet, opapi.TeamStatePath, e.opToken, url.Values{"id": {e.team.ID}}, nil, &before); got.status != http.StatusOK {
		t.Fatalf("team state: %d %s", got.status, got.raw)
	}
	e.hub.mu.Lock()
	e.hub.reviewRead, e.hub.stallReviews = true, true
	e.hub.mu.Unlock()
	requestNow = func() time.Time { return time.Now().Add(-2 * internalReviewBudget) }
	var after opapi.TeamState
	got := e.adminCall(t, http.MethodGet, opapi.TeamStatePath, e.opToken, url.Values{"id": {e.team.ID}}, nil, &after)
	if got.status != http.StatusOK || after.TeamID != e.team.ID || len(after.Members) != len(before.Members) {
		t.Fatalf("team state: %d %s", got.status, got.raw)
	}
	for _, m := range after.Members {
		if m.AgentID != e.worker.agent.ID {
			continue
		}
		if a := m.OpenAttempt; a == nil || a.ID != id || a.InternalReview == nil || a.InternalReview.State != opapi.ReviewUnknown {
			t.Fatalf("the worker's attempt: %s", got.raw)
		}
		return
	}
	t.Fatalf("no worker: %s", got.raw)
}
