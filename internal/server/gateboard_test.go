package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/gatecheck"
	"github.com/BlackVS/aicrew/internal/hubteams"
	"github.com/BlackVS/aicrew/internal/verifier"
)

// fakeGateReads is the hub client's G7 and G10 reads (aicrew task
// 01a27602-e8f8).
type fakeGateReads struct {
	hubReviews
	team    hubteams.Team
	teamErr error
	tasks   bool
	size    hubteams.TaskSize
	sizeErr error
	canRead bool
	asked   []string
}

func (f *fakeGateReads) CanRead() bool { return f.canRead }

func (f *fakeGateReads) ReadTeam(_ context.Context, teamID string) (hubteams.Team, error) {
	f.asked = append(f.asked, "team "+teamID)
	return f.team, f.teamErr
}

func (f *fakeGateReads) CanReadTasks() bool { return f.tasks }

func (f *fakeGateReads) ReadTaskSize(_ context.Context, project, taskID string) (hubteams.TaskSize, error) {
	f.asked = append(f.asked, "task "+project+"/"+taskID)
	return f.size, f.sizeErr
}

// gateTeam is team-1's read with project proj, its review gates record
// gates (no key when empty) and a repository when repo, as the client
// returns it: the decoded team and the answer's bytes, which G7 reads.
func gateTeam(gates string, repo bool) hubteams.Team {
	p := hubteams.Project{Project: "proj"}
	entry := `{"project":"proj","process":null`
	if repo {
		p.Repository = &hubteams.Repository{Kind: "github", URL: "https://github.com/o/r"}
		entry += `,"repository":{"kind":"github","url":"https://github.com/o/r","access":"write"}`
	} else {
		entry += `,"repository":null`
	}
	if gates != "" {
		entry += `,"review_gates":` + gates
	}
	entry += `}`
	return hubteams.Team{TeamID: "team-1", Enabled: true, Projects: []hubteams.Project{p},
		Answer: json.RawMessage(`{"team_id":"team-1","team_name":"crew","enabled":true,"projects":[` + entry + `]}`)}
}

