package server

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/BlackVS/aicrew/internal/gatecheck"
	"github.com/BlackVS/aicrew/internal/hubteams"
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

func gateTeam(gates string, repo bool) hubteams.Team {
	p := hubteams.Project{Project: "proj", ReviewGates: json.RawMessage(gates)}
	if repo {
		p.Repository = &hubteams.Repository{Kind: "github", URL: "https://github.com/o/r"}
	}
	return hubteams.Team{TeamID: "team-1", Enabled: true, Projects: []hubteams.Project{p}}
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
		"project absent": {f: fakeGateReads{canRead: true, team: hubteams.Team{TeamID: "team-1", Enabled: true}},
			err: "the team has no grant on project proj"},
		"refused":      {f: fakeGateReads{canRead: true, teamErr: &hubteams.Error{Code: "peer_forbidden"}}, err: "peer_forbidden"},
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
	six := &fakeGateReads{}
	if _, err := (hubBoard{rc: six, g: six}).TaskSize(ctx, "proj", "task-1"); !errors.Is(err, gatecheck.ErrNoTaskRead) || len(six.asked) != 0 {
		t.Fatalf("a six-file binding: %v %v", err, six.asked)
	}
	if _, err := (hubBoard{rc: six}).TaskSize(ctx, "proj", "task-1"); !errors.Is(err, gatecheck.ErrNoPeerRead) {
		t.Fatalf("no gate reads: %v", err)
	}
}
