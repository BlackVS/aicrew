package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/aimemread"
	"github.com/BlackVS/aicrew/internal/privatefile"
	"github.com/BlackVS/aicrew/internal/privatefile/privatefiletest"
	"github.com/BlackVS/aicrew/internal/reconcile"
	"github.com/BlackVS/aicrew/internal/store"
)

const testReadCredential = "aimem_peer_0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f"

// readOverHTTPS, while set, gives setupCoordination's service the real read
// scope client, speaking HTTPS to the fake aimem's scope instead of calling
// it in process.
var readOverHTTPS bool

func writePrivate(t *testing.T, path, content string) {
	t.Helper()
	os.Remove(path)
	f, err := privatefile.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

// httpsReadScope serves the fake aimem's read scope over TLS, on exactly the
// scope's routes and headers, and returns the production client pinned to
// it.
func httpsReadScope(t *testing.T, aimem *fakeAimem) store.ReservationReader {
	t.Helper()
	prefix := "/v1/identity/peers/" + coordService + "/"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+testReadCredential ||
			r.Header.Get(aimemread.VersionHeader) != "1" || !strings.HasPrefix(r.URL.Path, prefix) {
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{"code": "peer_unauthenticated"})
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, prefix), "/")
		ctx := context.Background()
		var out any
		var err error
		switch {
		case len(parts) == 2 && parts[0] == "reservation-receipts":
			out, err = aimem.ReceiptByProof(ctx, parts[1])
		case len(parts) == 5 && parts[0] == "reservations" && parts[2] == "receipts":
			out, err = aimem.ReceiptByKey(ctx, store.TaskRef{TaskID: parts[1]}, store.ReservationOp(parts[3]), parts[4])
		case len(parts) == 2 && parts[0] == "reservations":
			out, err = aimem.HoldStatus(ctx, store.TaskRef{TaskID: parts[1]})
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	sum := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	dir := t.TempDir()
	read, redeem := filepath.Join(dir, "read.token"), filepath.Join(dir, "redemption.token")
	writePrivate(t, read, testReadCredential)
	writePrivate(t, redeem, "sample-redemption-credential")
	c, err := aimemread.New(aimemread.Config{BaseURL: srv.URL, ServiceID: coordService, TLSMode: "spki_sha256",
		TLSValue: "sha256-" + base64.StdEncoding.EncodeToString(sum[:]), TokenFile: read, RedemptionTokenFile: redeem})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.CheckCredential(); err != nil {
		t.Fatal(err)
	}
	return c
}

// The member-driven step flows settle through the production read scope
// client over HTTPS: offers, claims and stops, reviewed and confirmed
// finalizes, the complete loop, and proofless updates and their supersede.
func TestStepRoutesOverTheReadScope(t *testing.T) {
	readOverHTTPS = true
	t.Cleanup(func() { readOverHTTPS = false })
	for name, run := range map[string]func(*testing.T){
		"offer family":                TestStepRoutesEndToEnd,
		"a refused step waits":        TestStepRoutesRefusedStepWaits,
		"claim and stop":              TestClaimAndStopRoutesEndToEnd,
		"review, delivery, finalize":  TestReviewDeliveryFinalizeEndToEnd,
		"the complete loop":           TestCompleteLoopThroughTheRoutes,
		"updates and their supersede": TestSupersedeThroughTheRoutes,
	} {
		t.Run(name, run)
	}
}

// The read_token_file is optional, and is never the redemption file.
func TestConfigReadToken(t *testing.T) {
	withRead := strings.Replace(validAimem, "}", `,"read_token_file":"/etc/aicrew/read.token"}`, 1)
	c, err := ParseConfig([]byte(withAimem(withRead)))
	if err != nil || c.Aimem.ReadTokenFile != "/etc/aicrew/read.token" {
		t.Fatalf("read_token_file = %+v, %v", c.Aimem, err)
	}
	same := strings.Replace(validAimem, "}", `,"read_token_file":"/etc/aicrew/redemption.token"}`, 1)
	if _, err := ParseConfig([]byte(withAimem(same))); err == nil {
		t.Fatal("the redemption file as the read credential: accepted")
	}
}

