package store

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// beginCase is one begin operation: an environment in which it may begin,
// and the begin under a key by a session of its agent.
type beginCase struct {
	op    string
	setup func(t *testing.T) (e claimStopEnv, token string, begin func(key, token string) (Attempt, Step, error))
}

func (e claimStopEnv) offerInput(t *testing.T, taskID string) OfferInput {
	t.Helper()
	b, err := e.s.AuthenticateSessionToken(context.Background(), e.workerTok)
	if err != nil {
		t.Fatal(err)
	}
	return OfferInput{WorkerAgentID: b.AgentID, Task: TaskRef{HubID: "hub-test", ProjectID: "project-t", TaskID: taskID},
		ExpectedRevision: 3, BaseCommit: "base-1", Branch: "work/" + taskID, Repository: testRepository, Process: testPin,
		ExpiresAt: e.now.Add(time.Hour)}
}

// offered is a committed offer of taskID to the worker.
func (e claimStopEnv) offered(t *testing.T, taskID string) Attempt {
	t.Helper()
	a, st, err := e.s.BeginOfferWithToken(context.Background(), "setup-offer", e.leadTok, e.offerInput(t, taskID))
	if err != nil {
		t.Fatal(err)
	}
	e.reader.commit(st.CoordinationProof, receiptFor(a, st, "res-"+taskID, "1", 4))
	a, set, err := e.settle(t, e.leadTok, a, st, HintCommitted)
	if err != nil || !set.Settled || a.State != AttemptOffered {
		t.Fatalf("settle the offer: %+v %+v %v", a, set, err)
	}
	return a
}

func beginCases() []beginCase {
	ctx := context.Background()
	type begin = func(key, token string) (Attempt, Step, error)
	return []beginCase{
		{opOfferTask, func(t *testing.T) (claimStopEnv, string, begin) {
			e := newClaimStopEnv(t)
			in := e.offerInput(t, "task-1")
			return e, e.leadTok, func(key, tok string) (Attempt, Step, error) { return e.s.BeginOfferWithToken(ctx, key, tok, in) }
		}},
		{opClaimTask, func(t *testing.T) (claimStopEnv, string, begin) {
			e := newClaimStopEnv(t)
			return e, e.indepTk, func(key, tok string) (Attempt, Step, error) {
				return e.s.BeginClaimWithToken(ctx, key, tok, e.claimInput("task-1"))
			}
		}},
		{opAcceptOffer, func(t *testing.T) (claimStopEnv, string, begin) {
			e := newClaimStopEnv(t)
			a := e.offered(t, "task-1")
			return e, e.workerTok, func(key, tok string) (Attempt, Step, error) {
				return e.s.BeginAcceptWithToken(ctx, key, tok, a.ID, testPin.InstructionDigest)
			}
		}},
		{opReleaseOffer, func(t *testing.T) (claimStopEnv, string, begin) {
			e := newClaimStopEnv(t)
			a := e.offered(t, "task-1")
			return e, e.leadTok, func(key, tok string) (Attempt, Step, error) { return e.s.BeginWithdrawWithToken(ctx, key, tok, a.ID) }
		}},
		{opReleaseStopped, func(t *testing.T) (claimStopEnv, string, begin) {
			e := newClaimStopEnv(t)
			a, _ := e.runningClaim(t, "task-1")
			if _, err := e.s.RequestStopWithToken(ctx, "stop-1", e.leadTok, a.ID, "priorities"); err != nil {
				t.Fatal(err)
			}
			if _, err := e.s.ConfirmStopWithToken(ctx, "confirm-1", e.indepTk, a.ID); err != nil {
				t.Fatal(err)
			}
			return e, e.indepTk, func(key, tok string) (Attempt, Step, error) {
				return e.s.BeginStopReleaseWithToken(ctx, key, tok, a.ID, ReleaseReady, "")
			}
		}},
		{opUpdateWork, func(t *testing.T) (claimStopEnv, string, begin) {
			e := newClaimStopEnv(t)
			a, _ := e.runningClaim(t, "task-1")
			return e, e.indepTk, func(key, tok string) (Attempt, Step, error) {
				return e.s.BeginWorkWithToken(ctx, key, tok, a.ID, IntentBlock, "waiting")
			}
		}},
		{opSupersedeUpdate, func(t *testing.T) (claimStopEnv, string, begin) {
			e := newClaimStopEnv(t)
			a, _ := e.runningClaim(t, "task-1")
			_, st := e.beginWork(t, a, "setup-block", IntentBlock, "waiting")
			return e, e.indepTk, func(key, tok string) (Attempt, Step, error) {
				return e.s.SupersedeWorkWithToken(ctx, key, tok, a.ID, st.RequestKey, IntentBlock, "waiting")
			}
		}},
		{opFinalizeWork, func(t *testing.T) (claimStopEnv, string, begin) {
			e := newClaimStopEnv(t)
			a, seq := e.submitted(t, "task-1")
			if _, err := e.s.ReviewWithToken(ctx, "review-1", e.leadTok, a.ID, ResultReview{ResultSeq: seq, Decision: ReviewAccept}); err != nil {
				t.Fatal(err)
			}
			if _, err := e.s.ConfirmDeliveryWithToken(ctx, "confirm-1", e.leadTok, a.ID, seq, deliveryEvidence); err != nil {
				t.Fatal(err)
			}
			return e, e.indepTk, func(key, tok string) (Attempt, Step, error) {
				return e.s.BeginFinalizeWithToken(ctx, key, tok, a.ID, seq)
			}
		}},
	}
}

