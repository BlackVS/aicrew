package server

// The head an accept names (aicrew task 01a2781e-7386, the merge on the
// hub, part 1). Before the store step, the review route reads the attempt's
// pull request with the hub's own forge identity and refuses an accept
// whose head is not the forge's: the store records only a head the hub
// read. A project with no forge identity set keeps accepting with no head,
// and the answer says so; the gate check then answers person for it.

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/forgeident"
	"github.com/BlackVS/aicrew/internal/store"
)

// The accept's sentences, each held by a test.
const (
	acceptNoHead     = "an accept names the head it reviewed: head, the pull request's full commit SHA"
	acceptHeadShape  = "head must be a full commit SHA: 40 or 64 lowercase hexadecimal digits"
	reworkNamesHead  = "a rework names no head"
	acceptMoved      = "pull request %d is at %s, not at the head you reviewed (%s): review it again"
	acceptNoPull     = "no pull request is known for attempt %s: the worker's launcher reports it first"
	acceptClosed     = "pull request %d is closed: it cannot be accepted"
	acceptUnread     = "the hub could not read pull request %d with its own forge identity: the accept is not recorded; try again later"
	acceptNoFullHead = "the forge gave pull request %d no full head commit: the accept is not recorded; try again later"
	acceptIDUnusable = "the hub's forge identity for project %s cannot be used: the accept is not recorded; the operator checks it with aicrew forge-identity show"
	acceptIDsClosed  = "the hub's forge identities are not open: the accept is not recorded"
	acceptPullMoved  = "the attempt's pull request changed while the accept was checked; review it again"
	noteNoIdentity   = "the head was not checked: the hub has no forge identity for project %s"
	noteNoRepository = "the head was not checked: attempt %s records no repository the hub reads"
)

// acceptCheck is what the route found for an accept: the head and pull
// request the store records, or a note when the hub could not check a
// head; or a refusal already written (ok false).
type acceptCheck struct {
	head string
	pull int64
	note string
}

// checkAcceptHead checks an accept's or a rework's head before the store
// step. The head's shape is checked first, so a malformed head never costs
// a forge read; then only the team's current coordinator makes the hub
// read the forge. ok false means a refusal was written.
func (s *Server) checkAcceptHead(w http.ResponseWriter, r *http.Request, token, id string, in reviewBody) (acceptCheck, bool) {
	refuse := func(code, msg string) (acceptCheck, bool) {
		s.refuseSessionSaying(w, r, code, false, 0, msg)
		return acceptCheck{}, false
	}
	switch {
	case in.Decision == store.ReviewRework && in.Head != "":
		return refuse("invalid_request", reworkNamesHead)
	case in.Decision != store.ReviewAccept:
		return acceptCheck{head: in.Head}, true // the store judges the decision
	case in.Head == "":
		return refuse("invalid_request", acceptNoHead)
	case !store.FullHead(in.Head):
		return refuse("invalid_request", acceptHeadShape)
	}
	a, p, err := s.store.AcceptSubject(r.Context(), token, id)
	if err != nil {
		s.refuseSession(w, r, attemptRefusal(err), false, 0)
		return acceptCheck{}, false
	}
	if s.forgeIDs == nil {
		return refuse("forge_unavailable", acceptIDsClosed)
	}
	host, path, err := forge.Repository(a.Repository.URL)
	if err != nil {
		return acceptCheck{note: fmt.Sprintf(noteNoRepository, a.ID)}, true
	}
	ctx, cancel := context.WithTimeout(r.Context(), gateBudget)
	defer cancel()
	u, err := s.forgeIDs.Use(ctx, a.Task.ProjectID, host)
	switch {
	case errors.Is(err, forgeident.ErrNoIdentity):
		return acceptCheck{note: fmt.Sprintf(noteNoIdentity, a.Task.ProjectID)}, true
	case err != nil, u.Kind != forge.Kind(a.Repository.Kind):
		return refuse("forge_unavailable", fmt.Sprintf(acceptIDUnusable, a.Task.ProjectID))
	case p == nil:
		return refuse("accept_refused", fmt.Sprintf(acceptNoPull, a.ID))
	}
	pull, err := forge.HubClient(s.gateForge).HubPull(ctx, host, u.Kind, u.Token, path, p.Number)
	switch {
	case err != nil:
		return refuse("forge_unavailable", fmt.Sprintf(acceptUnread, p.Number))
	case pull.State != forge.PullOpen && pull.State != forge.PullMerged:
		return refuse("accept_refused", fmt.Sprintf(acceptClosed, p.Number))
	case !store.FullHead(pull.HeadCommit):
		return refuse("forge_unavailable", fmt.Sprintf(acceptNoFullHead, p.Number))
	case pull.HeadCommit != in.Head:
		return refuse("accept_refused", fmt.Sprintf(acceptMoved, p.Number, pull.HeadCommit, in.Head))
	}
	return acceptCheck{head: in.Head, pull: p.Number}, true
}
