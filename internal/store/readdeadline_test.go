package store

import (
	"context"
	"testing"
	"time"
)

type deadlineSeen struct{ at time.Time }

func (d *deadlineSeen) ReceiptByProof(ctx context.Context, _ string) (ScopeReceiptLookup, error) {
	d.at, _ = ctx.Deadline()
	return ScopeReceiptLookup{State: ScopeNone}, nil
}
func (d *deadlineSeen) ReceiptByKey(ctx context.Context, _ TaskRef, _ ReservationOp, _ string) (ScopeReceiptLookup, error) {
	d.at, _ = ctx.Deadline()
	return ScopeReceiptLookup{State: ScopeNone}, nil
}
func (d *deadlineSeen) HoldStatus(ctx context.Context, _ TaskRef) (ScopeHold, error) {
	d.at, _ = ctx.Deadline()
	return ScopeHold{State: ScopeNone}, nil
}

// ReaderUntil bounds each lookup by its deadline, keeps a hub reader's hub
// so that ReaderFor still refuses another hub's task, and leaves nil nil.
func TestReaderUntil(t *testing.T) {
	if ReaderUntil(nil, time.Now()) != nil {
		t.Fatal("nil became a reader")
	}
	seen := &deadlineSeen{}
	deadline := time.Now().Add(time.Hour)
	r := ReaderUntil(HubReader{ReservationReader: seen, HubID: "hub-a"}, deadline)
	if ReaderFor(r, "hub-b") != nil {
		t.Fatal("another hub's task is read through a bounded hub reader")
	}
	ctx := context.Background()
	for name, call := range map[string]func(ReservationReader){
		"proof": func(r ReservationReader) { r.ReceiptByProof(ctx, "p1_x") },
		"key":   func(r ReservationReader) { r.ReceiptByKey(ctx, TaskRef{}, ReservationUpdate, "k1_x") },
		"hold":  func(r ReservationReader) { r.HoldStatus(ctx, TaskRef{}) },
	} {
		seen.at = time.Time{}
		call(ReaderFor(r, "hub-a"))
		if !seen.at.Equal(deadline) {
			t.Fatalf("%s: deadline %v, want %v", name, seen.at, deadline)
		}
	}
}