// eachBegin runs f for every begin operation, and fails if beginCases misses
// one of the list.
func eachBegin(t *testing.T, f func(t *testing.T, e claimStopEnv, token string, begin func(key, token string) (Attempt, Step, error))) {
	t.Helper()
	var ops []string
	for _, c := range beginCases() {
		ops = append(ops, c.op)
		t.Run(c.op, func(t *testing.T) {
			e, tok, begin := c.setup(t)
			f(t, e, tok, begin)
		})
	}
	sameOps(t, "the cases", ops)
}

func sameOps(t *testing.T, what string, got []string) {
	t.Helper()
	want := slices.Sorted(slices.Values(beginOps))
	got = slices.Compact(slices.Sorted(slices.Values(got)))
	if !slices.Equal(got, want) {
		t.Fatalf("%s have the begin operations %q, the list has %q", what, got, want)
	}
}

// written is everything a begin or a question could write.
func written(t *testing.T, s *Store) string {
	t.Helper()
	var out []string
	for _, q := range []string{
		`SELECT 'attempt ' || id || ' ' || state || ' ' || pending_key || ' ' || intents || ' ' || revision FROM attempts ORDER BY id`,
		`SELECT 'receipt ' || caller_id || ' ' || operation || ' ' || scope || ' ' || key FROM receipts ORDER BY audit_id`,
		`SELECT 'proof ' || attempt_id || ' ' || ended_at FROM coordination_proofs ORDER BY rowid`,
		`SELECT 'alias ' || request_key FROM superseded_updates ORDER BY request_key`,
		`SELECT 'step ' || request_key || ' ' || outcome FROM attempt_steps ORDER BY request_key`,
		`SELECT 'audit ' || COUNT(*) FROM audit`,
	} {
		rows, err := s.db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
	}
	return strings.Join(out, "\n")
}

func (e claimStopEnv) end(t *testing.T, key, token string) StepEnd {
	t.Helper()
	end, err := e.s.EndStepWithToken(context.Background(), key, token)
	if err != nil {
		t.Fatalf("the end of %s: %v", key, err)
	}
	return end
}

// reads fails the test if ask writes anything.
func (e claimStopEnv) reads(t *testing.T, ask func() StepEnd) StepEnd {
	t.Helper()
	before := written(t, e.s)
	end := ask()
	if after := written(t, e.s); after != before {
		t.Fatalf("the question wrote:\n%s\nbefore:\n%s", after, before)
	}
	return end
}

// The list is the code's: it holds exactly the operations of the commands
// that reach begin, beginNew and transition, the only functions that run a
// step's intent, and every exported operation that returns a Step gets there.
func TestBeginOperationsAreListed(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(f fs.FileInfo) bool { return !strings.HasSuffix(f.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	consts, funcs := map[string]string{}, map[string]*ast.FuncDecl{}
	for _, file := range pkgs["store"].Files {
		for _, d := range file.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				funcs[d.Name.Name] = d
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					v, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, n := range v.Names {
						if i < len(v.Values) {
							if lit, ok := v.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
								consts[n.Name] = constant.StringVal(constant.MakeFromLiteral(lit.Value, lit.Kind, 0))
							}
						}
					}
				}
			}
		}
	}
	calls := func(n ast.Node, visit func(name string, c *ast.CallExpr)) {
		ast.Inspect(n, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				switch f := c.Fun.(type) {
				case *ast.Ident:
					visit(f.Name, c)
				case *ast.SelectorExpr:
					visit(f.Sel.Name, c)
				}
			}
			return true
		})
	}
	// opOf is the operation of the command that the function name builds.
	opOf := func(name string) string {
		var op string
		if f := funcs[name]; f != nil && f.Body != nil {
			ast.Inspect(f.Body, func(n ast.Node) bool {
				if lit, ok := n.(*ast.CompositeLit); ok {
					if id, ok := lit.Type.(*ast.Ident); ok && id.Name == "command" {
						for _, el := range lit.Elts {
							if kv, ok := el.(*ast.KeyValueExpr); ok && kv.Key.(*ast.Ident).Name == "op" {
								if id, ok := kv.Value.(*ast.Ident); ok {
									op = consts[id.Name]
								}
							}
						}
					}
				}
				return true
			})
		}
		return op
	}
	runners := []string{"begin", "beginNew", "transition"}
	var ops []string
	begins := map[string]bool{}
	for name, f := range funcs {
		if f.Body == nil || slices.Contains(runners, name) {
			continue
		}
		runs := 0
		calls(f.Body, func(called string, _ *ast.CallExpr) {
			if slices.Contains(runners, called) {
				runs++
			}
		})
		if runs == 0 {
			continue
		}
		var built []string
		calls(f.Body, func(called string, _ *ast.CallExpr) {
			if op := opOf(called); op != "" && strings.HasSuffix(called, "Command") {
				built = append(built, op)
			}
		})
		if runs != 1 || len(built) != 1 {
			t.Errorf("%s runs %d steps and builds the commands %q: the test cannot tell its operation", name, runs, built)
		}
		ops, begins[name] = append(ops, built...), true
	}
	sameOps(t, "the store's sources", ops)
	typ, step := reflect.TypeFor[*Store](), reflect.TypeFor[Step]()
	for i := range typ.NumMethod() {
		m := typ.Method(i)
		for o := range m.Type.NumOut() {
			if m.Type.Out(o) == step && !begins[m.Name] {
				t.Errorf("%s returns a Step and runs none that the test saw", m.Name)
			}
		}
	}
}