// G7's input: team.read's review gates record of the attempt's project.
func TestHubBoardReviewGates(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		f    fakeGateReads
		want gatecheck.ReviewGates
		err  string
	}{
		"required": {f: fakeGateReads{canRead: true, team: gateTeam(`{"status":"set","external_review":"required","external_reviewer":"hands-bot"}`, true)},
			want: gatecheck.ReviewGates{Status: "set", ExternalReview: "required", Reviewer: "hands-bot", Repository: true}},
		"none": {f: fakeGateReads{canRead: true, team: gateTeam(`{"status":"set","external_review":"none","external_reviewer":null}`, false)},
			want: gatecheck.ReviewGates{Status: "set", ExternalReview: "none"}},
		"not set": {f: fakeGateReads{canRead: true, team: gateTeam(`{"status":"not_set","external_review":null,"external_reviewer":null}`, true)},
			want: gatecheck.ReviewGates{Status: "not_set", Repository: true}},
		"record absent":     {f: fakeGateReads{canRead: true, team: gateTeam(``, true)}, want: gatecheck.ReviewGates{Repository: true}},
		"record malformed":  {f: fakeGateReads{canRead: true, team: gateTeam(`{"status":3}`, true)}, want: gatecheck.ReviewGates{Repository: true}},
		"record not object": {f: fakeGateReads{canRead: true, team: gateTeam(`"set"`, true)}, want: gatecheck.ReviewGates{Repository: true}},
		"external_reviewer key absent": {f: fakeGateReads{canRead: true, team: gateTeam(`{"status":"set","external_review":"none"}`, true)},
			want: gatecheck.ReviewGates{Repository: true}},
		"external_review key absent": {f: fakeGateReads{canRead: true, team: gateTeam(`{"status":"set","external_reviewer":null}`, true)},
			want: gatecheck.ReviewGates{Repository: true}},
		"status key absent": {f: fakeGateReads{canRead: true, team: gateTeam(`{"external_review":"none","external_reviewer":null}`, true)},
			want: gatecheck.ReviewGates{Repository: true}},
		"status null": {f: fakeGateReads{canRead: true, team: gateTeam(`{"status":null,"external_review":"none","external_reviewer":null}`, true)},
			want: gatecheck.ReviewGates{Repository: true}},
		"status in another case": {f: fakeGateReads{canRead: true, team: gateTeam(`{"STATUS":"set","external_review":"none","external_reviewer":null}`, true)},
			want: gatecheck.ReviewGates{Repository: true}},
		"status in a long s": {f: fakeGateReads{canRead: true, team: gateTeam(`{"\u017ftatus":"set","external_review":"none","external_reviewer":null}`, true)},
			want: gatecheck.ReviewGates{Repository: true}},
		"another case beside the exact key": {f: fakeGateReads{canRead: true, team: gateTeam(`{"STATUS":"not_set","status":"set","external_review":"none","external_reviewer":null}`, true)},
			want: gatecheck.ReviewGates{Status: "set", ExternalReview: "none", Repository: true}},
		"status twice": {f: fakeGateReads{canRead: true, team: gateTeam(`{"status":"not_set","status":"set","external_review":"none","external_reviewer":null}`, true)},
			want: gatecheck.ReviewGates{Repository: true}},
		"reviewer twice, escaped": {f: fakeGateReads{canRead: true, team: gateTeam(`{"status":"set","external_review":"required","external_reviewer":"a","external_\u0072eviewer":"b"}`, true)},
			want: gatecheck.ReviewGates{Repository: true}},
		"external_review not a string": {f: fakeGateReads{canRead: true, team: gateTeam(`{"status":"set","external_review":1,"external_reviewer":null}`, true)},
			want: gatecheck.ReviewGates{Repository: true}},
		"project absent": {f: fakeGateReads{canRead: true, team: hubteams.Team{TeamID: "team-1", Enabled: true,
			Answer: json.RawMessage(`{"team_id":"team-1","team_name":"crew","enabled":true,"projects":[]}`)}},
			err: "the team has no grant on project proj"},
		"refused": {f: fakeGateReads{canRead: true, teamErr: &hubteams.Error{Code: "peer_forbidden"}}, err: "peer_forbidden"},
		"team.read not on the list": {f: fakeGateReads{canRead: true, teamErr: notOnList("team.read")},
			err: "peer_forbidden: team.read is not on the list of the credential in peer_token_file"},
		"no team.read": {f: fakeGateReads{}, err: gatecheck.ErrNoPeerRead.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			f := c.f
			b := hubBoard{rc: &f, g: &f}
			got, err := b.ReviewGates(ctx, "team-1", "proj")
			if c.err != "" {
				if err == nil || err.Error() != c.err {
					t.Fatalf("got %v, want %q", err, c.err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %+v %v, want %+v", got, err, c.want)
			}
		})
	}
	// A client without the gate reads reads nothing.
	if _, err := (hubBoard{rc: &fakeGateReads{canRead: true}}).ReviewGates(ctx, "team-1", "proj"); !errors.Is(err, gatecheck.ErrNoPeerRead) {
		t.Fatalf("no gate reads: %v", err)
	}
}

