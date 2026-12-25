package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// freeNotices is what the close of an attempt told m: the READY-list
// messages that say a worker is free, in the order written.
func freeNotices(t *testing.T, s *Store, teamID string, m crewMember) []string {
	t.Helper()
	items, err := pendingMessages(context.Background(), s.db, teamID, m.agent.ID, maxInboxPage)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, it := range items {
		if it.Kind == KindLifecycle && strings.HasPrefix(it.Text, "Attempt ") && strings.Contains(it.Text, "is free") {
			out = append(out, it.Text)
		}
	}
	return out
}

// boardFeed records READY tasks of hub-a/project-a as the board feed
// would, one page per call.
type boardFeed struct {
	s    *Store
	page int
}

func (b *boardFeed) ready(t *testing.T, tasks ...string) {
	t.Helper()
	page := BoardPage{From: fmt.Sprintf("c%d", b.page), Cursor: fmt.Sprintf("c%d", b.page+1)}
	if b.page == 0 {
		page.From = ""
	}
	at := *clock(b.s)
	for _, id := range tasks {
		page.Changes = append(page.Changes, readyChange(id, 2, at))
	}
	if _, err := b.s.RecordBoardPage(context.Background(), ReconcilerCaller(), "hub-a", page); err != nil {
		t.Fatal(err)
	}
	b.page++
}

func freeText(a Attempt, reason, worker, list string) string {
	return "Attempt " + a.ID + " of task hub-a/project-a/" + a.Task.TaskID + " closed (" + reason + "), so its worker " +
		worker + " is free, " + list
}

// pausedText is freeText for a worker that a pause holds.
func pausedText(a Attempt, reason, worker, list string) string {
	return "Attempt " + a.ID + " of task hub-a/project-a/" + a.Task.TaskID + " closed (" + reason + "), and its worker " +
		worker + " was paused at that moment, " + list
}

// When an attempt that held a worker closes, the coordinators get the READY
// tasks that wait (task 01a23fdc-02b1), never the closed attempt's own task,
// and never a task with an open attempt of the team. A close with nothing
// else READY writes nothing.
func TestAClosedAttemptTellsTheCoordinatorWhatWaits(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	e := newExecTeam(t, s)
	feed := &boardFeed{s: s}
	second := joinCrew(t, s, e.tm.ID, "second", RoleWorker)
	decline := func(key string, a Attempt) {
		t.Helper()
		if _, err := s.DeclineOffer(ctx, e.builder.caller, key, a.ID, e.builder.sess.ID, e.builder.sess.Generation); err != nil {
			t.Fatal(err)
		}
	}
	release := func(key string, a Attempt) Attempt {
		t.Helper()
		out, err := e.release(t, key, a)
		if err != nil || out.State != AttemptClosed {
			t.Fatalf("release: %+v %v", out, err)
		}
		return out
	}
	want := func(step string, texts ...string) {
		t.Helper()
		if got := freeNotices(t, s, e.tm.ID, e.lead); strings.Join(got, "\n") != strings.Join(texts, "\n") {
			t.Fatalf("%s:\n got %q\nwant %q", step, got, texts)
		}
	}

	// Nothing READY: a decline and its release write nothing.
	release("r0", func() Attempt { a := e.offer(t, "o0", "task-1"); decline("d0", a); return a }())
	want("an empty board")

	// Only the declined task READY: it is never named, so nothing is written.
	feed.ready(t, "task-1")
	a1 := e.offer(t, "o1", "task-1")
	decline("d1", a1)
	release("r1", a1)
	want("a decline with only its own task READY")

	// Another task READY: the message names it, and only it.
	feed.ready(t, "task-2")
	a2 := e.offer(t, "o2", "task-1")
	decline("d2", a2)
	release("r2", a2)
	one := freeText(a2, "declined", "builder",
		"1 task is READY on the board in project project-a with no open attempt of the team: task-2.")
	want("a decline with another task READY", one)
	// The same release seen again writes nothing more.
	if _, err := e.release(t, "r2", a2); err != nil {
		t.Fatal(err)
	}
	want("the release replayed", one)

	// Several READY, a withdraw: all are named but the withdrawn one.
	feed.ready(t, "task-3")
	a3 := e.offer(t, "o3", "task-1")
	release("r3", a3)
	several := freeText(a3, "withdrawn", "builder",
		"2 tasks are READY on the board in project project-a with no open attempt of the team: task-2, task-3.")
	want("a withdraw with several READY", one, several)

	// Two open attempts: the close of the first leaves out the task the
	// other still holds; the close of the last names it again.
	held := e.offer(t, "o4", "task-2")
	req := e.offerReq("task-1")
	req.WorkerAgentID = second.agent.ID
	other, err := s.OfferTask(ctx, e.lead.caller, e.port, "o5", req)
	if err != nil {
		t.Fatal(err)
	}
	release("r5", other)
	first := freeText(other, "withdrawn", "second",
		"1 task is READY on the board in project project-a with no open attempt of the team: task-3.")
	want("the first of two open attempts closed", one, several, first)
	release("r4", held)
	last := freeText(held, "withdrawn", "builder",
		"2 tasks are READY on the board in project project-a with no open attempt of the team: task-1, task-3.")
	want("the last of two open attempts closed", one, several, first, last)
}