// A begin under a key that its agent closed commits nothing, whichever
// operation it is. Another key of the agent begins as before.
func TestClosedKeyRefusesEveryBegin(t *testing.T) {
	eachBegin(t, func(t *testing.T, e claimStopEnv, tok string, begin func(string, string) (Attempt, Step, error)) {
		if end := e.end(t, "step-1", tok); end.State != StepNotBegun {
			t.Fatalf("the end of an unused key: %+v", end)
		}
		before := written(t, e.s)
		if _, st, err := begin("step-1", tok); !errors.Is(err, ErrKeyClosed) || st.RequestKey != "" {
			t.Fatalf("a begin under a closed key: %+v %v", st, err)
		}
		if after := written(t, e.s); after != before {
			t.Fatalf("a begin under a closed key wrote:\n%s\nbefore:\n%s", after, before)
		}
		if _, _, err := begin("step-2", tok); err != nil {
			t.Fatalf("a begin under another key: %v", err)
		}
	})
}

// The question and the begin it asks about meet in both orders, and with the
// question asked while the begin's transaction is open. Never does the
// question say "not begun" of a begin that commits.
func TestEndRacesBegin(t *testing.T) {
	t.Run("the question first", func(t *testing.T) {
		eachBegin(t, func(t *testing.T, e claimStopEnv, tok string, begin func(string, string) (Attempt, Step, error)) {
			// The begin has found its session and has not written yet.
			var end StepEnd
			e.s.afterTokenLookup = func() {
				e.s.afterTokenLookup = nil
				end = e.end(t, "step-1", tok)
			}
			if _, _, err := begin("step-1", tok); !errors.Is(err, ErrKeyClosed) || end.State != StepNotBegun {
				t.Fatalf("the begin that came second: %v, the question said %+v", err, end)
			}
		})
	})
	t.Run("the begin first", func(t *testing.T) {
		eachBegin(t, func(t *testing.T, e claimStopEnv, tok string, begin func(string, string) (Attempt, Step, error)) {
			var st Step
			var err error
			e.s.afterTokenLookup = func() {
				e.s.afterTokenLookup = nil
				_, st, err = begin("step-1", tok)
			}
			if end := e.end(t, "step-1", tok); err != nil || end.State != StepPending || end.RequestKey != st.RequestKey {
				t.Fatalf("the question that came second: %+v, the begin: %+v %v", end, st, err)
			}
		})
	})
	t.Run("the question during the begin's transaction", func(t *testing.T) {
		eachBegin(t, func(t *testing.T, e claimStopEnv, tok string, begin func(string, string) (Attempt, Step, error)) {
			looked, asking := make(chan struct{}), false
			e.s.afterTokenLookup = func() {
				if asking {
					close(looked)
				}
			}
			type answer struct {
				end StepEnd
				err error
			}
			got := make(chan answer, 1)
			e.s.beforeReceipt = func(op string) error {
				e.s.beforeReceipt, asking = nil, true
				go func() {
					end, err := e.s.EndStepWithToken(context.Background(), "step-1", tok)
					got <- answer{end, err}
				}()
				<-looked
				return nil
			}
			_, st, err := begin("step-1", tok)
			if a := <-got; err != nil || a.err != nil || a.end.State != StepPending || a.end.RequestKey != st.RequestKey {
				t.Fatalf("the question: %+v, the begin: %+v %v", a, st, err)
			}
		})
	})
}

// An unused key is closed once: a second question, from the resumed session
// too, answers the same and writes nothing. The closed key has no scope, and
// neither the audit's input nor its result repeats it.
func TestEndStepNotBegun(t *testing.T) {
	e := newClaimStopEnv(t)
	if end := e.end(t, "step-1", e.indepTk); end != (StepEnd{State: StepNotBegun}) {
		t.Fatalf("the end of an unused key: %+v", end)
	}
	var scope, input, result string
	if err := e.s.db.QueryRow(`SELECT scope, input, result FROM audit WHERE operation = ?`, opEndStep).
		Scan(&scope, &input, &result); err != nil || scope != "" || input != "{}" || result != `{"state":"not_begun"}` {
		t.Fatalf("the closed key's audit: scope %q, input %q, result %q, %v", scope, input, result, err)
	}
	again := func(when, tok string) {
		t.Helper()
		if end := e.reads(t, func() StepEnd { return e.end(t, "step-1", tok) }); end.State != StepNotBegun {
			t.Fatalf("a second question %s: %+v", when, end)
		}
	}
	again("at once", e.indepTk)
	again("after the resume", e.resume(t, e.indepTk))
}