// G10's input: task.read's size as sent, or why it cannot be read.
func TestHubBoardTaskSize(t *testing.T) {
	ctx := context.Background()
	f := &fakeGateReads{tasks: true, size: hubteams.TaskSize{Size: json.RawMessage(`"M"`)}}
	b := hubBoard{rc: f, g: f}
	if got, err := b.TaskSize(ctx, "proj", "task-1"); err != nil || string(got) != `"M"` ||
		!reflect.DeepEqual(f.asked, []string{"task proj/task-1"}) {
		t.Fatalf("got %q %v %v", got, err, f.asked)
	}
	f.size = hubteams.TaskSize{}
	if got, err := b.TaskSize(ctx, "proj", "task-1"); err != nil || got != nil {
		t.Fatalf("absent: %q %v", got, err)
	}
	f.sizeErr = &hubteams.Error{Code: "task_not_found"}
	if _, err := b.TaskSize(ctx, "proj", "task-1"); err == nil || err.Error() != "task_not_found" {
		t.Fatalf("refused: %v", err)
	}
	// G10's text names the operation and the key, whole within the bound
	// the gate check shows (return 1 of pull request 348).
	f.sizeErr = notOnList("task.read")
	want := "peer_forbidden: task.read is not on the list of the credential in peer_token_file"
	if _, err := b.TaskSize(ctx, "proj", "task-1"); err == nil || err.Error() != want || strings.Contains(forge.Shown(want), "(cut)") {
		t.Fatalf("not on the list: %v", err)
	}
	six := &fakeGateReads{}
	if _, err := (hubBoard{rc: six, g: six}).TaskSize(ctx, "proj", "task-1"); !errors.Is(err, gatecheck.ErrNoTaskRead) || len(six.asked) != 0 {
		t.Fatalf("a six-file binding: %v %v", err, six.asked)
	}
	if _, err := (hubBoard{rc: six}).TaskSize(ctx, "proj", "task-1"); !errors.Is(err, gatecheck.ErrNoPeerRead) {
		t.Fatalf("no gate reads: %v", err)
	}
}

// notOnList is the client's refusal of an operation that is not on the list
// of the one-file credential.
func notOnList(op string) *hubteams.Error {
	return &hubteams.Error{Code: "peer_forbidden", Reason: op + " is not on the list of the credential in peer_token_file", PeerList: true}
}

// A redemption the hub refuses because identity.redeem is not on the
// credential's list: the member is refused as before, and the operator's
// log names the operation and the key, on the session entry and on an
// invitation's completion (return 1 of pull request 348).
func TestRedemptionNotOnTheListIsLogged(t *testing.T) {
	const line = "identity.redeem is not on the list of the credential in peer_token_file"
	refusal := &verifier.Error{Code: "peer_forbidden", Reason: line, PeerList: true}
	e := setupAPI(t)
	form := e.entryForm(t)
	e.v.mu.Lock()
	e.v.refusal = refusal
	e.v.mu.Unlock()
	refused(t, e.exchange(t, "enter-nolist", form), http.StatusServiceUnavailable, "aimem_unconfigured")
	if logs := e.logs.String(); !strings.Contains(logs, "redemption refused by the hub") || !strings.Contains(logs, line) {
		t.Fatalf("session entry: the log does not name the operation:\n%s", logs)
	}
	r := setupRedeem(t, true)
	_, code := r.join(t, "inv-nolist")
	ch := r.begin(t, "b-nolist", code)
	r.v.mu.Lock()
	r.v.refusal = refusal
	r.v.mu.Unlock()
	got := r.complete(t, "c-nolist", code, ch.body["challenge_id"].(string), r.v.receipt(1))
	if got.status == http.StatusOK {
		t.Fatalf("completed: %s", got.raw)
	}
	if logs := r.logs.String(); !strings.Contains(logs, "redemption refused by the hub") || !strings.Contains(logs, line) {
		t.Fatalf("invitation: the log does not name the operation:\n%s", logs)
	}
}

// The warnings of a team read, a grants refresh and a board read name the
// operation and the key when the credential's list lacks it.
func TestHubReadWarningsNameTheOperation(t *testing.T) {
	var logs bytes.Buffer
	s := &Server{log: slog.New(slog.NewTextHandler(&logs, nil)), boardPaused: map[string]time.Time{}}
	s.boardRefused(context.Background(), "main", "hub-a", notOnList("board.read"))
	if !strings.Contains(logs.String(), `reason="board.read is not on the list of the credential in peer_token_file"`) {
		t.Fatalf("board read:\n%s", logs.String())
	}
}
