package forge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// boundForge is a GitHub that keeps check runs and commit statuses of one
// repository, as the bound check writes and reads them.
type boundForge struct {
	mu       sync.Mutex
	runs     []map[string]any
	statuses map[string][]string // head -> states of hub-gate, oldest first
	writes   []string
}

func newBoundForge(t *testing.T) (*boundForge, *Client, string) {
	f := &boundForge{statuses: map[string][]string{}}
	srv := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, &Client{HTTP: srv.Client()}, strings.TrimPrefix(srv.URL, "https://")
}

func (f *boundForge) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, ghRoot)
	var in map[string]any
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &in)
	}
	if r.Method != http.MethodGet {
		f.writes = append(f.writes, r.Method+" "+p)
	}
	switch {
	case r.Method == http.MethodPost && p == "/check-runs":
		in["id"] = float64(len(f.runs) + 1)
		in["app"] = map[string]any{"id": 999}
		f.runs = append(f.runs, in)
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{}`))
	case r.Method == http.MethodPatch && strings.HasPrefix(p, "/check-runs/"):
		var id int
		fmt.Sscanf(strings.TrimPrefix(p, "/check-runs/"), "%d", &id)
		f.runs[id-1]["conclusion"] = in["conclusion"]
		w.Write([]byte(`{}`))
	case r.Method == http.MethodGet && strings.HasSuffix(p, "/check-runs"):
		head := strings.TrimSuffix(strings.TrimPrefix(p, "/commits/"), "/check-runs")
		at := []map[string]any{}
		for _, run := range f.runs {
			if run["head_sha"] == head {
				at = append(at, run)
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"total_count": len(at), "check_runs": at})
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/statuses/"):
		head := strings.TrimPrefix(p, "/statuses/")
		if in["context"] == "hub-gate" {
			f.statuses[head] = append(f.statuses[head], in["state"].(string))
		}
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{}`))
	case r.Method == http.MethodGet && strings.HasSuffix(p, "/status"):
		head := strings.TrimSuffix(strings.TrimPrefix(p, "/commits/"), "/status")
		sts := []map[string]string{}
		if s := f.statuses[head]; len(s) > 0 {
			sts = append(sts, map[string]string{"context": "hub-gate", "state": s[len(s)-1]})
		}
		json.NewEncoder(w).Encode(map[string]any{"sha": head, "total_count": len(sts), "statuses": sts})
	default:
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"message":"Not Found"}`))
	}
}

// Both forms: set makes the head green, withdraw makes it not green, and
// neither touches another head. A run another application made of the same
// name is not the hub's, so it neither counts nor is withdrawn.
func TestBoundCheck(t *testing.T) {
	head, other := strings.Repeat("a", 40), strings.Repeat("b", 40)
	ctx := context.Background()
	for name, form := range map[string]func(*Client) BoundCheck{
		"check run": func(c *Client) BoundCheck { return checkRunBound{c: c, name: "hub-gate", app: 999} },
		"status":    func(c *Client) BoundCheck { return statusBound{c: c, name: "hub-gate"} },
	} {
		t.Run(name, func(t *testing.T) {
			f, c, host := newBoundForge(t)
			b := form(c)
			green := func(h string) bool {
				t.Helper()
				g, err := b.Green(ctx, host, "tok", "team/app", h)
				if err != nil {
					t.Fatal(err)
				}
				return g
			}
			if green(head) {
				t.Fatal("green before it was set")
			}
			if err := b.Set(ctx, host, "tok", "team/app", head); err != nil {
				t.Fatal(err)
			}
			if !green(head) || green(other) {
				t.Fatalf("after set: %v %v", green(head), green(other))
			}
			// A second set (a retry after a restart) and then one withdrawal:
			// nothing stays green.
			if err := b.Set(ctx, host, "tok", "team/app", head); err != nil {
				t.Fatal(err)
			}
			if err := b.Withdraw(ctx, host, "tok", "team/app", head); err != nil {
				t.Fatal(err)
			}
			if green(head) {
				t.Fatalf("green after the withdrawal: %v", f.writes)
			}
			if err := b.Set(ctx, host, "tok", "team/app", "abc"); err == nil {
				t.Fatal("set at a head that is not a full SHA")
			}
		})
	}
	f, c, host := newBoundForge(t)
	f.runs = append(f.runs, map[string]any{"id": float64(1), "name": "hub-gate", "head_sha": head, "status": "completed",
		"conclusion": "success", "app": map[string]any{"id": 5}})
	b := checkRunBound{c: c, name: "hub-gate", app: 999}
	if g, err := b.Green(ctx, host, "tok", "team/app", head); err != nil || g {
		t.Fatalf("another application's run counted: %v %v", g, err)
	}
	if err := b.Withdraw(ctx, host, "tok", "team/app", head); err != nil || len(f.writes) != 0 {
		t.Fatalf("another application's run was withdrawn: %v %v", f.writes, err)
	}
	if _, ok := BoundCheckOf(c, "hub-gate", 999).(checkRunBound); !ok {
		t.Fatal("the chosen form is not the check run")
	}
}

// HeadInBase reads GitHub's compare status: behind and identical are in
// the base, ahead and diverged are not, anything else is an error.
func TestHeadInBase(t *testing.T) {
	head := strings.Repeat("c", 40)
	for status, want := range map[string]any{"behind": true, "identical": true, "ahead": false, "diverged": false,
		"other": "error", "": "error"} {
		body := `{"status":"` + status + `"}`
		if status == "" {
			body = `{}`
		}
		c, host := ruleForge(t, GitHub, routes{ghRoot + "/compare/main..." + head: ok(body)})
		got, err := c.HeadInBase(context.Background(), host, "tok", "team/app", "main", head)
		switch want {
		case "error":
			if err == nil {
				t.Errorf("%q: no error", status)
			}
		default:
			if err != nil || got != want {
				t.Errorf("%q: %v %v", status, got, err)
			}
		}
	}
	c, host := ruleForge(t, GitHub, routes{})
	if _, err := c.HeadInBase(context.Background(), host, "tok", "team/app", "main", "main"); err == nil {
		t.Error("a head that is not a full SHA was compared")
	}
}
