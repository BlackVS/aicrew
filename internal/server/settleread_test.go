package server

import (
	"net/http"
	"testing"
	"time"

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
