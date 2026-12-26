package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/store"
)

// A member whose entry was committed and never answered: its home records no
// session, so every start is refused session_active, and the refusal names
// the operator's command. Once the operator ended that session, the same
// home's next start enters.
func TestLockedOutMemberEntersAfterTheEnd(t *testing.T) {
	c := setupCrew(t)
	ctx := context.Background()
	lost := c.engine(t)
	if err := lost.enter(ctx, ""); err != nil { // committed; the home hears nothing of it
		t.Fatal(err)
	}
	for range 2 {
		err := c.engine(t).Start(ctx)
		if codeOf(err) != "session_active" || !strings.Contains(err.Error(), "aicrew member end-session --team-name TEAM --agent AGENT") {
			t.Fatalf("a start beside the lost session: %v", err)
		}
	}
	if _, ended, err := c.store.StopMemberSession(ctx, c.operator, "end", c.cfg.TeamID, c.cfg.AgentID, lost.SessionID()); err != nil || !ended {
		t.Fatalf("the end: %v %v", ended, err)
	}
	e := c.engine(t)
	if err := e.Start(ctx); err != nil {
		t.Fatalf("the start after the end: %v", err)
	}
	if sess, err := c.store.GetSession(ctx, e.SessionID()); err != nil || sess.State != store.SessionActive || sess.ID == lost.SessionID() {
		t.Fatalf("the member's session: %+v %v", sess, err)
	}
}
