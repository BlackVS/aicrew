package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	endCoordinator = DirectionEnd{Kind: EndCoordinator}
	endAll         = DirectionEnd{Kind: EndAll}
)

func endMember(ref string) DirectionEnd { return DirectionEnd{Kind: EndMember, Ref: ref} }
func endName(ref string) DirectionEnd   { return DirectionEnd{Kind: EndName, Ref: ref} }

// mailTeam is a team on a hub whose members lead, w1 and w2 have the hub
// names lead.crew, w1.crew and w2.crew.
type mailTeam struct {
	t  *testing.T
	s  *Store
	id string
	// agent is each member's agent ID by its label.
	agent map[string]string
	n     int
}

func newMailTeam(t *testing.T) *mailTeam {
	t.Helper()
	s, _ := openTemp(t)
	tm, err := s.CreateTeam(context.Background(), operator(t), "team", NewTeam{Name: "crew", Hub: "main"})
	if err != nil {
		t.Fatal(err)
	}
	m := &mailTeam{t: t, s: s, id: tm.ID, agent: map[string]string{}}
	m.join("lead", RoleCoordinator)
	m.join("w1", RoleWorker)
	m.join("w2", RoleWorker)
	for _, l := range []string{"lead", "w1", "w2"} {
		m.name(l, l+".crew")
	}
	return m
}

func (m *mailTeam) join(label string, role Role) {
	m.t.Helper()
	a, _ := member(m.t, m.s, m.id, label, role)
	m.agent[label] = a.ID
}

func (m *mailTeam) name(label, name string) string {
	m.t.Helper()
	old, err := m.s.RecordTeamName(context.Background(), ReconcilerCaller(), m.id, m.agent[label], name)
	if err != nil {
		m.t.Fatal(err)
	}
	return old
}

func (m *mailTeam) set(from, to DirectionEnd, on bool) (Direction, error) {
	m.n++
	d, err := m.s.SetDirection(context.Background(), operator(m.t), fmt.Sprintf("set-%d", m.n), m.id, Direction{From: from, To: to, On: on})
	return d.Direction, err
}

func (m *mailTeam) must(from, to DirectionEnd, on bool) {
	m.t.Helper()
	if _, err := m.set(from, to, on); err != nil {
		m.t.Fatal(err)
	}
}

func (m *mailTeam) next() (RightCall, bool) {
	m.t.Helper()
	c, ok, err := m.s.NextRight(context.Background(), ReconcilerCaller(), m.id, time.Now())
	if err != nil {
		m.t.Fatal(err)
	}
	return c, ok
}

func (c RightCall) text() string {
	verb := "withdraw "
	if c.Give {
		verb = "give "
	}
	return verb + c.Sender + ">" + c.ToName
}

// drain takes every call that is due as done by the hub and answers them in
// their order.
func (m *mailTeam) drain() string {
	m.t.Helper()
	var out []string
	for {
		c, ok := m.next()
		if !ok {
			return strings.Join(out, ", ")
		}
		if len(out) > 100 {
			m.t.Fatalf("the calls do not end: %v", out)
		}
		out = append(out, c.text())
		if err := m.s.RightDone(context.Background(), ReconcilerCaller(), c); err != nil {
			m.t.Fatal(err)
		}
	}
}

func (m *mailTeam) want(what, got, want string) {
	m.t.Helper()
	if got != want {
		m.t.Fatalf("%s:\n got %s\nwant %s", what, got, want)
	}
}

func (m *mailTeam) table() TeamDirections {
	m.t.Helper()
	d, err := m.s.GetTeamDirections(context.Background(), operator(m.t), m.id)
	if err != nil {
		m.t.Fatal(err)
	}
	return d
}

