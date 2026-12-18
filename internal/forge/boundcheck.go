package forge

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// The hub's bound check on GitHub (aicrew task 01a2607b-3504): the check
// of a fixed name that the base branch's rule requires, bound to the hub's
// application. The hub sets it green at a head only for a merge it decided,
// immediately before the merge call, and withdraws it when the decision no
// longer holds. Whether GitHub takes it as a check run or as a commit
// status, and whether a member's token can set one of the same name, is
// observed with the owner's application before the first real use: the
// form is chosen in BoundCheckOf alone.

// BoundCheck sets, withdraws and reads the hub's check at a commit of the
// repository path on host, with the hub's installation token. name is the
// check's name and app the hub's application.
type BoundCheck interface {
	// Set makes the check green at head.
	Set(ctx context.Context, host, token, path, head string) error
	// Withdraw makes it fail at head, so that it lets nothing through.
	Withdraw(ctx context.Context, host, token, path, head string) error
	// Green reads whether it lets head through now.
	Green(ctx context.Context, host, token, path, head string) (bool, error)
}

// boundAsCheckRun is the single place the form is chosen: a check run, which
// only an application can write, until the observation says otherwise.
const boundAsCheckRun = true

// BoundCheckOf is the hub's bound check named name of application app,
// through c.
func BoundCheckOf(c *Client, name string, app int64) BoundCheck {
	if boundAsCheckRun {
		return checkRunBound{c: c, name: name, app: app}
	}
	return statusBound{c: c, name: name}
}

// boundText is the description both forms carry.
const boundText = "aicrewd decided to merge this head"

// checkRunBound is the check as check runs of the hub's application: Set
// creates a successful one, Withdraw turns every successful one of the name
// at the head to a failure, so a run created before a restart is found too.
type checkRunBound struct {
	c    *Client
	name string
	app  int64
}

func (b checkRunBound) Set(ctx context.Context, host, token, path, head string) error {
	if !commitShape.MatchString(head) {
		return fmt.Errorf("the head %q is not a full commit SHA", head)
	}
	return b.c.do(ctx, http.MethodPost, host, GitHub, token, repoPath(GitHub, path)+"/check-runs", map[string]any{
		"name": b.name, "head_sha": head, "status": "completed", "conclusion": "success",
		"output": map[string]string{"title": boundText, "summary": boundText},
	}, nil)
}

func (b checkRunBound) Withdraw(ctx context.Context, host, token, path, head string) error {
	runs, err := b.c.CheckRunsAt(ctx, host, token, path, head)
	if err != nil {
		return err
	}
	for _, r := range runs {
		if !b.ours(r) || r.Conclusion != "success" {
			continue
		}
		if err := b.c.do(ctx, http.MethodPatch, host, GitHub, token,
			fmt.Sprintf("%s/check-runs/%d", repoPath(GitHub, path), r.ID), map[string]any{
				"status": "completed", "conclusion": "failure",
				"output": map[string]string{"title": "withdrawn", "summary": "aicrewd's decision to merge this head no longer holds"},
			}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (b checkRunBound) Green(ctx context.Context, host, token, path, head string) (bool, error) {
	runs, err := b.c.CheckRunsAt(ctx, host, token, path, head)
	if err != nil {
		return false, err
	}
	for _, r := range runs {
		if b.ours(r) && r.Conclusion == "success" {
			return true, nil
		}
	}
	return false, nil
}

func (b checkRunBound) ours(r CheckRun) bool { return r.Name == b.name && r.AppID == b.app && r.ID > 0 }

// statusBound is the check as a commit status of the name: the newest
// status of a context is its state, so Withdraw writes a failure over it.
type statusBound struct {
	c    *Client
	name string
}

func (b statusBound) set(ctx context.Context, host, token, path, head, state, text string) error {
	if !commitShape.MatchString(head) {
		return fmt.Errorf("the head %q is not a full commit SHA", head)
	}
	return b.c.do(ctx, http.MethodPost, host, GitHub, token, repoPath(GitHub, path)+"/statuses/"+url.PathEscape(head),
		map[string]string{"state": state, "context": b.name, "description": text}, nil)
}

func (b statusBound) Set(ctx context.Context, host, token, path, head string) error {
	return b.set(ctx, host, token, path, head, "success", boundText)
}

func (b statusBound) Withdraw(ctx context.Context, host, token, path, head string) error {
	return b.set(ctx, host, token, path, head, "failure", "withdrawn: aicrewd's decision to merge this head no longer holds")
}

func (b statusBound) Green(ctx context.Context, host, token, path, head string) (bool, error) {
	sts, err := b.c.StatusesAt(ctx, host, token, path, head)
	if err != nil {
		return false, err
	}
	for _, s := range sts {
		if s.Context == b.name && s.State == "success" {
			return true, nil
		}
	}
	return false, nil
}

// HeadInBase reads whether commit head is in branch base of the GitHub
// repository path: GitHub's compare of base...head says head is behind the
// base or identical to it. A head merged through another pull request, or
// pushed to the base, is in the base without this pull request's merge.
func (c *Client) HeadInBase(ctx context.Context, host, token, path, base, head string) (bool, error) {
	if !commitShape.MatchString(head) {
		return false, fmt.Errorf("the head %q is not a full commit SHA", head)
	}
	var v struct {
		Status *string `json:"status"`
	}
	if err := c.get(ctx, host, GitHub, token, fmt.Sprintf("%s/compare/%s...%s", repoPath(GitHub, path),
		url.PathEscape(base), url.PathEscape(head)), &v); err != nil {
		return false, err
	}
	if v.Status == nil {
		return false, errField{"status", "string"}
	}
	switch *v.Status {
	case "behind", "identical":
		return true, nil
	case "ahead", "diverged":
		return false, nil
	}
	return false, errField{"status", `"ahead", "behind", "identical" or "diverged"`}
}
