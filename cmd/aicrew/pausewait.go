package main

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"time"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/opclient"
)

// pause --wait (aicrew task 01a28a37-d681): after the pause, the command
// reads the team state until each paused member's turn loop has reported
// that it obeys the pause in force (opapi.MemberState.PauseObeyedAt). A
// loop reports that only between turns, and reads the pause before every
// turn, so from then on no turn runs and none starts until a resume. A
// member that has not reported by the bound is unknown, never idle.

// The wait's bound: a turn's default timeout (30 minutes) and a margin.
const (
	pauseWaitDefault = 35 * time.Minute
	pauseWaitMin     = time.Second
	pauseWaitMax     = 6 * time.Hour
)

// pauseWaitEvery is the time between two reads of the team state; the
// tests shorten it.
var pauseWaitEvery = 3 * time.Second

// waitTimeoutOK reports whether d is a bound --wait-timeout accepts.
func waitTimeoutOK(d time.Duration) bool { return d >= pauseWaitMin && d <= pauseWaitMax }

// memberWait is one member's answer while the command waits.
type memberWait struct {
	label, agent string
	state        string // waiting, idle or not_paused
	since        time.Time
	lastSeen     time.Time
}

// waitOf is what the team state says of one member.
func waitOf(team opapi.TeamState, m opapi.MemberState) memberWait {
	w := memberWait{label: m.Label, agent: m.AgentID, state: "waiting"}
	if m.Session != nil {
		w.lastSeen = m.Session.LastSeenAt
	}
	switch {
	case team.Paused == nil && m.Paused == nil:
		w.state = "not_paused"
	case !m.PauseObeyedAt.IsZero():
		w.state, w.since = "idle", m.PauseObeyedAt
	}
	return w
}

func (w memberWait) who() string {
	if w.label == "" {
		return w.agent
	}
	return w.label + " (" + w.agent + ")"
}

func seenText(t time.Time) string {
	if t.IsZero() {
		return "never seen"
	}
	return "last seen " + t.UTC().Format(time.RFC3339)
}

// waitPaused reads the team state until every member it names is idle or no
// longer paused, or until timeout; agent "" names every member of the team.
// It reports each member's answer on stderr and returns 0 when all are
// idle, 3 otherwise.
func waitPaused(ctx context.Context, cl *opclient.Client, team, agent string, timeout time.Duration, stderr io.Writer) int {
	read := func(ctx context.Context) (opapi.TeamState, error) {
		var st opapi.TeamState
		err := cl.Get(ctx, opapi.TeamStatePath, url.Values{"id": {team}}, &st)
		return st, err
	}
	return waitStates(ctx, read, agent, timeout, stderr)
}

// waitStates is waitPaused over read, the team state's read.
func waitStates(ctx context.Context, read func(context.Context) (opapi.TeamState, error), agent string,
	timeout time.Duration, stderr io.Writer) int {
	deadline := time.Now().Add(timeout)
	last := map[string]memberWait{}
	var order []string
	readErr := ""
	// end answers from the last read: when it failed, nothing read before it
	// still holds (a resume or a closed session may have come between), so
	// every member is unknown.
	end := func() int {
		if readErr != "" && len(order) > 0 {
			return waitUnread(order, last, stderr)
		}
		return waitEnd(order, last, stderr)
	}
	for {
		st, err := read(ctx)
		switch {
		case err != nil:
			// aicrewd restarting, or not answering: read again until the
			// bound, saying it once.
			if msg := err.Error(); msg != readErr {
				readErr = msg
				fmt.Fprintf(stderr, "aicrew: the team state could not be read, reading again: %s\n", msg)
			}
		default:
			readErr = ""
			done := true
			for _, m := range st.Members {
				if agent != "" && m.AgentID != agent {
					continue
				}
				w := waitOf(st, m)
				if _, ok := last[w.agent]; !ok {
					order = append(order, w.agent)
				}
				if prev, ok := last[w.agent]; w.state == "waiting" && (!ok || prev.state != "waiting") {
					fmt.Fprintf(stderr, "aicrew: %s: waiting, a turn may be running (%s)\n", w.who(), seenText(w.lastSeen))
				}
				last[w.agent] = w
				if w.state == "waiting" {
					done = false
				}
			}
			if done && len(order) > 0 {
				return waitEnd(order, last, stderr)
			}
		}
		left := time.Until(deadline)
		if left <= 0 {
			return end()
		}
		// The next read starts before the bound or not at all: an answer
		// read after the bound is not accepted.
		select {
		case <-ctx.Done():
			return end()
		case <-time.After(min(pauseWaitEvery, left)):
		}
		if !time.Now().Before(deadline) {
			return end()
		}
	}
}

// waitUnread writes one unknown line per member when the last read of the
// team state failed, and returns 3.
func waitUnread(order []string, last map[string]memberWait, stderr io.Writer) int {
	for _, id := range order {
		w := last[id]
		fmt.Fprintf(stderr, "aicrew: %s: unknown: the team state could not be read at the bound, so no earlier "+
			"answer holds (%s). Run the command again to wait longer.\n", w.who(), seenText(w.lastSeen))
	}
	return 3
}

// waitEnd writes one line per member and returns the exit code: 0 only when
// every member is idle.
func waitEnd(order []string, last map[string]memberWait, stderr io.Writer) int {
	code := 0
	if len(order) == 0 {
		fmt.Fprintln(stderr, "aicrew: unknown: the team state named no such member before the bound; run the command again")
		return 3
	}
	for _, id := range order {
		w := last[id]
		switch w.state {
		case "idle":
			fmt.Fprintf(stderr, "aicrew: %s: idle since %s: its launcher obeys the pause, no turn runs\n", w.who(),
				w.since.UTC().Format(time.RFC3339))
		case "not_paused":
			code = 3
			fmt.Fprintf(stderr, "aicrew: %s: not paused: the pause was lifted while waiting\n", w.who())
		default:
			code = 3
			fmt.Fprintf(stderr, "aicrew: %s: unknown: its launcher has not reported that it obeys the pause (%s); "+
				"it may be running a turn longer than the wait, its host may not answer, or its launcher may be older "+
				"than the release that reports it. Run the command again to wait longer.\n", w.who(), seenText(w.lastSeen))
		}
	}
	return code
}