// Each kind of end stands for its members, never for a pair of a name with
// itself, and two directions over one pair ask for one right.
func TestDirectionsCoverTheirMembers(t *testing.T) {
	m := newMailTeam(t)
	m.want("the default", m.drain(), "give lead.crew>w1.crew, give lead.crew>w2.crew")
	for _, c := range []struct {
		from, to  DirectionEnd
		give, off string
	}{
		{endMember("w1"), endCoordinator, "give w1.crew>lead.crew", "withdraw w1.crew>lead.crew"},
		{endMember(m.agent["w1"]), endMember("w2"), "give w1.crew>w2.crew", "withdraw w1.crew>w2.crew"},
		{endCoordinator, endMember("w1"), "", ""}, // the default asks for it already
		{endAll, endAll, "give w1.crew>lead.crew, give w2.crew>lead.crew, give w2.crew>w1.crew, give w1.crew>w2.crew",
			"withdraw w1.crew>lead.crew, withdraw w2.crew>lead.crew, withdraw w2.crew>w1.crew, withdraw w1.crew>w2.crew"},
		{endName("hub:owner"), endCoordinator, "give owner>lead.crew", "withdraw owner>lead.crew"},
		{endName("ops.other-1"), endAll, "give ops.other-1>lead.crew, give ops.other-1>w1.crew, give ops.other-1>w2.crew",
			"withdraw ops.other-1>lead.crew, withdraw ops.other-1>w1.crew, withdraw ops.other-1>w2.crew"},
	} {
		what := fmt.Sprintf("%v -> %v", c.from, c.to)
		m.must(c.from, c.to, true)
		m.must(c.from, c.to, true) // a repeat
		m.want(what+" on", m.drain(), c.give)
		m.must(c.from, c.to, false)
		m.want(what+" off", m.drain(), c.off)
	}
	m.must(endCoordinator, endAll, false)
	m.want("the default off", m.drain(), "withdraw lead.crew>w1.crew, withdraw lead.crew>w2.crew")
	m.must(endCoordinator, endAll, true)
	m.want("the default on again", m.drain(), "give lead.crew>w1.crew, give lead.crew>w2.crew")
}

// A narrower direction turned off leaves what a wider one asks for.
func TestAWiderDirectionKeepsTheRight(t *testing.T) {
	m := newMailTeam(t)
	m.must(endMember("w1"), endCoordinator, true)
	m.must(endAll, endCoordinator, true)
	m.drain()
	m.must(endMember("w1"), endCoordinator, false)
	m.want("w1 off", m.drain(), "")
	by := m.table().Wanted()[RightKey{m.agent["lead"], "lead.crew", "w1.crew"}]
	if len(by) != 1 || by[0].From != endAll {
		t.Fatalf("kept by %+v", by)
	}
}

// What a direction refuses, each stored nowhere.
func TestSetDirectionRefuses(t *testing.T) {
	m := newMailTeam(t)
	other := mustTeam(t, m.s, "other", "other")
	stranger, _ := member(t, m.s, other.ID, "stranger", RoleWorker)
	for name, c := range map[string]struct{ from, to DirectionEnd }{
		"an empty name":         {endName(""), endAll},
		"only the prefix":       {endName("hub:"), endAll},
		"a name of 65":          {endName(strings.Repeat("a", 65)), endAll},
		"capitals":              {endName("Owner"), endAll},
		"a space":               {endName("the owner"), endAll},
		"a local name":          {endName("local:owner"), endAll},
		"a control character":   {endName("owner\n"), endAll},
		"the word all":          {endName("all"), endAll},
		"a conversation":        {endName("c12"), endAll},
		"a member's name":       {endName("w1.crew"), endAll},
		"a name written to":     {endCoordinator, endName("owner")},
		"an unknown member":     {endMember("w9"), endAll},
		"another team's member": {endMember(stranger.ID), endAll},
		"no member":             {endMember(""), endAll},
		"a member to itself":    {endMember("w1"), endMember(m.agent["w1"])},
		"text after all":        {endAll, DirectionEnd{Kind: EndAll, Ref: "x"}},
		"text after the role":   {DirectionEnd{Kind: EndCoordinator, Ref: "lead"}, endAll},
		"another kind":          {DirectionEnd{Kind: "worker"}, endAll},
		"no kind":               {DirectionEnd{}, endAll},
		"no recipient":          {endAll, DirectionEnd{}},
	} {
		for _, on := range []bool{false, true} { // off first
			if _, err := m.set(c.from, c.to, on); !errors.Is(err, ErrInvalid) || strings.ContainsAny(err.Error(), "\n") ||
				strings.Contains(err.Error(), "w1.crew") {
				t.Errorf("%s, on %v: %v", name, on, err)
			}
		}
	}
	for _, name := range []string{strings.Repeat("a", 64), "c", "c1x", "0", "a.b-c"} {
		if _, err := m.set(endName(name), endAll, true); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := len(m.table().Directions); n != 6 { // the default and the five
		t.Fatalf("%d directions", n)
	}
	d := Direction{From: endAll, To: endAll, On: true}
	if _, err := m.s.SetDirection(context.Background(), operator(t), "no-hub", other.ID, d); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "names no hub") {
		t.Fatalf("a team without a hub: %v", err)
	}
	if _, err := m.s.SetDirection(context.Background(), operator(t), "no-team", "nowhere", d); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown team: %v", err)
	}
	m.join("twin-a", RoleWorker)
	if _, err := m.s.db.Exec(`UPDATE agents SET label = 'w1' WHERE id = ?`, m.agent["twin-a"]); err != nil {
		t.Fatal(err)
	}
	if _, err := m.set(endMember("w1"), endAll, true); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "2 members") {
		t.Fatalf("a label of two members: %v", err)
	}
}