// A pending step answers with its attempt, request key and operation, for
// every begin, in the session that began it and after its resume; nothing is
// written, and the begin still replays.
func TestEndStepPending(t *testing.T) {
	eachBegin(t, func(t *testing.T, e claimStopEnv, tok string, begin func(string, string) (Attempt, Step, error)) {
		a, st, err := begin("step-1", tok)
		if err != nil {
			t.Fatal(err)
		}
		check := func(tok string) {
			t.Helper()
			end := e.reads(t, func() StepEnd { return e.end(t, "step-1", tok) })
			if end.State != StepPending || end.Attempt.ID != a.ID || end.RequestKey != st.RequestKey || end.Operation != st.Operation || end.Outcome != "" {
				t.Fatalf("a pending step's end: %+v, want attempt %s and step %+v", end, a.ID, st)
			}
		}
		check(tok)
		if _, again, err := begin("step-1", tok); err != nil || again.RequestKey != st.RequestKey {
			t.Fatalf("the begin's replay after the question: %+v %v", again, err)
		}
		check(e.resume(t, tok))
	})
}

// The key of an update that another superseded is pending while the update
// is, and settled with it.
func TestEndStepOfASupersededKey(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	a, _ := e.runningClaim(t, "task-1")
	e.reader.setHold(heldAs(a, a.Fence, a.TaskRevision))
	a, first := e.beginWork(t, a, "step-1", IntentBlock, "waiting")
	_, second, err := e.s.SupersedeWorkWithToken(ctx, "step-2", e.indepTk, a.ID, first.RequestKey, IntentBlock, "waiting")
	if err != nil {
		t.Fatal(err)
	}
	for key, st := range map[string]Step{"step-1": first, "step-2": second} {
		if end := e.end(t, key, e.indepTk); end.State != StepPending || end.RequestKey != st.RequestKey {
			t.Fatalf("%s while the update is pending: %+v", key, end)
		}
	}
	e.reader.commitUpdate(second.RequestKey, updateReceipt(a, second.RequestKey))
	if _, set, err := e.settleKey(t, a, first.RequestKey, HintUnknown); err != nil || !set.Settled {
		t.Fatalf("settle by the superseded key: %+v %v", set, err)
	}
	for key, st := range map[string]Step{"step-1": first, "step-2": second} {
		if end := e.end(t, key, e.indepTk); end.State != StepSettled || end.RequestKey != st.RequestKey || end.Outcome != "committed" {
			t.Fatalf("%s after the update settled: %+v", key, end)
		}
	}
}

// settleNone settles a's step as not committed: aimem has nothing, and the
// proofs are over.
func (e claimStopEnv) settleNone(t *testing.T, a Attempt) Attempt {
	t.Helper()
	*e.now = e.now.Add(ProofLifetime + NoneFinalAfter)
	a, set, err := e.s.ReconcileStep(context.Background(), e.reader, a.ID)
	if err != nil || !set.Settled || set.Outcome != "not_committed" {
		t.Fatalf("settle as not committed: %+v %+v %v", a, set, err)
	}
	return a
}

// A settled step answers with its recorded outcome, whoever settled it.
func TestEndStepSettled(t *testing.T) {
	ctx := context.Background()
	for _, committed := range []bool{true, false} {
		t.Run(fmt.Sprintf("committed %v", committed), func(t *testing.T) {
			e := newClaimStopEnv(t)
			a, st, err := e.s.BeginClaimWithToken(ctx, "step-1", e.indepTk, e.claimInput("task-1"))
			if err != nil {
				t.Fatal(err)
			}
			want := "not_committed"
			if committed {
				want = "committed"
				e.reader.commit(st.CoordinationProof, receiptFor(a, st, "res-1", "1", 4))
				if _, set, err := e.s.ReconcileStep(ctx, e.reader, a.ID); err != nil || !set.Settled {
					t.Fatalf("settle: %+v %v", set, err)
				}
			} else {
				e.settleNone(t, a)
			}
			end := e.reads(t, func() StepEnd { return e.end(t, "step-1", e.indepTk) })
			if end.State != StepSettled || end.Outcome != want || end.Attempt.ID != a.ID || end.RequestKey != st.RequestKey ||
				end.Operation != ReservationClaim {
				t.Fatalf("the settled step's end: %+v, want %s", end, want)
			}
		})
	}
}

