package server

import (
	"net/http"
	"net/url"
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

// The hub reads' budget starts at the handler's entry, which the server
// clock fixes here: every lookup of a settle and every review read of a
// team state carries the deadline entry + budget. No real clock reading is
// compared.
func TestReadBudgetsStartAtEntry(t *testing.T) {
	base := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	saved := requestNow
	requestNow = func() time.Time { return base }
	t.Cleanup(func() { requestNow = saved })
	e := setupCoordination(t)
	got := e.call(t, e.indep.token, ClaimPath, "claim-2", e.claimBody("task-2"))
	claim, id := stepOf(t, got), attemptOf(t, got)
	e.aimem.mu.Lock()
	e.aimem.lookups, e.aimem.deadlines = 0, nil
	e.aimem.mu.Unlock()
	e.settleAs(t, e.indep, id, claim, "unknown", "")
	e.aimem.mu.Lock()
	deadlines := e.aimem.deadlines
	e.aimem.mu.Unlock()
	if len(deadlines) == 0 {
		t.Fatal("the settle made no lookup")
	}
	for _, d := range deadlines {
		if !d.Equal(base.Add(settleReadBudget)) {
			t.Fatalf("a settle lookup's deadline %v, want %v", d, base.Add(settleReadBudget))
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
		if got := e.adminCall(t, http.MethodGet, path, e.opToken, q, nil, nil); got.status != http.StatusOK {
			t.Fatalf("%s: %d %s", path, got.status, got.raw)
		}
		e.hub.mu.Lock()
		reads := e.hub.reviewDeadlines
		e.hub.reviewDeadlines = nil
		e.hub.mu.Unlock()
		if len(reads) < 2 {
			t.Fatalf("%s: %d review reads, want the holders and the task", path, len(reads))
		}
		for _, d := range reads {
			if !d.Equal(base.Add(internalReviewBudget)) {
				t.Fatalf("%s: a review read's deadline %v, want %v", path, d, base.Add(internalReviewBudget))
			}
		}
	}
}
