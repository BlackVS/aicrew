package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/bodykeys"
	"github.com/BlackVS/aicrew/internal/server"
	"github.com/BlackVS/aicrew/internal/store"
)

// silentCrew answers nothing and keeps every request it got, an aimem
// call included.
type silentCrew struct {
	mu   sync.Mutex
	sent []string
}

func (c *silentCrew) got(path string, body []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, path+" "+string(body))
	return &TransportError{Err: errors.New("no answer")}
}

func (c *silentCrew) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.sent
	c.sent = nil
	return out
}

func (c *silentCrew) BeginStep(_ context.Context, _, _, path string, body []byte) (Step, string, error) {
	return Step{}, "", c.got(path, body)
}

func (c *silentCrew) EndStep(context.Context, string, string) (StepEnd, error) {
	return StepEnd{}, &TransportError{Err: errors.New("no answer")}
}

func (c *silentCrew) SettleStep(context.Context, string, string, string, StepReport) (Settlement, error) {
	return Settlement{}, c.got("settle", nil)
}

func (c *silentCrew) LocalStep(_ context.Context, _, _, path string, body []byte) (json.RawMessage, error) {
	return nil, c.got(path, body)
}

func (c *silentCrew) Inbox(context.Context, string, int) (json.RawMessage, error) {
	return nil, c.got("inbox", nil)
}

func (c *silentCrew) Read(_ context.Context, _, path string) (json.RawMessage, error) {
	return nil, c.got(path, nil)
}

func (c *silentCrew) Reservation(_ context.Context, _ string, stdin []byte, args ...string) (int, []byte, error) {
	return 0, nil, c.got("aimem "+strings.Join(args, " "), stdin)
}

func (c *silentCrew) GetTask(_ context.Context, _, id string) (TaskDoc, error) {
	return TaskDoc{}, c.got("aimem get_task "+id, nil)
}

func bodyServer(t *testing.T) (*StepServer, *silentCrew) {
	t.Helper()
	home, err := os.MkdirTemp("", "ah")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	crew := &silentCrew{}
	d := &Driver{Home: home, Crew: crew, Aimem: crew, Session: &Engine{}, Now: time.Now, Sleep: sleepCtx}
	return &StepServer{home: home, driver: d, local: crew}, crew
}

// stepBodies is a well-formed body of each reservation step.
var stepBodies = map[string]string{
	"offer":    `{"task":{"hub_id":"hub-test","project_id":"p","task_id":"task-1"},"expected_revision":3,"repository":{"url":"https://git.example/a"}}`,
	"claim":    `{"task":{"hub_id":"hub-test","project_id":"p","task_id":"task-1"},"expected_revision":3,"repository":{"url":"https://git.example/a"}}`,
	"accept":   `{"instruction_digest":"d"}`,
	"withdraw": `{}`,
	"work":     `{"intent":"submit","detail":"https://git.example/a/pulls/1"}`,
	"release":  `{"target":"BLOCKED","blocker":"b"}`,
	"finalize": `{"result_seq":1}`,
}

// oddStepBodies are body with a field named twice or spelled in another way,
// at the first level and below it.
func oddStepBodies(body string) map[string]string {
	head := strings.TrimSuffix(body, "}")
	if head != "{" {
		head += ","
	}
	with := func(more string) string { return head + more + "}" }
	return map[string]string{
		"twice":                  with(`"x":1,"x":2`),
		"twice, null last":       with(`"x":1,"x":null`),
		"twice, null first":      with(`"x":null,"x":1`),
		"twice, the same value":  with(`"x":1,"x":1`),
		"twice, one escaped":     with(`"x":1,"\u0078":1`),
		"after a huge number":    with(`"x":1e999,"x":1`),
		"another case":           with(`"X":1`),
		"exact and another case": with(`"x":1,"X":1`),
		"nested, twice":          with(`"x":{"y":1,"y":2}`),
		"nested, another case":   with(`"x":{"Y":1}`),
		"deep in a list":         with(`"x":[{"y":[{"z":1,"z":1}]}]`),
	}
}

// The launcher refuses the body of every reservation step that names a field
// twice or spells one in another way, with aicrewd's code and sentence, and
// nothing is recorded or sent to aicrewd or aimem, a read included.
func TestAnOddStepBodyIsRefusedByTheLauncher(t *testing.T) {
	if len(stepBodies) != len(stepOps) {
		t.Fatalf("%d bodies for %d reservation steps", len(stepBodies), len(stepOps))
	}
	s, crew := bodyServer(t)
	refused := func(name, op, body string) {
		t.Helper()
		ans := s.Do(context.Background(), StepCall{Op: op, AttemptID: "att-1", TaskID: "task-1", Body: json.RawMessage(body)})
		if ans.OK || ans.Status != StepRefused || ans.Error == nil || ans.Error.Code != "invalid_request" ||
			ans.Error.Message != bodykeys.Message || ans.Error.Retryable || ans.Error.NextAction == "" {
			t.Errorf("%s, %s: %+v %+v", op, name, ans, ans.Error)
		}
		if sent := crew.take(); len(sent) != 0 {
			t.Errorf("%s, %s: the launcher sent %q", op, name, sent)
		}
		if p, err := s.driver.Pending(); err != nil || len(p) != 0 {
			t.Errorf("%s, %s: recorded %v %v", op, name, p, err)
		}
	}
	for op, body := range stepBodies {
		for name, odd := range oddStepBodies(body) {
			refused(name, op, odd)
		}
		// The body's own fields: each of them twice, and in another case.
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &fields); err != nil {
			t.Fatal(err)
		}
		for f, v := range fields {
			refused(f+" twice", op, strings.TrimSuffix(body, "}")+fmt.Sprintf(`,%q:%s}`, f, v))
			refused(f+" in another case", op, strings.Replace(body, `"`+f+`"`, `"`+strings.ToUpper(f)+`"`, 1))
		}
	}
	for _, op := range []string{"offer", "claim"} {
		refused("a repeat in repository", op, strings.Replace(stepBodies[op], `{"url"`, `{"url":"https://git.example/b","url"`, 1))
	}
	refused("evidence twice", "offer", strings.TrimSuffix(stepBodies["offer"], "}")+`,"dependency_evidence":[],"dependency_evidence":[]}`)
}

