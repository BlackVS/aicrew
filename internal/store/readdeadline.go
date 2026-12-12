package store

import (
	"context"
	"time"
)

// ReaderUntil is reader with every lookup bound by deadline, keeping a
// HubReader's hub, so that ReaderFor still narrows it to that hub's tasks;
// nil stays nil. aicrewd's settle route gives one request's lookups one
// deadline inside its write deadline (task 01a2694d-2df0): a lookup the
// deadline ends fails as any failed lookup does, and the step's outcome is
// unknown.
func ReaderUntil(reader ReservationReader, deadline time.Time) ReservationReader {
	switch r := reader.(type) {
	case nil:
		return nil
	case HubReader:
		return HubReader{ReservationReader: deadlineReader{r.ReservationReader, deadline}, HubID: r.HubID}
	default:
		return deadlineReader{reader, deadline}
	}
}

// deadlineReader is a read scope whose lookups end at one deadline.
type deadlineReader struct {
	r        ReservationReader
	deadline time.Time
}

func (d deadlineReader) ReceiptByProof(ctx context.Context, proofDigest string) (ScopeReceiptLookup, error) {
	ctx, cancel := context.WithDeadline(ctx, d.deadline)
	defer cancel()
	return d.r.ReceiptByProof(ctx, proofDigest)
}

func (d deadlineReader) ReceiptByKey(ctx context.Context, task TaskRef, op ReservationOp, keyDigest string) (ScopeReceiptLookup, error) {
	ctx, cancel := context.WithDeadline(ctx, d.deadline)
	defer cancel()
	return d.r.ReceiptByKey(ctx, task, op, keyDigest)
}

func (d deadlineReader) HoldStatus(ctx context.Context, task TaskRef) (ScopeHold, error) {
	ctx, cancel := context.WithDeadline(ctx, d.deadline)
	defer cancel()
	return d.r.HoldStatus(ctx, task)
}
