//go:build realaimem

package realaimem

// TestInternalReview (aicrew task 01a2607b-34e1) runs the internal review
// against the pinned aimem's hub and this tree's aicrewd: the role lines
// of docs/BRING-UP.md as written, records written by the author and by a
// role holder in their team conversations, and the team state's count at
// the attempt's pull request's head.

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// reviewState is the part of the team state this test reads.
type reviewState struct {
	InternalReview struct {
		State   string `json:"state"`
		Reason  string `json:"reason"`
		Holders []struct {
			UserID string `json:"user_id"`
			Role   string `json:"role"`
			Source string `json:"source"`
		} `json:"holders"`
	} `json:"internal_review"`
	Members []struct {
		Label       string `json:"label"`
		OpenAttempt *struct {
			ID             string `json:"id"`
			InternalReview *struct {
				PullURL       string         `json:"pull_url"`
				Head          string         `json:"head"`
				HeadSource    string         `json:"head_source"`
				State         string         `json:"state"`
				Reason        string         `json:"reason"`
				ReadyReviewer []string       `json:"ready_reviewer"`
				Blocking      []string       `json:"blocking"`
				Records       map[string]int `json:"records"`
			} `json:"internal_review"`
		} `json:"open_attempt"`
	} `json:"members"`
}

func TestInternalReview(t *testing.T) {
	h := newHarness(t)
	h.bootstrap(memberSpec{"coord", "coordinator"}, memberSpec{"worker", "worker"}, memberSpec{"indep", "independent"})
	sc := h.report.scenario(t, "R1")
	coord, worker, indep := h.members["coord"], h.members["worker"], h.members["indep"]
	host := h.hostEnv()

	state := func() reviewState {
		raw := h.must(h.opEnv, nil, filepath.Join(h.bin, "aicrew"), "team", "state", "--team-name", "e2e")
		var st reviewState
		if err := json.Unmarshal([]byte(raw), &st); err != nil {
			sc.require("aicrew team state prints the team state", false, raw)
		}
		return st
	}
	st := state()
	sc.check("before any role, the team has no holder", st.InternalReview.State == "no_holder", st.InternalReview)

	// docs/BRING-UP.md, "The team's reviewer and architect roles": the two
	// lines as written, with the values filled in.
	r := h.run(host, nil, h.identity("team", "role-set", "--peer", serviceID, "--team-name", "e2e", "--user-id", indep.userID,
		"--roles", "reviewer")...)
	sc.require("the hub's admin assigns the reviewer role", r.code == 0, r.stdout, r.stderr)
	r = h.run(host, nil, h.aimem(), "access", "grant", "add", "--project", projectID, "--user-id", indep.userID, "--read")
	sc.require("the hub's admin grants the holder a read on the project", r.code == 0, r.stdout, r.stderr)
	st = state()
	holders := st.InternalReview.Holders
	sc.check("the team state lists the holder", st.InternalReview.State == "holders" && len(holders) == 1 &&
		holders[0].UserID == indep.userID && holders[0].Role == "reviewer" && holders[0].Source == "assigned", st.InternalReview)

	// An attempt of the worker, running, with a pull request at a head.
	task := h.createTask(sc, "R1 internal review")
	offer := h.committed(sc, coord, "offer", "", "", h.offerBody(task, worker, time.Now().Add(time.Hour)))
	var found inboxMessage
	var ids []string
	for _, m := range h.inbox(sc, worker) {
		ids = append(ids, m.ID)
		if m.AttemptID == offer.AttemptID && m.Offer != nil {
			found = m
		}
	}
	sc.require("the worker's inbox names the offer", found.Offer != nil, ids)
	h.ackInbox(sc, worker, ids)
	digest := h.processDigest(found.Offer.Process.Commit, found.Offer.Process.Manifest)
	h.committed(sc, worker, "accept", offer.AttemptID, task.ID, map[string]string{"instruction_digest": digest})
	head, older := strings.Repeat("ab", 20), strings.Repeat("cd", 20)
	pr := "https://forge.example.test/e2e/pilot/pulls/1"
	// The launcher's pull observation is the one head aicrewd records; the
	// harness's forge serves no pull requests, so the row is written as
	// ObservePullWithToken writes it.
	h.recordPull(sc, offer.AttemptID, pr, head)

	attemptReview := func() reviewStateAttempt {
		for _, m := range state().Members {
			if m.OpenAttempt != nil && m.OpenAttempt.ID == offer.AttemptID && m.OpenAttempt.InternalReview != nil {
				return reviewStateAttempt(*m.OpenAttempt.InternalReview)
			}
		}
		return reviewStateAttempt{}
	}
	a := attemptReview()
	sc.check("the attempt's review names the head it compared and where it came from", a.PullURL == pr && a.Head == head &&
		a.HeadSource == "pull_observation", a)
	sc.check("no record yet: none", a.State == "none", a)

	add := func(mem *member, verdict, at string, extra ...string) result {
		env := append(append([]string(nil), mem.env...), "AIMEM_TEAM_SESSION="+h.sessionFile(mem))
		args := append([]string{h.aimem(), "task", "review", "add", "--task", task.ID, "--pr", pr, "--head", at,
			"--verdict", verdict, "--level", "high", "--body-file", h.reviewBody()}, extra...)
		return h.run(env, nil, args...)
	}
	r = add(worker, "READY_FOR_HUMAN_MERGE", head, "--attempt", offer.AttemptID)
	sc.require("the author records its own review", r.code == 0, r.stdout, r.stderr)
	a = attemptReview()
	sc.check("the READY of the author, who holds no role, does not count", a.State == "none" && a.Records["no_role"] == 1, a)

	r = add(indep, "READY_FOR_HUMAN_MERGE", older)
	sc.require("the holder records a review of an older head", r.code == 0, r.stdout, r.stderr)
	a = attemptReview()
	sc.check("a READY at an older head does not count", a.State == "none" && a.Records["other_head"] == 1, a)

	r = add(indep, "READY_FOR_HUMAN_MERGE", head, "--attempt", offer.AttemptID)
	sc.require("the holder records a review of the head", r.code == 0, r.stdout, r.stderr)
	a = attemptReview()
	sc.check("the holder's READY at the head counts", a.State == "ready" && len(a.ReadyReviewer) == 1 &&
		a.ReadyReviewer[0] == indep.userID && a.Records["counted"] == 1, a)

	r = add(indep, "RETURN_TO_IMPLEMENTATION", head)
	sc.require("the holder records a later return", r.code == 0, r.stdout, r.stderr)
	a = attemptReview()
	sc.check("the holder's later RETURN supersedes its READY", a.State == "blocked" && a.Records["superseded"] == 1 &&
		len(a.Blocking) == 1, a)

	r = h.run(host, nil, h.identity("team", "role-clear", "--peer", serviceID, "--team-name", "e2e", "--user-id", indep.userID)...)
	sc.require("the hub's admin clears the role", r.code == 0, r.stdout, r.stderr)
	a = attemptReview()
	sc.check("without the role, no record counts", a.State == "none" && a.Records["no_role"] >= 2, a)
	sc.finish()
}

type reviewStateAttempt struct {
	PullURL       string         `json:"pull_url"`
	Head          string         `json:"head"`
	HeadSource    string         `json:"head_source"`
	State         string         `json:"state"`
	Reason        string         `json:"reason"`
	ReadyReviewer []string       `json:"ready_reviewer"`
	Blocking      []string       `json:"blocking"`
	Records       map[string]int `json:"records"`
}

// recordPull writes the attempt's pull request into aicrewd's store.
func (h *harness) recordPull(sc *scenario, attemptID, url, head string) {
	sc.t.Helper()
	db, err := sql.Open("sqlite", "file:"+h.storePath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		sc.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO attempt_pulls (attempt_id, number, url, state, head_commit, labels, checks, comments, observed_at)
		VALUES (?, 1, ?, 'open', ?, '[]', 'pending', 0, ?)`, attemptID, url, head, time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z07:00")); err != nil {
		sc.t.Fatalf("record the pull request: %v", err)
	}
}

// reviewBody is a review's body file.
func (h *harness) reviewBody() string {
	p := filepath.Join(h.root, "internal-review.md")
	if err := os.WriteFile(p, []byte("Internal review at the head.\n"), 0o600); err != nil {
		h.t.Fatal(err)
	}
	return p
}
