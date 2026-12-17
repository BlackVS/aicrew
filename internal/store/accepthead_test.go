package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The store records the head an accept names, replaces it on a re-accept in
// each phase the accept is allowed in (submitted, accepted), and every
// writer that forgets an accept forgets its head too (rework here, a stop
// below). The finalize closes the attempt and keeps both as its record.
func TestAcceptedHeadWriters(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	a, seq := e.submitted(t, "task-1")
	if _, err := e.s.ObservePullWithToken(ctx, e.indepTk, observed(a.Branch)); err != nil {
		t.Fatal(err)
	}
	review := func(key string, in ResultReview) (Attempt, error) {
		in.ResultSeq = seq
		return e.s.ReviewWithToken(ctx, key, e.leadTok, a.ID, in)
	}

	// Submitted to accepted, then a re-accept in phase accepted at another
	// head replaces it.
	got, err := review("accept-1", ResultReview{Decision: ReviewAccept, Head: head1, Pull: 7})
	if err != nil || got.Phase != PhaseAccepted || got.AcceptedHead != head1 || got.AcceptedPull != 7 {
		t.Fatalf("accept: %+v %v", got, err)
	}
	if got, err = review("accept-2", ResultReview{Decision: ReviewAccept, Head: head2, Pull: 7}); err != nil ||
		got.Phase != PhaseAccepted || got.AcceptedHead != head2 {
		t.Fatalf("re-accept at another head: %+v %v", got, err)
	}
	// A re-accept with no head checked (no forge identity) replaces it with
	// none: the gate check then answers person.
	if got, err = review("accept-3", ResultReview{Decision: ReviewAccept}); err != nil || got.AcceptedHead != "" ||
		got.AcceptedPull != 0 {
		t.Fatalf("re-accept with no head: %+v %v", got, err)
	}
	if got, err = review("accept-4", ResultReview{Decision: ReviewAccept, Head: head1, Pull: 7}); err != nil || got.AcceptedHead != head1 {
		t.Fatalf("accept again: %+v %v", got, err)
	}

	// Rework forgets it with the accept.
	if got, err = review("rework-1", ResultReview{Decision: ReviewRework}); err != nil ||
		got.AcceptedResult != 0 || got.AcceptedHead != "" || got.AcceptedPull != 0 {
		t.Fatalf("rework: %+v %v", got, err)
	}
	stored, err := e.s.GetAttempt(ctx, a.ID)
	if err != nil || stored.AcceptedHead != "" || stored.AcceptedPull != 0 {
		t.Fatalf("the stored head after rework: %q %d %v", stored.AcceptedHead, stored.AcceptedPull, err)
	}
}

// A stop voids the accept (acceptanceVoided) and its head with it.
func TestAcceptedHeadClearedByStop(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	a, seq := e.submitted(t, "task-1")
	if _, err := e.s.ObservePullWithToken(ctx, e.indepTk, observed(a.Branch)); err != nil {
		t.Fatal(err)
	}
	if got, err := e.s.ReviewWithToken(ctx, "accept-1", e.leadTok, a.ID,
		ResultReview{ResultSeq: seq, Decision: ReviewAccept, Head: head1, Pull: 7}); err != nil || got.AcceptedHead != head1 {
		t.Fatalf("accept: %+v %v", got, err)
	}
	got, err := e.s.RequestStopWithToken(ctx, "stop-1", e.leadTok, a.ID, "priorities changed")
	if err != nil || got.AcceptedResult != 0 || got.AcceptedHead != "" || got.AcceptedPull != 0 {
		t.Fatalf("stop: %+v %v", got, err)
	}
}

// The store step's own checks of an accept's head: a full SHA only, no
// head on a rework, and the pull request the route read must still be the
// attempt's recorded one, or nothing is recorded.
func TestAcceptedHeadStoreChecks(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	a, seq := e.submitted(t, "task-1")
	review := func(key string, in ResultReview) error {
		in.ResultSeq = seq
		_, err := e.s.ReviewWithToken(ctx, key, e.leadTok, a.ID, in)
		return err
	}
	// No pull request recorded yet, while the route says it read one.
	err := review("accept-0", ResultReview{Decision: ReviewAccept, Head: head1, Pull: 7})
	if !errors.Is(err, ErrAttemptState) || !strings.Contains(err.Error(),
		"the attempt's pull request changed while the accept was checked; review it again") {
		t.Fatalf("no pull request recorded: %v", err)
	}
	if _, err := e.s.ObservePullWithToken(ctx, e.indepTk, observed(a.Branch)); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		in   ResultReview
		want error
		text string
	}{
		"another pull request": {ResultReview{Decision: ReviewAccept, Head: head1, Pull: 8}, ErrAttemptState,
			"the attempt's pull request changed while the accept was checked; review it again"},
		"an abbreviated head": {ResultReview{Decision: ReviewAccept, Head: head1[:12], Pull: 7}, ErrInvalid,
			"head must be a full commit SHA: 40 or 64 lowercase hexadecimal digits"},
		"an upper-case head": {ResultReview{Decision: ReviewAccept, Head: strings.ToUpper(head1), Pull: 7}, ErrInvalid,
			"head must be a full commit SHA: 40 or 64 lowercase hexadecimal digits"},
		"a head with no pull request read": {ResultReview{Decision: ReviewAccept, Head: head1}, ErrInvalid,
			"an accept's head needs the pull request the hub read it on"},
		"a rework with a head":         {ResultReview{Decision: ReviewRework, Head: head1}, ErrInvalid, "a rework names no head"},
		"a rework with a pull request": {ResultReview{Decision: ReviewRework, Pull: 7}, ErrInvalid, "a rework names no head"},
	} {
		t.Run(name, func(t *testing.T) {
			err := review("k-"+name, c.in)
			if !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.text) {
				t.Fatalf("got %v, want %v %q", err, c.want, c.text)
			}
			got, gerr := e.s.GetAttempt(ctx, a.ID)
			if gerr != nil || got.Phase != PhaseSubmitted || got.AcceptedHead != "" {
				t.Fatalf("recorded: %+v %v", got, gerr)
			}
		})
	}
}

func TestFullHead(t *testing.T) {
	for h, want := range map[string]bool{
		head1: true, strings.Repeat("a", 64): true,
		"": false, head1[:7]: false, head1[:39]: false, head1 + "0": false, strings.Repeat("a", 63): false,
		strings.Repeat("a", 65): false, strings.ToUpper(head1): false, " " + head1: false, head1 + "\n": false,
		strings.Repeat("g", 40): false,
	} {
		if FullHead(h) != want {
			t.Errorf("FullHead(%q) = %v", h, !want)
		}
	}
}