// Only the operator reads and changes the table, and only aicrewd's own
// caller records names and works the rights.
func TestDirectionsCallers(t *testing.T) {
	ctx := context.Background()
	m := newMailTeam(t)
	agent, err := AgentCaller(m.agent["w1"])
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []Caller{{}, agent, ReconcilerCaller()} {
		_, setErr := m.s.SetDirection(ctx, c, "k", m.id, Direction{From: endAll, To: endAll, On: true})
		_, getErr := m.s.GetTeamDirections(ctx, c, m.id)
		if !errors.Is(setErr, ErrForbidden) || !errors.Is(getErr, ErrForbidden) {
			t.Fatalf("%s: %v, %v", c, setErr, getErr)
		}
	}
	for _, c := range []Caller{{}, agent, operator(t)} {
		_, nameErr := m.s.RecordTeamName(ctx, c, m.id, m.agent["w1"], "x")
		_, teamsErr := m.s.RightTeams(ctx, c)
		_, _, nextErr := m.s.NextRight(ctx, c, m.id, time.Now())
		for _, err := range []error{nameErr, teamsErr, nextErr, m.s.RightDone(ctx, c, RightCall{}), m.s.RightRefused(ctx, c, RightCall{}, "x"),
			m.s.HoldRights(ctx, c, "main", time.Now())} {
			if !errors.Is(err, ErrForbidden) {
				t.Fatalf("%s: %v", c, err)
			}
		}
	}
}

// The row of a right is there before the call that gives it, so a call
// whose answer was lost, or a stop in the middle of one, is withdrawn when
// the direction goes off, and given again when it stays on.
func TestARightIsRecordedBeforeItsCall(t *testing.T) {
	m := newMailTeam(t)
	c, _ := m.next() // the call's answer is lost
	if r, ok := m.table().Rights[c.RightKey]; !ok || r.Given {
		t.Fatalf("the row before the answer: %+v, %v", r, ok)
	}
	if again, _ := m.next(); again != c {
		t.Fatalf("after a lost answer: %s, want %s", again.text(), c.text())
	}
	m.must(endCoordinator, endAll, false)
	w, ok := m.next() // the withdrawal's answer is lost too
	if !ok || w.Give || w.RightKey != c.RightKey {
		t.Fatalf("after off: %s, %v", w.text(), ok)
	}
	m.must(endCoordinator, endAll, true)
	m.want("on again after a lost withdrawal", m.drain(), "give lead.crew>w1.crew, give lead.crew>w2.crew")
}

// A right the hub had taken, whose withdrawal's answer was lost, is not
// taken for one that stands when the direction is on again.
func TestALostWithdrawalIsGivenAgain(t *testing.T) {
	m := newMailTeam(t)
	m.drain()
	m.must(endCoordinator, endAll, false)
	lost, _ := m.next()
	m.must(endCoordinator, endAll, true)
	m.want("on again", m.drain(), "give "+lost.Sender+">"+lost.ToName)
}