// A body that names each field once goes on as before, an unknown field, an
// empty object, null and no body included; so does an odd body of a local
// step and of an escalation, which aicrewd refuses itself.
func TestOtherStepBodiesGoOn(t *testing.T) {
	s, crew := bodyServer(t)
	path := func(op string) string { return attemptsPath + "/att-1/" + op + " " }
	send := func(op, body string) []string {
		s.Do(context.Background(), StepCall{Op: op, AttemptID: "att-1", TaskID: "task-1", Body: json.RawMessage(body)})
		pending, err := s.driver.Pending()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pending {
			if err := s.driver.drop(p); err != nil {
				t.Fatal(err)
			}
		}
		return crew.take()
	}
	for _, op := range []string{"accept", "withdraw", "work", "release", "finalize"} {
		for body, want := range map[string]string{stepBodies[op]: stepBodies[op], `{"unknown":1}`: `{"unknown":1}`,
			`{}`: `{}`, `null`: `null`, ``: `{}`} {
			if sent := send(op, body); len(sent) == 0 || sent[len(sent)-1] != path(op)+want {
				t.Errorf("%s %q: sent %q", op, body, sent)
			}
		}
	}
	if sent := send("claim", stepBodies["claim"]); len(sent) != 1 || sent[0] != attemptsPath+"/claim "+stepBodies["claim"] {
		t.Errorf("a claim: sent %q", sent)
	}
	if sent := send("offer", stepBodies["offer"]); len(sent) != 1 || sent[0] != "aimem get_task task-1 " {
		t.Errorf("an offer: sent %q", sent)
	}
	unknown := strings.TrimSuffix(stepBodies["claim"], "}") + `,"unknown":1}`
	if sent := send("claim", unknown); len(sent) != 1 || sent[0] != attemptsPath+"/claim "+unknown {
		t.Errorf("a claim with an unknown field: sent %q", sent)
	}
	if sent := send("offer", unknown); len(sent) != 1 || sent[0] != "aimem get_task task-1 " {
		t.Errorf("an offer with an unknown field: sent %q", sent)
	}
	for _, op := range []string{"offer", "claim"} {
		for _, body := range []string{``, `{}`, `null`, `{"unknown":1}`} {
			ans := s.Do(context.Background(), StepCall{Op: op, Body: json.RawMessage(body)})
			if ans.Status != StepRefused || ans.Error == nil || ans.Error.Message != "The body names no task." {
				t.Errorf("%s %q: %+v", op, body, ans)
			}
			if sent := crew.take(); len(sent) != 0 {
				t.Errorf("%s %q: sent %q", op, body, sent)
			}
		}
	}
	const odd = `{"x":1,"x":2}`
	for op := range localOps {
		if sent := send(op, odd); len(sent) != 1 || sent[0] != path(op)+odd {
			t.Errorf("the local step %s: sent %q", op, sent)
		}
	}
	if sent := send("escalate", odd); len(sent) != 1 || sent[0] != escalationsPath+" "+odd {
		t.Errorf("an escalation: sent %q", sent)
	}
}

// aicrewd itself takes every body the launcher passes and answers the
// launcher's refusal for every one it refuses: the same bodies are sent to
// each reservation step's route of the real handler.
func TestAicrewdRefusesTheSameStepBodies(t *testing.T) {
	s := setupSteps(t, store.RoleIndependent)
	route := func(op string) string {
		if o := stepOps[op]; o.fromBody {
			return server.AttemptsPath + o.root
		}
		return server.AttemptsPath + "/att-1/" + stepOps[op].action
	}
	keysRefused := func(op, body string) bool {
		_, _, err := s.d.Crew.BeginStep(context.Background(), newKey("odd"), s.e.token, route(op), []byte(body))
		var ref *Refusal
		if !errors.As(err, &ref) {
			t.Fatalf("%s %s: %v", op, body, err)
		}
		return ref.Code == "invalid_request" && ref.Message == bodykeys.Message
	}
	for op, body := range stepBodies {
		if keysRefused(op, body) {
			t.Errorf("%s: aicrewd refused a body the launcher passes", op)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &fields); err != nil {
			t.Fatal(err)
		}
		for f, v := range fields {
			if !keysRefused(op, strings.TrimSuffix(body, "}")+fmt.Sprintf(`,%q:%s}`, f, v)) {
				t.Errorf("%s: aicrewd took %s twice", op, f)
			}
			if !keysRefused(op, strings.Replace(body, `"`+f+`"`, `"`+strings.ToUpper(f)+`"`, 1)) {
				t.Errorf("%s: aicrewd took %s in another case", op, f)
			}
		}
	}
}