// The service starts with the read scope only from a private file holding
// a peer credential that is not the redemption credential, and says what is
// wrong without the content; a good one gives the service the client.
func TestNewChecksReadCredential(t *testing.T) {
	certFile, keyFile, _ := testCert(t)
	st, err := newStores.Open(context.Background(), filepath.Join(t.TempDir(), "aicrew.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	redeem, read := filepath.Join(dir, "redemption.token"), filepath.Join(dir, "read.token")
	writePrivate(t, redeem, "sample-redemption-credential")
	opFile, _ := operatorToken(t)
	cfg := Config{StorePath: filepath.Join(t.TempDir(), "aicrew.db"), ListenAddr: "127.0.0.1:0", TLSCertFile: certFile, TLSKeyFile: keyFile, ServiceID: "aicrew-test", OperatorTokenFile: opFile,
		ShutdownTimeout: Duration(time.Second), Aimem: &AimemConfig{BaseURL: "https://hub.example",
			TLSTrustMode: "ca_dns", TLSTrustValue: "hub.example", RedemptionTokenFile: redeem, ReadTokenFile: read}}
	log := slogDiscard()
	refused := func(name string) {
		t.Helper()
		_, err := New(cfg, st, log)
		if err == nil || !strings.Contains(err.Error(), "read_token_file") || strings.Contains(err.Error(), testReadCredential) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	refused("a missing file")
	writePrivate(t, read, testReadCredential)
	if err := privatefiletest.Expose(read); err != nil {
		t.Fatal(err)
	}
	refused("a file readable by others")
	writePrivate(t, read, "not-a-peer-credential")
	refused("a malformed credential")
	writePrivate(t, read, testReadCredential)
	writePrivate(t, redeem, testReadCredential)
	refused("the redemption credential's secret")
	writePrivate(t, redeem, "sample-redemption-credential")
	s, err := New(cfg, st, log)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.reader.(*aimemread.Client); !ok || s.loop == nil {
		t.Fatalf("the service's read scope is %T, loop %v", s.reader, s.loop != nil)
	}
	// Serving starts the reconciliation loop, and stopping stops it.
	var logs syncBuffer
	s.log = slog.New(slog.NewTextHandler(&logs, nil))
	s.loop.Log = s.log
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- s.Serve(sctx, ln) }()
	deadline := time.Now().Add(hangGuard)
	for !strings.Contains(logs.String(), "reconcile: started") {
		if time.Now().After(deadline) {
			t.Fatalf("the loop did not start: %s", logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	if err := <-served; err != nil {
		t.Fatalf("serve: %v", err)
	}
	// Without a read credential, the service has no read scope.
	cfg.Aimem.ReadTokenFile = ""
	if s, err = New(cfg, st, log); err != nil || s.reader != nil || s.loop != nil {
		t.Fatalf("no read credential: reader %T, %v", s.reader, err)
	}
}

// With no member online, aicrewd's reconciler settles a member's claim and
// update that aimem committed but the member never settled, and closes as
// recovered an attempt whose reservation aimem closed outside aicrew: through
// the production read scope client over HTTPS.
func TestReconcilerSettlesCrashedSteps(t *testing.T) {
	readOverHTTPS = true
	t.Cleanup(func() { readOverHTTPS = false })
	ctx := context.Background()
	e := setupCoordination(t)
	loop := reconcile.New(e.store, e.srv.reader, slogDiscard())

	got := e.call(t, e.indep.token, ClaimPath, "claim-1", e.claimBody("task-1"))
	claim, id := stepOf(t, got), attemptOf(t, got)
	if code := e.aimem.send(t, e.task("task-1"), claim); code != "" {
		t.Fatalf("aimem refused the claim: %s", code)
	}
	// The member crashes: it never settles.
	if settled, _ := loop.Round(ctx); settled != 1 {
		t.Fatalf("the claim's round settled %d", settled)
	}
	if a, _ := e.store.GetAttempt(ctx, id); a.State != store.AttemptRunning {
		t.Fatalf("after the round: %+v", a)
	}

	upd := updateStepOf(t, e.call(t, e.indep.token, AttemptsPath+"/"+id+"/work", "block-1",
		map[string]string{"intent": "block", "detail": "waiting on design"}))
	if code := e.aimem.send(t, e.task("task-1"), upd); code != "" {
		t.Fatalf("aimem refused the update: %s", code)
	}
	if settled, _ := loop.Round(ctx); settled != 1 {
		t.Fatalf("the update's round settled %d", settled)
	}
	if a, _ := e.store.GetAttempt(ctx, id); a.Phase != store.PhaseBlocked || a.PendingKey != "" {
		t.Fatalf("after the update's round: %+v", a)
	}

	// An admin recovery at aimem closes the hold outside aicrew.
	a, _ := e.store.GetAttempt(ctx, id)
	e.aimem.mu.Lock()
	h := e.aimem.holds["task-1"]
	h.active, h.closedBy, h.fence = false, "recovery_release", h.fence+1
	e.aimem.mu.Unlock()
	if _, closed := loop.Round(ctx); closed != 1 {
		t.Fatalf("the recovery's round closed %d", closed)
	}
	if r, _ := e.store.GetAttempt(ctx, id); r.State != store.AttemptClosed || r.CloseReason != "recovered" ||
		r.RecoveredBy != "recovery_release" || r.ReservationID != "" || a.ReservationID == "" {
		t.Fatalf("the recovered attempt: %+v", r)
	}
}

// A claim replayed until it has more proofs than the loop reads in a
// minute, and committed under the newest, is settled by one round: the
// newest proof is read first.
func TestReconcilerReachesTheNewestOfManyProofs(t *testing.T) {
	readOverHTTPS = true
	t.Cleanup(func() { readOverHTTPS = false })
	ctx := context.Background()
	e := setupCoordination(t)
	loop := reconcile.New(e.store, e.srv.reader, slogDiscard())
	var claim store.Step
	var id string
	for i := 0; i < 31; i++ {
		got := e.call(t, e.indep.token, ClaimPath, "claim-1", e.claimBody("task-1"))
		claim, id = stepOf(t, got), attemptOf(t, got)
	}
	if code := e.aimem.send(t, e.task("task-1"), claim); code != "" {
		t.Fatalf("aimem refused the newest proof: %s", code)
	}
	if settled, _ := loop.Round(ctx); settled != 1 {
		t.Fatalf("the round settled %d", settled)
	}
	if a, _ := e.store.GetAttempt(ctx, id); a.State != store.AttemptRunning {
		t.Fatalf("after the round: %+v", a)
	}
}

// windowLoop is a reconciliation loop over e's read scope with a clock the
// test moves and a read window of perMinute. window runs the rounds of one
// minute at the production cadence, one every Tick, the ones after the
// budget is spent included.
func windowLoop(e *coordEnv, perMinute int) (*reconcile.Loop, func(context.Context)) {
	now := time.Now()
	loop := reconcile.New(e.store, e.srv.reader, slogDiscard())
	loop.Now = func() time.Time { return now }
	loop.PerMinute = perMinute
	return loop, func(ctx context.Context) {
		for range time.Minute / reconcile.Tick {
			loop.Round(ctx)
			now = now.Add(reconcile.Tick)
		}
	}
}

// indepUpdateWithMostKeys has the independent member claim task-1 and leave
// a block update that superseded the most keys it may: settling it reads its
// hold and MaxSupersededKeys+1 keys.
func indepUpdateWithMostKeys(t *testing.T, e *coordEnv) string {
	t.Helper()
	got := e.call(t, e.indep.token, ClaimPath, "claim-1", e.claimBody("task-1"))
	claim, id := stepOf(t, got), attemptOf(t, got)
	if code := e.aimem.send(t, e.task("task-1"), claim); code != "" {
		t.Fatalf("claim: %s", code)
	}
	settled(t, e.settleAs(t, e.indep, id, claim, "committed", ""), "committed", "running")
	path := AttemptsPath + "/" + id + "/work"
	upd := updateStepOf(t, e.call(t, e.indep.token, path, "block-0", map[string]string{"intent": "block", "detail": "waiting"}))
	for i := 1; i <= store.MaxSupersededKeys; i++ {
		upd = updateStepOf(t, e.call(t, e.indep.token, path, fmt.Sprintf("block-%d", i),
			map[string]string{"intent": "block", "detail": "waiting", "supersedes": upd.RequestKey}))
	}
	refused(t, e.call(t, e.indep.token, path, "block-over",
		map[string]string{"intent": "block", "detail": "waiting", "supersedes": upd.RequestKey}),
		http.StatusConflict, "supersede_limit")
	return id
}

// workerRunning has the lead offer task-2 to the worker, who accepts: the
// worker then holds task-2's reservation.
func workerRunning(t *testing.T, e *coordEnv) string {
	t.Helper()
	got := e.call(t, e.lead.token, AttemptsPath, "offer-2", e.offerBody("task-2", time.Now().Add(time.Hour)))
	offer, id := stepOf(t, got), attemptOf(t, got)
	if code := e.aimem.send(t, e.task("task-2"), offer); code != "" {
		t.Fatalf("offer: %s", code)
	}
	settled(t, e.settleAs(t, e.lead, id, offer, "committed", ""), "committed", "offered")
	acc := e.accept(t, id, "accept-2")
	if code := e.aimem.send(t, e.task("task-2"), acc); code != "" {
		t.Fatalf("accept: %s", code)
	}
	settled(t, e.settleAs(t, e.worker, id, acc, "committed", ""), "committed", "running")
	return id
}

// recoverHold has aimem's admin recovery close task's hold at a later fence.
func (e *coordEnv) recoverHold(task string) {
	e.aimem.mu.Lock()
	h := e.aimem.holds[task]
	h.active, h.closedBy, h.fence = false, "recovery_release", h.fence+1
	e.aimem.mu.Unlock()
}

// An update with the most keys it may have, whose hold aimem then closes by
// an admin recovery, is settled not committed across read windows smaller
// than its scan, and the attempt is then closed as recovered: through the
// routes, the real store and the production client over HTTPS.
func TestReconcilerFinishesAnUpdateWithManyKeys(t *testing.T) {
	readOverHTTPS = true
	t.Cleanup(func() { readOverHTTPS = false })
	ctx := context.Background()
	e := setupCoordination(t)
	_, window := windowLoop(e, 5)
	id := indepUpdateWithMostKeys(t, e)
	e.recoverHold("task-1")
	for w := 0; w < 5; w++ {
		window(ctx)
		if a, _ := e.store.GetAttempt(ctx, id); a.State == store.AttemptClosed {
			if a.CloseReason != "recovered" || a.RecoveredBy != "recovery_release" || w < 2 {
				t.Fatalf("closed as %+v in window %d", a, w)
			}
			return
		}
	}
	a, _ := e.store.GetAttempt(ctx, id)
	t.Fatalf("five windows later the attempt is %+v", a)
}

// For each step kind, a step whose scan the read window interrupts does not
// starve the recoverable hold behind it: the next window reaches the hold.
func TestAnInterruptedStepDoesNotStarveARecoverableHold(t *testing.T) {
	for kind, pending := range map[string]func(*testing.T, *coordEnv) string{
		"an update whose hold has not moved": indepUpdateWithMostKeys,
		"a claim with more live proofs than a window": func(t *testing.T, e *coordEnv) string {
			var id string
			for i := 0; i < 7; i++ {
				id = attemptOf(t, e.call(t, e.indep.token, ClaimPath, "claim-1", e.claimBody("task-1")))
			}
			return id
		},
	} {
		t.Run(kind, func(t *testing.T) {
			readOverHTTPS = true
			t.Cleanup(func() { readOverHTTPS = false })
			ctx := context.Background()
			e := setupCoordination(t)
			_, window := windowLoop(e, 5)
			stuck := pending(t, e)
			recoverable := workerRunning(t, e)
			e.recoverHold("task-2")
			for w := 0; w < 2; w++ {
				window(ctx)
			}
			if a, _ := e.store.GetAttempt(ctx, recoverable); a.State != store.AttemptClosed || a.CloseReason != "recovered" {
				t.Fatalf("the recoverable hold after two windows: %+v", a)
			}
			if a, _ := e.store.GetAttempt(ctx, stuck); a.State == store.AttemptClosed {
				t.Fatalf("the interrupted step closed: %+v", a)
			}
		})
	}
}

// One peer credential per hub (aicrew task 01a27602-e8f8): the verifier,
// the read client and the team client all read the one file; of two such
// hubs the first serves the read scope; a bad file is refused at start,
// named by its key.
func TestNewBindsOnePeerCredential(t *testing.T) {
	certFile, keyFile, _ := testCert(t)
	st, err := newStores.Open(context.Background(), filepath.Join(t.TempDir(), "aicrew.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a-peer.token"), filepath.Join(dir, "b-peer.token")
	opFile, _ := operatorToken(t)
	hub := func(name, id, file string) AimemHub {
		return AimemHub{Name: name, HubID: id, PeerTokenFile: file, AimemConfig: AimemConfig{BaseURL: "https://" + name + ".example",
			TLSTrustMode: "ca_dns", TLSTrustValue: name + ".example"}}
	}
	cfg := Config{StorePath: filepath.Join(t.TempDir(), "aicrew.db"), ListenAddr: "127.0.0.1:0", TLSCertFile: certFile,
		TLSKeyFile: keyFile, ServiceID: "aicrew-test", OperatorTokenFile: opFile, ShutdownTimeout: Duration(time.Second),
		AimemHubs: []AimemHub{hub("a", "hub-a", a), hub("b", "hub-b", b)}}
	log := slogDiscard()
	if _, err := New(cfg, st, log); err == nil || !strings.HasPrefix(err.Error(), "aimem_hubs[0].peer_token_file: ") {
		t.Fatalf("a missing file: %v", err)
	}
	writePrivate(t, a, testReadCredential)
	writePrivate(t, b, "not-a-peer-credential")
	if _, err := New(cfg, st, log); err == nil || !strings.HasPrefix(err.Error(), "aimem_hubs[1].peer_token_file: ") ||
		strings.Contains(err.Error(), "not-a-peer-credential") {
		t.Fatalf("a malformed file: %v", err)
	}
	writePrivate(t, b, testReadCredential)
	s, err := New(cfg, st, log)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := s.reader.(store.HubReader); !ok || r.HubID != "hub-a" || s.loop == nil {
		t.Fatalf("the read scope is %#v", s.reader)
	}
	if v, ok := s.verifier.(hubVerifier); !ok || len(v) != 2 {
		t.Fatalf("verifiers %#v", s.verifier)
	}
	for _, name := range []string{"a", "b"} {
		if s.hubs[name].teams == nil {
			t.Fatalf("hub %s has no team client", name)
		}
	}
	// A forge identity's secret may not be the one file's credential.
	own := ownCredentialFiles(cfg)
	if !slices.Contains(own, a) || !slices.Contains(own, b) {
		t.Fatalf("own credential files %v", own)
	}
}