// A refused withdrawal waits as a refused giving does.
func TestARefusedWithdrawalWaits(t *testing.T) {
	m := newMailTeam(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	m.s.SetClock(func() time.Time { return now })
	m.drain()
	m.must(endCoordinator, endAll, false)
	c, _ := m.next()
	if err := m.s.RightRefused(context.Background(), ReconcilerCaller(), c, "profile_disabled"); err != nil {
		t.Fatal(err)
	}
	m.want("the other right", m.drain(), "withdraw lead.crew>w2.crew")
	now = now.Add(time.Minute)
	m.want("after the wait", m.drain(), c.text())
}

// Withdrawals come before givings.
func TestWithdrawalsComeFirst(t *testing.T) {
	m := newMailTeam(t)
	m.drain()
	m.must(endCoordinator, endAll, false)
	m.must(endMember("w1"), endCoordinator, true)
	m.want("the order", m.drain(), "withdraw lead.crew>w1.crew, withdraw lead.crew>w2.crew, give w1.crew>lead.crew")
}

// An ensure gives a member's rights again as the recipient and as the
// sender, and nobody else's.
func TestAnEnsureGivesAgain(t *testing.T) {
	m := newMailTeam(t)
	m.must(endMember("w1"), endCoordinator, true)
	m.drain()
	if old := m.name("w1", "w1.crew"); old != "" {
		t.Fatalf("an unchanged name reported the old one %q", old)
	}
	m.want("w1 ensured again", m.drain(), "give w1.crew>lead.crew, give lead.crew>w1.crew")
	m.want("a quiet pass", m.drain(), "")
}

// A member whose name changed: rights the old name was the sender of are
// withdrawn; for rights to it no withdrawal is ever sent, since the call
// would act on the new name.
func TestAChangedName(t *testing.T) {
	m := newMailTeam(t)
	m.must(endMember("w1"), endCoordinator, true)
	m.drain()
	if old := m.name("w1", "w1-2.crew"); old != "w1.crew" {
		t.Fatalf("old = %q", old)
	}
	m.want("after the change", m.drain(), "withdraw w1.crew>lead.crew, give w1-2.crew>lead.crew, give lead.crew>w1-2.crew")
}

// A member without a name takes no part and is told apart; a removed one's
// rights go in both roles, its direction stays and applies again.
func TestMembersComeAndGo(t *testing.T) {
	ctx := context.Background()
	m := newMailTeam(t)
	m.join("w3", RoleWorker)
	m.must(endMember("w3"), endCoordinator, true)
	m.want("w3 without a name", m.drain(), "give lead.crew>w1.crew, give lead.crew>w2.crew")
	d := m.table()
	if _, unnamed := d.Covers(d.Directions[0]); len(unnamed) != 1 || unnamed[0].Label != "w3" {
		t.Fatalf("unnamed = %+v", unnamed)
	}
	m.name("w3", "w3.crew")
	m.want("w3 named", m.drain(), "give w3.crew>lead.crew, give lead.crew>w3.crew")

	ms, err := getMembership(ctx, m.s.db, m.id, m.agent["w3"])
	if err != nil {
		t.Fatal(err)
	}
	if err := m.s.RemoveMember(ctx, operator(t), "remove", m.id, ms.AgentID, ms.Revision, ""); err != nil {
		t.Fatal(err)
	}
	m.want("w3 removed", m.drain(), "withdraw w3.crew>lead.crew, withdraw lead.crew>w3.crew")
	if _, err := m.set(endMember("w3"), endAll, true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("on for a removed member: %v", err)
	}
	if _, err := m.s.AddMember(ctx, operator(t), "again", m.id, m.agent["w3"], RoleWorker); err != nil {
		t.Fatal(err)
	}
	m.want("w3 back", m.drain(), "give w3.crew>lead.crew, give lead.crew>w3.crew")
	if ms, err = getMembership(ctx, m.s.db, m.id, m.agent["w3"]); err != nil {
		t.Fatal(err)
	}
	if err := m.s.RemoveMember(ctx, operator(t), "remove-2", m.id, ms.AgentID, ms.Revision, ""); err != nil {
		t.Fatal(err)
	}
	m.must(endMember("w3"), endCoordinator, false) // off reaches a removed member by its label
	if slices.ContainsFunc(m.table().Directions, func(d Direction) bool { return d.On && d.From.Kind == EndMember }) {
		t.Fatal("the removed member's direction stayed on")
	}
}

// The off of a direction that was never on asks for nothing, and the on
// after it is the first one, for every kind of end.
func TestOffFirst(t *testing.T) {
	m := newMailTeam(t)
	m.drain()
	for _, c := range []struct {
		from, to DirectionEnd
		give     string
	}{
		{endMember("w1"), endCoordinator, "give w1.crew>lead.crew"},
		{endCoordinator, endMember("w1"), ""}, // the default asks for it already
		{endName("owner"), endMember("w1"), "give owner>w1.crew"},
		{endAll, endCoordinator, "give w2.crew>lead.crew"},
	} {
		what := fmt.Sprintf("%v -> %v", c.from, c.to)
		m.must(c.from, c.to, false)
		m.want(what+" off first", m.drain(), "")
		m.must(c.from, c.to, true)
		m.want(what+" on", m.drain(), c.give)
	}
}

// A repeat, and the off of what is not on, change nothing and end no wait.
func TestARepeatEndsNoWait(t *testing.T) {
	ctx := context.Background()
	m := newMailTeam(t)
	c, _ := m.next()
	if err := m.s.RightRefused(ctx, ReconcilerCaller(), c, "name_inactive"); err != nil {
		t.Fatal(err)
	}
	m.want("the other right", m.drain(), "give lead.crew>w2.crew")
	for i, r := range []struct {
		d       Direction
		changed bool
		due     string
	}{
		{Direction{From: endCoordinator, To: endAll, On: true}, false, ""},
		{Direction{From: endMember("w1"), To: endCoordinator}, false, ""},
		{Direction{From: endMember("w1"), To: endCoordinator}, false, ""},
		{Direction{From: endMember("w1"), To: endCoordinator, On: true}, true, "give w1.crew>lead.crew, " + c.text()},
	} {
		got, err := m.s.SetDirection(ctx, operator(t), fmt.Sprintf("repeat-%d", i), m.id, r.d)
		if err != nil || got.Changed != r.changed {
			t.Fatalf("%d: %+v, %v", i, got, err)
		}
		m.want(fmt.Sprintf("after request %d", i), m.drain(), r.due)
	}
}

// The hub's own time stays the later one, for each hub apart, no call is due
// before it, and a change of a direction leaves it.
func TestHoldRights(t *testing.T) {
	ctx := context.Background()
	m := newMailTeam(t)
	at := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		hub   string
		until time.Time
		want  time.Time
	}{
		{"other", at.Add(time.Hour), time.Time{}},
		{"main", at, at},
		{"main", at.Add(time.Minute), at.Add(time.Minute)},
		{"main", at, at.Add(time.Minute)},
	} {
		if err := m.s.HoldRights(ctx, ReconcilerCaller(), c.hub, c.until); err != nil {
			t.Fatal(err)
		}
		m.must(endMember("w1"), endCoordinator, !c.want.IsZero())
		if got := m.table().NotBefore; !got.Equal(c.want) {
			t.Fatalf("after %+v: %v", c, got)
		}
		if !c.want.IsZero() {
			_, early, err := m.s.NextRight(ctx, ReconcilerCaller(), m.id, c.want.Add(-time.Nanosecond))
			_, due, err2 := m.s.NextRight(ctx, ReconcilerCaller(), m.id, c.want)
			if early || !due || err != nil || err2 != nil {
				t.Fatalf("after %+v: due before the time %v, at it %v (%v, %v)", c, early, due, err, err2)
			}
		}
	}
}