// One key that began two steps, in two sessions, which a store from before
// keyFree can hold: the pending one answers,
// else the newest that committed, else the newest.
func TestEndStepTwoSessions(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	claim := func(key string) Attempt {
		t.Helper()
		a, _, err := e.s.BeginClaimWithToken(ctx, key, e.indepTk, e.claimInput("task-1"))
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := e.s.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	asked := func(what string, want Attempt, state StepEndState, outcome string) {
		t.Helper()
		if end := e.end(t, "step-1", e.indepTk); end.Attempt.ID != want.ID || end.State != state || end.Outcome != outcome {
			t.Fatalf("%s: %+v, want attempt %s, %s %s", what, end, want.ID, state, outcome)
		}
	}
	first := claim("step-1")
	e.settleNone(t, first)
	second := claim("step-1b")
	// The second begin under the same key, as another session's receipt.
	exec(`UPDATE receipts SET key = 'step-1', scope = 'another-session' WHERE key = 'step-1b'`)
	outcome := func(a Attempt, outcome string) {
		t.Helper()
		exec(`UPDATE attempt_steps SET outcome = ? WHERE attempt_id = ?`, outcome, a.ID)
	}
	asked("the second is pending", second, StepPending, "")
	outcome(first, "committed")
	asked("the first committed and the second is pending", second, StepPending, "")
	outcome(first, "not_committed")
	e.settleNone(t, second)
	asked("neither committed", second, StepSettled, "not_committed")
	outcome(first, "committed")
	asked("the first committed", first, StepSettled, "committed")
	outcome(second, "committed")
	asked("both committed", second, StepSettled, "committed")
}

// A client that uses one key for two different begins has two steps under it,
// of two operations or of one operation on two attempts. The rule of
// TestEndStepTwoSessions answers for them too.
func TestEndStepOneKeyForTwoBegins(t *testing.T) {
	ctx := context.Background()
	asked := func(t *testing.T, e claimStopEnv, token, what string, want StepEnd) {
		t.Helper()
		got := e.reads(t, func() StepEnd { return e.end(t, "step-1", token) })
		if got.State != want.State || got.Attempt.ID != want.Attempt.ID || got.RequestKey != want.RequestKey ||
			got.Operation != want.Operation || got.Outcome != want.Outcome {
			t.Fatalf("%s: %+v, want %+v", what, got, want)
		}
	}
	for _, commits := range []bool{true, false} {
		t.Run(fmt.Sprintf("a claim and its update, which commits: %v", commits), func(t *testing.T) {
			e := newClaimStopEnv(t)
			a, claim, err := e.s.BeginClaimWithToken(ctx, "step-1", e.indepTk, e.claimInput("task-1"))
			if err != nil {
				t.Fatal(err)
			}
			e.reader.commit(claim.CoordinationProof, receiptFor(a, claim, "res-task-1", "1", 4))
			a, set, err := e.settle(t, e.indepTk, a, claim, HintCommitted)
			if err != nil || !set.Settled {
				t.Fatalf("settle the claim: %+v %v", set, err)
			}
			a, update := e.beginWork(t, a, "step-1", IntentBlock, "waiting")
			asked(t, e, e.indepTk, "the claim committed and the update is pending",
				StepEnd{State: StepPending, Attempt: a, RequestKey: update.RequestKey, Operation: ReservationUpdate})
			want := StepEnd{State: StepSettled, Attempt: a, RequestKey: update.RequestKey, Operation: ReservationUpdate, Outcome: "committed"}
			if commits {
				e.reader.commitUpdate(update.RequestKey, updateReceipt(a, update.RequestKey))
			} else {
				e.reader.setHold(heldAs(a, a.Fence, a.TaskRevision+1))
				want.RequestKey, want.Operation = claim.RequestKey, ReservationClaim
			}
			if _, set, err := e.settleKey(t, a, update.RequestKey, HintUnknown); err != nil || !set.Settled || (set.Outcome == "committed") != commits {
				t.Fatalf("settle the update: %+v %v", set, err)
			}
			asked(t, e, e.indepTk, "both settled", want)
		})
	}
	t.Run("an accept of two attempts", func(t *testing.T) {
		e := newClaimStopEnv(t)
		accept := func(a Attempt) (Attempt, Step) {
			t.Helper()
			a, st, err := e.s.BeginAcceptWithToken(ctx, "step-1", e.workerTok, a.ID, testPin.InstructionDigest)
			if err != nil {
				t.Fatal(err)
			}
			return a, st
		}
		first, _ := accept(e.offered(t, "task-1"))
		first = e.settleNone(t, first)
		_, withdraw, err := e.s.BeginWithdrawWithToken(ctx, "withdraw-1", e.leadTok, first.ID)
		if err != nil {
			t.Fatal(err)
		}
		e.reader.commit(withdraw.CoordinationProof, receiptFor(first, withdraw, "res-task-1", "2", 5))
		if _, set, err := e.settle(t, e.leadTok, first, withdraw, HintCommitted); err != nil || !set.Settled {
			t.Fatalf("settle the withdrawal: %+v %v", set, err)
		}
		// offered begins under one key of its own, so the second offer is a new one here.
		second, offer, err := e.s.BeginOfferWithToken(ctx, "offer-2", e.leadTok, e.offerInput(t, "task-2"))
		if err != nil {
			t.Fatal(err)
		}
		e.reader.commit(offer.CoordinationProof, receiptFor(second, offer, "res-task-2", "1", 4))
		if _, set, err := e.settle(t, e.leadTok, second, offer, HintCommitted); err != nil || !set.Settled {
			t.Fatalf("settle the second offer: %+v %v", set, err)
		}
		second, st := accept(second)
		asked(t, e, e.workerTok, "the first did not commit and the second is pending",
			StepEnd{State: StepPending, Attempt: second, RequestKey: st.RequestKey, Operation: st.Operation})
	})
}

// A closed key is its agent's own: another agent begins under it, and each
// is answered about itself.
func TestClosedKeyIsTheAgentsOwn(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	if end := e.end(t, "step-1", e.leadTok); end.State != StepNotBegun {
		t.Fatalf("the coordinator's key: %+v", end)
	}
	a, st, err := e.s.BeginClaimWithToken(ctx, "step-1", e.indepTk, e.claimInput("task-1"))
	if err != nil {
		t.Fatalf("another agent's begin under the key: %v", err)
	}
	if end := e.reads(t, func() StepEnd { return e.end(t, "step-1", e.leadTok) }); end.State != StepNotBegun {
		t.Fatalf("the coordinator, asked again: %+v", end)
	}
	if end := e.end(t, "step-1", e.indepTk); end.State != StepPending || end.Attempt.ID != a.ID || end.RequestKey != st.RequestKey {
		t.Fatalf("the other agent's own step: %+v", end)
	}
}

// A closed key holds in the agent's next session.
func TestClosedKeyHoldsInANewSession(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	e.end(t, "step-1", e.indepTk)
	b, err := e.s.AuthenticateSessionToken(ctx, e.indepTk)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.StopSession(ctx, operator(t), "stop-1", b.SessionID); err != nil {
		t.Fatal(err)
	}
	_, sec := e.p.enter("e-indep-2", e.indepAgent, e.teamID)
	if _, _, err := e.s.BeginClaimWithToken(ctx, "step-1", sec.Token.Reveal(), e.claimInput("task-1")); !errors.Is(err, ErrKeyClosed) {
		t.Fatalf("a begin under the key in the next session: %v", err)
	}
	if end := e.reads(t, func() StepEnd { return e.end(t, "step-1", sec.Token.Reveal()) }); end.State != StepNotBegun {
		t.Fatalf("the question in the next session: %+v", end)
	}
}

// A token that is not good, or ends before the transaction, asks nothing and
// closes nothing.
func TestEndStepRechecksTheToken(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	refused := func(what, tok string) {
		t.Helper()
		before := written(t, e.s)
		if end, err := e.s.EndStepWithToken(ctx, "step-1", tok); !errors.Is(err, ErrTokenInvalid) || end.State != "" {
			t.Fatalf("%s: %+v %v", what, end, err)
		}
		if after := written(t, e.s); after != before {
			t.Fatalf("%s wrote:\n%s", what, after)
		}
	}
	refused("an unknown token", "ast1_"+strings.Repeat("x", 43))
	old := e.indepTk
	e.indepTk = e.resume(t, old)
	refused("a token of the generation before", old)
	at := *e.now
	e.s.afterTokenLookup = func() { *e.now = at.Add(TokenLifetime + time.Hour) }
	refused("a token that expires before the transaction", e.indepTk)
	e.s.afterTokenLookup, *e.now = nil, at
	if end := e.end(t, "step-1", e.indepTk); end.State != StepNotBegun {
		t.Fatalf("the live token: %+v", end)
	}
	*e.now = at.Add(TokenLifetime + time.Hour)
	refused("an expired token, asking again about a closed key", e.indepTk)
}

// A begin whose step has neither a pending state nor an outcome, which no
// command makes, is no "not begun".
func TestEndStepWithoutOutcome(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	a, _, err := e.s.BeginClaimWithToken(ctx, "step-1", e.indepTk, e.claimInput("task-1"))
	if err != nil {
		t.Fatal(err)
	}
	e.settleNone(t, a)
	if _, err := e.s.db.Exec(`DELETE FROM attempt_steps WHERE attempt_id = ?`, a.ID); err != nil {
		t.Fatal(err)
	}
	if end, err := e.s.EndStepWithToken(ctx, "step-1", e.indepTk); !errors.Is(err, ErrStepUnknown) {
		t.Fatalf("the end of a step without an outcome: %+v %v", end, err)
	}
}

// A question whose write fails closes nothing: the begin still commits.
func TestEndStepWriteFails(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	boom := errors.New("disk")
	e.s.beforeReceipt = func(op string) error { return boom }
	before := written(t, e.s)
	if end, err := e.s.EndStepWithToken(ctx, "step-1", e.indepTk); !errors.Is(err, boom) || end.State != "" {
		t.Fatalf("a failed write: %+v %v", end, err)
	}
	e.s.beforeReceipt = nil
	if after := written(t, e.s); after != before {
		t.Fatalf("a failed question wrote:\n%s", after)
	}
	if _, _, err := e.s.BeginClaimWithToken(ctx, "step-1", e.indepTk, e.claimInput("task-1")); err != nil {
		t.Fatalf("the begin after a failed question: %v", err)
	}
}

// removeMember ends agentID's session and removes it from the team.
func (e claimStopEnv) removeMember(t *testing.T, token, agentID string) {
	t.Helper()
	ctx := context.Background()
	b, err := e.s.AuthenticateSessionToken(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.StopSession(ctx, operator(t), "stop-"+b.SessionID, b.SessionID); err != nil {
		t.Fatal(err)
	}
	var revision int64
	if err := e.s.db.QueryRow(`SELECT revision FROM memberships WHERE team_id = ? AND agent_id = ?`, e.teamID, agentID).
		Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if err := e.s.RemoveMember(ctx, operator(t), "remove-"+agentID, e.teamID, agentID, revision, ""); err != nil {
		t.Fatal(err)
	}
}

// A removed member's token asks nothing. Restored, or a member of another
// team by then, the agent is answered about the step it began before.
func TestEndStepAfterTeamLeft(t *testing.T) {
	ctx := context.Background()
	for _, restored := range []bool{true, false} {
		t.Run(fmt.Sprintf("restored %v", restored), func(t *testing.T) {
			e := newClaimStopEnv(t)
			a, st, err := e.s.BeginClaimWithToken(ctx, "step-1", e.indepTk, e.claimInput("task-1"))
			if err != nil {
				t.Fatal(err)
			}
			e.settleNone(t, a)
			e.removeMember(t, e.indepTk, e.indep)
			if end, err := e.s.EndStepWithToken(ctx, "step-1", e.indepTk); !errors.Is(err, ErrTokenInvalid) {
				t.Fatalf("a removed member's question: %+v %v", end, err)
			}
			team := e.teamID
			if restored {
				if _, err := e.s.RestoreMember(ctx, operator(t), "restore", team, e.indep); err != nil {
					t.Fatal(err)
				}
			} else {
				team = mustTeam(t, e.s, "t2", "other", ProjectRef{HubID: "hub-test", ProjectID: "project-t"}).ID
				if _, err := e.s.AddMember(ctx, operator(t), "add-2", team, e.indep, RoleIndependent); err != nil {
					t.Fatal(err)
				}
			}
			_, sec := e.p.enter("e-again", e.indepAgent, team)
			end := e.reads(t, func() StepEnd { return e.end(t, "step-1", sec.Token.Reveal()) })
			if end.State != StepSettled || end.Attempt.ID != a.ID || end.RequestKey != st.RequestKey || end.Outcome != "not_committed" {
				t.Fatalf("the question after the return: %+v", end)
			}
			if end := e.end(t, "step-2", sec.Token.Reveal()); end.State != StepNotBegun {
				t.Fatalf("an unused key after the return: %+v", end)
			}
		})
	}
}

// A coordinator can leave its team while its finalize of a running attempt
// is pending. The step is still its own, and pending, in its next team; the
// settle there is refused.
func TestEndStepPendingAfterTeamLeft(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	a, seq := e.submitted(t, "task-1")
	if _, err := e.s.ReviewWithToken(ctx, "review-1", e.leadTok, a.ID, ResultReview{ResultSeq: seq, Decision: ReviewAccept}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.ConfirmDeliveryWithToken(ctx, "confirm-1", e.leadTok, a.ID, seq, deliveryEvidence); err != nil {
		t.Fatal(err)
	}
	_, st, err := e.s.BeginFinalizeWithToken(ctx, "step-1", e.leadTok, a.ID, seq)
	if err != nil {
		t.Fatal(err)
	}
	e.removeMember(t, e.leadTok, e.lead)
	other := mustTeam(t, e.s, "t2", "other", ProjectRef{HubID: "hub-test", ProjectID: "project-t"}).ID
	if _, err := e.s.AddMember(ctx, operator(t), "add-2", other, e.lead, RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	lead, err := e.s.GetAgent(ctx, e.lead)
	if err != nil {
		t.Fatal(err)
	}
	_, sec := e.p.enter("e-again", lead, other)
	tok := sec.Token.Reveal()
	if _, _, err := e.s.SettleWithToken(ctx, tok, e.reader, a.ID, st.RequestKey, report(HintUnknown)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a settle from another team: %v", err)
	}
	if end := e.reads(t, func() StepEnd { return e.end(t, "step-1", tok) }); end.State != StepPending || end.RequestKey != st.RequestKey {
		t.Fatalf("the pending step's end: %+v", end)
	}
	e.settleNone(t, a)
	if end := e.end(t, "step-1", tok); end.State != StepSettled || end.Outcome != "not_committed" {
		t.Fatalf("the settled step's end: %+v", end)
	}
}

// aicrewd reads no receipt of another agent: a key under which only another
// agent began a step is unused for the one that asks. The other agent's step
// is neither shown nor changed, and that agent's begin under another key
// that the asking one closed commits too.
func TestEndStepReadsNoOtherAgentsReceipt(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	_, st, err := e.s.BeginClaimWithToken(ctx, "step-1", e.indepTk, e.claimInput("task-1"))
	if err != nil {
		t.Fatal(err)
	}
	before := e.steps(t)
	if end := e.end(t, "step-1", e.leadTok); end != (StepEnd{State: StepNotBegun}) {
		t.Fatalf("the coordinator's question about its own key: %+v", end)
	}
	if after := e.steps(t); after != before {
		t.Fatalf("the question changed a step:\n%s\nbefore:\n%s", after, before)
	}
	if end := e.end(t, "step-1", e.indepTk); end.State != StepPending || end.RequestKey != st.RequestKey {
		t.Fatalf("the member's own step: %+v", end)
	}
	if _, again, err := e.s.BeginClaimWithToken(ctx, "step-1", e.indepTk, e.claimInput("task-1")); err != nil || again.RequestKey != st.RequestKey {
		t.Fatalf("the member's own replay afterwards: %+v %v", again, err)
	}
	e.end(t, "step-2", e.indepTk)
	if _, _, err := e.s.BeginOfferWithToken(ctx, "step-2", e.leadTok, e.offerInput(t, "task-2")); err != nil {
		t.Fatalf("the coordinator's begin under a key that the member closed: %v", err)
	}
}

// anew replaces token's session: the agent enters its team again.
func (e claimStopEnv) anew(t *testing.T, token string) string {
	t.Helper()
	ctx := context.Background()
	b, err := e.s.AuthenticateSessionToken(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.StopSession(ctx, operator(t), "stop-"+b.SessionID, b.SessionID); err != nil {
		t.Fatal(err)
	}
	a, err := e.s.GetAgent(ctx, b.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	_, sec := e.p.enter("anew-"+b.SessionID, a, e.teamID)
	return sec.Token.Reveal()
}

// steps are every step the store knows, settled or pending.
func (e claimStopEnv) steps(t *testing.T) string {
	t.Helper()
	var out []string
	for l := range strings.Lines(written(t, e.s)) {
		if strings.HasPrefix(l, "attempt ") || strings.HasPrefix(l, "alias ") || strings.HasPrefix(l, "step ") {
			out = append(out, strings.TrimSpace(l))
		}
	}
	return strings.Join(out, "\n")
}

// A key that began a step begins no other one in the agent's next session,
// while the step is pending and after it settled, whichever begin it is. The
// offer and the claim are refused; the others find their own receipt.
func TestBegunKeyBeginsNothingInANewSession(t *testing.T) {
	eachBegin(t, func(t *testing.T, e claimStopEnv, tok string, begin func(string, string) (Attempt, Step, error)) {
		a, st, err := begin("step-1", tok)
		if err != nil {
			t.Fatal(err)
		}
		creates := strings.HasSuffix(t.Name(), "/"+opOfferTask) || strings.HasSuffix(t.Name(), "/"+opClaimTask)
		tok = e.anew(t, tok)
		again := func(when string) {
			t.Helper()
			before := e.steps(t)
			_, got, err := begin("step-1", tok)
			if creates && !errors.Is(err, ErrAttemptState) || err == nil && got.RequestKey != st.RequestKey {
				t.Fatalf("the key %s, in a new session: %+v %v", when, got, err)
			}
			if after := e.steps(t); after != before {
				t.Fatalf("the key %s, in a new session, changed a step:\n%s\nbefore:\n%s", when, after, before)
			}
		}
		again("while its step is pending")
		if end := e.end(t, "step-1", tok); end.State != StepPending || end.RequestKey != st.RequestKey {
			t.Fatalf("the step's end: %+v", end)
		}
		if st.CoordinationProof == "" {
			return // an update settles by its receipt alone
		}
		e.settleNone(t, a)
		tok = e.anew(t, tok)
		again("after its step settled")
	})
}

// The same key's begins of two sessions meet in both orders: one attempt
// comes of them, never two.
func TestOneKeyInTwoSessions(t *testing.T) {
	for _, c := range beginCases()[:2] {
		t.Run(c.op+", the new session first", func(t *testing.T) {
			e, tok, begin := c.setup(t)
			var st Step
			var err error
			// The old session's begin has found its session and not written.
			e.s.afterTokenLookup = func() {
				e.s.afterTokenLookup = nil
				_, st, err = begin("step-1", e.anew(t, tok))
			}
			if _, _, old := begin("step-1", tok); !errors.Is(old, ErrTokenInvalid) || err != nil {
				t.Fatalf("the old session's begin: %v, the new one's: %v", old, err)
			}
			e.oneAttempt(t, st, nil)
		})
		t.Run(c.op+", the old session first", func(t *testing.T) {
			e, tok, begin := c.setup(t)
			got := make(chan error, 1)
			// The old session's begin holds the write lock: the session's
			// end, the next entry and its begin all come after it.
			e.s.beforeReceipt = func(string) error {
				e.s.beforeReceipt = nil
				go func() {
					_, _, err := begin("step-1", e.anew(t, tok))
					got <- err
				}()
				return nil
			}
			_, st, err := begin("step-1", tok)
			if second := <-got; !errors.Is(second, ErrAttemptState) {
				t.Fatalf("the new session's begin: %v, the old one's: %v", second, err)
			}
			e.oneAttempt(t, st, err)
		})
	}
}

// oneAttempt checks that one attempt exists. Its begin answered st, or
// failed with err after it had committed, when its session ended meanwhile.
func (e claimStopEnv) oneAttempt(t *testing.T, st Step, err error) {
	t.Helper()
	var n int
	var key string
	if qerr := e.s.db.QueryRow(`SELECT COUNT(*), MAX(pending_key) FROM attempts`).Scan(&n, &key); qerr != nil || n != 1 || key == "" ||
		err == nil && key != st.RequestKey {
		t.Fatalf("%d attempts, the last with key %q, want one with %q: %v", n, key, st.RequestKey, qerr)
	}
}

// Two agents may begin under equal keys, each in its own session.
func TestEqualKeysOfTwoAgents(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	if _, _, err := e.s.BeginClaimWithToken(ctx, "step-1", e.indepTk, e.claimInput("task-1")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.s.BeginOfferWithToken(ctx, "step-1", e.leadTok, e.offerInput(t, "task-2")); err != nil {
		t.Fatalf("another agent's begin under an equal key: %v", err)
	}
}
