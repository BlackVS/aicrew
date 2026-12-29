package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/opclient"
)

// endMemberSession is aicrew member end-session: it shows the member's active
// session, then ends exactly that one, by its ID (CREW-CONTRACT.md, "Ending a
// member's session"). A session that the member entered in between stays.
func endMemberSession(ctx context.Context, cl *opclient.Client, team, agent string, stdout, stderr io.Writer) int {
	d, m, err := readMember(ctx, cl, team, agent)
	if err != nil {
		return failed(stderr, err)
	}
	res := opapi.MemberSessionEnd{TeamID: d.TeamID, AgentID: m.AgentID}
	if m.Session != nil {
		fmt.Fprintf(stderr, "aicrew: ending session %s of agent %s (%s) in team %s: started %s, %s\n", m.Session.ID, m.AgentID, m.Label,
			d.TeamName, m.Session.StartedAt.UTC().Format(time.RFC3339), heardFrom(m.Session))
		if !m.Session.Unconfirmed {
			fmt.Fprintln(stderr, byItself)
		}
		if err := cl.Post(ctx, opapi.MemberEndSessionPath,
			opapi.MemberEndSessionRequest{TeamID: d.TeamID, AgentID: m.AgentID, SessionID: m.Session.ID}, &res); err != nil {
			code := failed(stderr, err)
			switch opclient.Code(err) {
			case "":
				fmt.Fprintf(stderr, "aicrew: session %s may have ended or not\n", m.Session.ID)
			case opapi.CodeRevisionConflict:
				fmt.Fprintf(stderr, "aicrew: session %s had ended before, and the member entered again\n", m.Session.ID)
			default:
				return code
			}
			fmt.Fprintln(stderr, "  look first: aicrew team state shows the member's session, compare its ID with that one;")
			fmt.Fprintln(stderr, "  running this command again ends the session the member holds then, also one it has just entered")
			return code
		}
	}
	out := json.NewEncoder(stdout)
	out.SetIndent("", "  ")
	_ = out.Encode(res)
	if !res.Ended {
		fmt.Fprintf(stderr, "aicrew: agent %s (%s) has no active session; nothing changed\n", m.AgentID, m.Label)
		return 0
	}
	fmt.Fprintln(stderr, "aicrew: the session is ended; the member stays in the team, and an attempt it works on stays open")
	if !heardAfterStart(m.Session) {
		fmt.Fprintln(stderr, "  a launcher that was refused with session_active enters at its next try;")
		fmt.Fprintln(stderr, "  one that held this session after all finds out within about 10 minutes: restart its service to have that at once")
	} else {
		fmt.Fprintln(stderr, "  a launcher held this session: it ends its running turn when it next asks aicrewd, within about 10 minutes,")
		fmt.Fprintln(stderr, "  and enters anew when its service starts it again; restart the service to have that at once")
	}
	return 0
}

// heardAfterStart says whether aicrewd heard from the session after its
// start. The start itself counts as heard, so a session whose entry's answer
// was lost shows its start.
func heardAfterStart(s *opapi.MemberSession) bool { return s.LastSeenAt.After(s.StartedAt) }

func heardFrom(s *opapi.MemberSession) string {
	if s.Unconfirmed {
		return "its token never used (the member's next entry replaces such a session by itself)"
	}
	if !heardAfterStart(s) {
		return "not heard from since (aicrewd forgets what it heard when it restarts)"
	}
	return "last heard from " + s.LastSeenAt.UTC().Format(time.RFC3339)
}

// byItself is what happens to a session in use without this command: an
// entry replaces it once no launcher renewed it. An older aicrewd keeps it.
const byItself = "  without this command, the session's token ends at most 8 hours after a lost launcher last renewed the session or entered;\n" +
	"  the member's service then enters at its next try, waiting at most 5 minutes between two, if aicrewd is not older than this aicrew;\n" +
	"  a launcher that a person started with run is started again by a person"