// An outside name that a member receives later keeps its direction: a
// repeat is accepted, and off ends it for good.
func TestAnOutsideNameThatBecomesAMembers(t *testing.T) {
	m := newMailTeam(t)
	m.must(endName("w9.crew"), endAll, true)
	m.drain()
	m.join("w9", RoleWorker)
	m.name("w9", "w9.crew")
	m.want("w9 joined", m.drain(), "give w9.crew>lead.crew, give w9.crew>w1.crew, give w9.crew>w2.crew, give lead.crew>w9.crew")
	m.must(endName("w9.crew"), endAll, true)
	if _, err := m.set(endName("w9.crew"), endCoordinator, true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a new direction of a member's name: %v", err)
	}
	m.must(endName("w9.crew"), endAll, false)
	m.want("off", m.drain(), "withdraw w9.crew>lead.crew, withdraw w9.crew>w1.crew, withdraw w9.crew>w2.crew")
	m.must(endName("w9.crew"), endAll, false)
	if _, err := m.set(endName("w9.crew"), endAll, true); !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "w9.crew") {
		t.Fatalf("on again for a member's name: %v", err)
	}
	m.want("nothing came back", m.drain(), "")
}

// A refused call waits longer after each refusal, holds up no other right,
// and is due at once after a change of a direction or an ensure.
func TestARefusedRightWaits(t *testing.T) {
	ctx := context.Background()
	m := newMailTeam(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	m.s.SetClock(func() time.Time { return now })
	c, _ := m.next()
	for i, wait := range []time.Duration{1, 2, 4, 8, 16, 30, 30} {
		if err := m.s.RightRefused(ctx, ReconcilerCaller(), c, "name_inactive"); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			m.want("the other right", m.drain(), "give lead.crew>w2.crew")
		}
		now = now.Add(wait*time.Minute - time.Second)
		if early, ok := m.next(); ok {
			t.Fatalf("refusal %d: %s is due before %v", i+1, early.text(), wait*time.Minute)
		}
		now = now.Add(time.Second)
		if got, ok := m.next(); !ok || got != c {
			t.Fatalf("refusal %d: not due after %v", i+1, wait*time.Minute)
		}
	}
	if r := m.table().Rights[c.RightKey]; r.Refusal != "name_inactive" || r.Given {
		t.Fatalf("right = %+v", r)
	}
	for name, change := range map[string]func(){
		"a change": func() { // it asks for nothing new: the default covers it
			m.must(endCoordinator, endMember("w1"), true)
		},
		"an ensure": func() { m.name("w1", "w1.crew") },
	} {
		if err := m.s.RightRefused(ctx, ReconcilerCaller(), c, "name_inactive"); err != nil {
			t.Fatal(err)
		}
		change()
		if got, ok := m.next(); !ok || got != c {
			t.Fatalf("not due after %s", name)
		}
	}
	m.want("taken", m.drain(), "give lead.crew>w1.crew")
	if r := m.table().Rights[c.RightKey]; r.Refusal != "" || !r.Given || r.tries != 0 {
		t.Fatalf("after the hub took it: %+v", r)
	}
}