// A finalize frees the worker too, and the message is written whatever the
// coordinator's state: with its session stopped the message waits in its
// inbox beside the start's own list (one turn for both), and while the team
// is paused it is stored like any message, which the pause holds back from
// the coordinator's pending read (TestPauseHoldsThePendingRead) until the
// resume.
func TestAFinalizeTellsAStoppedOrPausedCoordinator(t *testing.T) {
	ctx := context.Background()
	e, a := running(t)
	s := e.s
	feed := &boardFeed{s: s}
	feed.ready(t, "task-1", "task-2")
	a = e.mustWork(t, "w1", a, IntentSubmit, "https://example.invalid/pull/1")
	if _, err := e.review(t, "rv1", a, e.lead, 1, ReviewAccept); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StopSession(ctx, operator(t), "stop-lead", e.lead.sess.ID); err != nil {
		t.Fatal(err)
	}
	op := operator(t)
	if _, err := s.SetPause(ctx, op, "p1", e.tm.ID, "", true, "the hub is upgraded"); err != nil {
		t.Fatal(err)
	}
	got, err := e.finalize(t, "f1", a, e.builder, 1, devDelivery("1"))
	if err != nil || got.State != AttemptClosed {
		t.Fatalf("finalize: %+v %v", got, err)
	}
	want := pausedText(got, "finalized", "builder",
		"1 task is READY on the board in project project-a with no open attempt of the team: task-2.")
	if n := readyLists(t, s, e.tm.ID, e.lead); len(n) != 1 || n[0] != want {
		t.Fatalf("stored for the stopped, paused coordinator: %q", n)
	}
	if e.lead.sess, err = s.StartSession(ctx, e.lead.caller, "start-lead-2", e.tm.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetPause(ctx, op, "p2", e.tm.ID, "", false, ""); err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, it := range read(t, s, e.lead, 10) {
		texts = append(texts, it.Text)
	}
	joined := strings.Join(texts, "\n")
	if !strings.Contains(joined, want) || !strings.Contains(joined,
		"At this coordinator session's start, 2 tasks are READY on the board in project project-a with no open attempt of the team: task-1, task-2.") {
		t.Fatalf("after the resume the coordinator read %q", texts)
	}
}

// A claim aimem refused closes an attempt that never held its member: it
// writes no READY list. A recovered close frees the member and writes one,
// once.
func TestClaimClosesAndTheReadyList(t *testing.T) {
	ctx := context.Background()
	e := newClaimStopEnv(t)
	if _, err := e.s.RecordBoardPage(ctx, ReconcilerCaller(), "hub-test", BoardPage{Cursor: "c1", Changes: []BoardChange{
		{ProjectID: "project-t", TaskID: "task-9", Revision: 2, From: "BACKLOG", To: "READY", At: *e.now}}}); err != nil {
		t.Fatal(err)
	}
	isFree := func() []string {
		t.Helper()
		var out []string
		var rows []InboxItem
		rows, err := pendingMessages(ctx, e.s.db, e.teamID, e.lead, maxInboxPage)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range rows {
			if strings.Contains(it.Text, "is free") {
				out = append(out, it.Text)
			}
		}
		return out
	}

	a, st, err := e.s.BeginClaimWithToken(ctx, "claim-1", e.indepTk, e.claimInput("task-1"))
	if err != nil {
		t.Fatal(err)
	}
	refused := StepReport{Outcome: HintRefused, Code: "process_mismatch"}
	if _, _, err := e.s.SettleWithToken(ctx, e.indepTk, e.reader, a.ID, st.RequestKey, refused); err != nil {
		t.Fatal(err)
	}
	*e.now = e.now.Add(NoneFinalAfter)
	if a, _, err = e.s.SettleWithToken(ctx, e.indepTk, e.reader, a.ID, st.RequestKey, refused); err != nil || a.State != AttemptClosed {
		t.Fatalf("the refused claim: %+v %v", a, err)
	}
	if n := isFree(); len(n) != 0 {
		t.Fatalf("a refused claim wrote %q", n)
	}

	b, _ := e.runningClaim(t, "task-2")
	hold := ScopeHold{State: ScopeClosed, ReservationID: b.ReservationID, ClosingFence: "2", ClosedBy: "recovery_release",
		ClosedAt: "2026-09-28T04:12:00Z", TaskRevision: 6}
	got, ok, err := e.s.CloseRecovered(ctx, b.ID, hold)
	if err != nil || !ok {
		t.Fatalf("recovered: %v %v", ok, err)
	}
	want := "Attempt " + got.ID + " of task hub-test/project-t/task-2 closed (recovered), so its worker indep is free, " +
		"1 task is READY on the board in project project-t with no open attempt of the team: task-9."
	if n := isFree(); len(n) != 1 || n[0] != want {
		t.Fatalf("the recovered close wrote %q", n)
	}
	if _, ok, err := e.s.CloseRecovered(ctx, b.ID, hold); err != nil || ok {
		t.Fatalf("recovered again: %v %v", ok, err)
	}
	if n := isFree(); len(n) != 1 {
		t.Fatalf("the recovered close seen twice wrote %q", n)
	}
}

// A stop's release frees the worker: the stopped task, released to READY,
// is its own and is not named; another READY task is.
func TestAStopsReleaseTellsTheCoordinator(t *testing.T) {
	e, a := running(t)
	feed := &boardFeed{s: e.s}
	feed.ready(t, "task-1", "task-2")
	if _, err := e.requestStop(t, "stop", a, e.lead, "priorities changed"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.confirmStop(t, "confirm", a); err != nil {
		t.Fatal(err)
	}
	got, err := e.releaseStopped(t, "release", a, ReleaseReady, "")
	if err != nil || got.State != AttemptClosed {
		t.Fatalf("release = %+v, %v", got, err)
	}
	want := freeText(got, "stopped", "builder",
		"1 task is READY on the board in project project-a with no open attempt of the team: task-2.")
	if n := freeNotices(t, e.s, e.tm.ID, e.lead); len(n) != 1 || n[0] != want {
		t.Fatalf("after the stop's release: %q", n)
	}
}

// A close names its attempt, task and reason only in its own project's
// message: another project's message says that a worker of the team is
// free. After the team loses the closed attempt's project, the other
// project's message is still read and holds nothing of the lost one.
func TestAClosesListInAnotherProjectNamesNothingOfItsOwn(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	now := clock(s)
	e := newExecTeam(t, s)
	rc := ReconcilerCaller()
	a := e.offer(t, "o1", "task-1")
	*now = now.Add(time.Minute)
	if _, err := s.RecordTeamGrants(ctx, rc, e.tm.ID, TeamGrantsRead{HubID: "hub-a", State: GrantsEnabled, At: *now,
		Grants: []TeamGrant{{HubID: "hub-a", ProjectID: "project-a"}, {HubID: "hub-a", ProjectID: "project-b"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordBoardPage(ctx, rc, "hub-a", BoardPage{Cursor: "c1", Changes: []BoardChange{
		readyChange("task-2", 2, *now),
		{ProjectID: "project-b", TaskID: "b-1", Revision: 2, From: "BACKLOG", To: "READY", At: *now}}}); err != nil {
		t.Fatal(err)
	}
	closed, err := e.release(t, "r1", a)
	if err != nil || closed.State != AttemptClosed {
		t.Fatalf("release: %+v %v", closed, err)
	}
	own := freeText(closed, "withdrawn", "builder",
		"1 task is READY on the board in project project-a with no open attempt of the team: task-2.")
	other := "A worker of the team, builder, is free, 1 task is READY on the board in project project-b with no open attempt" +
		" of the team: b-1."
	if got := readyLists(t, s, e.tm.ID, e.lead); strings.Join(got, "\n") != own+"\n"+other {
		t.Fatalf("both projects granted:\n got %q", got)
	}

	*now = now.Add(time.Minute)
	if _, err := s.RecordTeamGrants(ctx, rc, e.tm.ID, TeamGrantsRead{HubID: "hub-a", State: GrantsEnabled, At: *now,
		Grants: []TeamGrant{{HubID: "hub-a", ProjectID: "project-b"}}}); err != nil {
		t.Fatal(err)
	}
	got := readyLists(t, s, e.tm.ID, e.lead)
	if len(got) != 1 || got[0] != other {
		t.Fatalf("project-a revoked: %q", got)
	}
	for _, leak := range []string{closed.ID, "project-a", "task-1", "withdrawn"} {
		if strings.Contains(got[0], leak) {
			t.Fatalf("project-b's message names %q of the revoked project: %q", leak, got[0])
		}
	}
}

// readyLists are the READY lists m can read now, of any lead.
func readyLists(t *testing.T, s *Store, teamID string, m crewMember) []string {
	t.Helper()
	items, err := pendingMessages(context.Background(), s.db, teamID, m.agent.ID, maxInboxPage)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, it := range items {
		if it.Kind == KindLifecycle && strings.Contains(it.Text, "READY on the board in project") {
			out = append(out, it.Text)
		}
	}
	return out
}

// A close whose worker a pause holds, its own or the team's, still lists
// the READY tasks, in the attempt's project and in another one, and calls
// the worker paused, not free. After the resume a close calls it free.
func TestACloseDoesNotCallAPausedWorkerFree(t *testing.T) {
	for _, whose := range []string{"member", "team"} {
		t.Run(whose, func(t *testing.T) {
			ctx := context.Background()
			s, _ := openTemp(t)
			now := clock(s)
			e := newExecTeam(t, s)
			rc, op := ReconcilerCaller(), operator(t)
			a := e.offer(t, "o1", "task-1")
			*now = now.Add(time.Minute)
			if _, err := s.RecordTeamGrants(ctx, rc, e.tm.ID, TeamGrantsRead{HubID: "hub-a", State: GrantsEnabled, At: *now,
				Grants: []TeamGrant{{HubID: "hub-a", ProjectID: "project-a"}, {HubID: "hub-a", ProjectID: "project-b"}}}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.RecordBoardPage(ctx, rc, "hub-a", BoardPage{Cursor: "c1", Changes: []BoardChange{
				readyChange("task-2", 2, *now),
				{ProjectID: "project-b", TaskID: "b-1", Revision: 2, From: "BACKLOG", To: "READY", At: *now}}}); err != nil {
				t.Fatal(err)
			}
			held := ""
			if whose == "member" {
				held = e.builder.agent.ID
			}
			if _, err := s.SetPause(ctx, op, "p1", e.tm.ID, held, true, "looked at"); err != nil {
				t.Fatal(err)
			}
			closed, err := e.release(t, "r1", a)
			if err != nil || closed.State != AttemptClosed {
				t.Fatalf("release: %+v %v", closed, err)
			}
			ownList := "1 task is READY on the board in project project-a with no open attempt of the team: task-2."
			otherList := "1 task is READY on the board in project project-b with no open attempt of the team: b-1."
			want := pausedText(closed, "withdrawn", "builder", ownList) + "\n" +
				"A worker of the team, builder, has no open attempt and was paused at that moment, " + otherList
			if got := strings.Join(readyLists(t, s, e.tm.ID, e.lead), "\n"); got != want {
				t.Fatalf("closed under a pause:\n got %q\nwant %q", got, want)
			}

			if _, err := s.SetPause(ctx, op, "p2", e.tm.ID, held, false, ""); err != nil {
				t.Fatal(err)
			}
			if closed, err = e.release(t, "r2", e.offer(t, "o2", "task-1")); err != nil {
				t.Fatal(err)
			}
			want += "\n" + freeText(closed, "withdrawn", "builder", ownList) + "\nA worker of the team, builder, is free, " + otherList
			if got := strings.Join(readyLists(t, s, e.tm.ID, e.lead), "\n"); got != want {
				t.Fatalf("closed after the resume:\n got %q\nwant %q", got, want)
			}
		})
	}
}

// With one worker paused, its waiting offer is withdrawn and the task is
// offered to the other worker, which accepts it while the pause lasts.
func TestAnOfferTakenBackFromAPausedWorkerGoesToAnother(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	e := newExecTeam(t, s)
	second := joinCrew(t, s, e.tm.ID, "second", RoleWorker)
	if _, err := s.SetPause(ctx, operator(t), "p1", e.tm.ID, e.builder.agent.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	first := e.offer(t, "o1", "task-1")
	if first.State != AttemptOffered {
		t.Fatalf("the offer to the paused worker: %+v", first)
	}
	req := e.offerReq("task-1")
	req.WorkerAgentID = second.agent.ID
	if _, err := s.OfferTask(ctx, e.lead.caller, e.port, "o2", req); !errors.Is(err, ErrTaskBusy) {
		t.Fatalf("a second offer before the withdrawal: %v", err)
	}
	if out, err := e.release(t, "r1", first); err != nil || out.State != AttemptClosed || out.CloseReason != "withdrawn" {
		t.Fatalf("the withdrawal: %+v %v", out, err)
	}
	a, err := s.OfferTask(ctx, e.lead.caller, e.port, "o3", req)
	if err != nil || a.State != AttemptOffered || a.WorkerAgentID != second.agent.ID {
		t.Fatalf("the offer to the other worker: %+v %v", a, err)
	}
	other := e
	other.builder = second
	if a = other.accept(t, "a1", a); a.State != AttemptRunning {
		t.Fatalf("the other worker's accept: %+v", a)
	}
	if p, err := s.PauseFor(ctx, e.tm.ID, e.builder.agent.ID); err != nil || p == nil {
		t.Fatalf("the first worker's pause: %+v %v", p, err)
	}
}