// Schema v45 adds the directions: a store of v44 opens with its teams and
// members, the default direction on and nothing given.
func TestMigrationV45AddsTheDirections(t *testing.T) {
	ctx := context.Background()
	s, path := populatedStore(t)
	var teams, members int
	count := func(s *Store) (teams, members int) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM teams), (SELECT COUNT(*) FROM memberships)`).Scan(&teams, &members); err != nil {
			t.Fatal(err)
		}
		return
	}
	teams, members = count(s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	raw := rawDB(t, path)
	dropDirections(t, raw)
	if _, err := raw.Exec(`UPDATE schema_version SET version = 44`); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open the v44 store: %v", err)
	}
	defer s2.Close()
	if a, b := count(s2); a != teams || b != members || teams == 0 || members == 0 {
		t.Fatalf("after v45: %d teams (were %d), %d members (were %d)", a, teams, b, members)
	}
	var id string
	if err := s2.db.QueryRow(`SELECT id FROM teams LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	d, err := s2.GetTeamDirections(ctx, operator(t), id)
	if err != nil || len(d.Directions) != 1 || !d.Directions[0].On || !d.Directions[0].Default() || len(d.Rights) != 0 || len(d.Members) == 0 {
		t.Fatalf("after v45: %+v, %v", d, err)
	}
}
