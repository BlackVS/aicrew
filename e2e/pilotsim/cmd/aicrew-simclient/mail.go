package main

// The messages between the members' hub names, as a Claude Code turn meets
// them (docs/E2E-PILOT-SIM.md, "The message case"): the entries of the
// home's .claude/settings.json run through sh at the points Claude Code
// runs them, what they print is the turn's text, and the member answers a
// message that asks for a reply with the home's aimem tool send. The home's
// local aimem service, which the member's launcher runs, is what makes any
// of it say something.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// mail is a message the scenario has the member send in each of its turns:
// the key makes the repeats one message. To is a hub name, or hub:cN#SEQ,
// the message it replies to in a conversation that is open.
type mail struct {
	To   string `json:"to"`
	Key  string `json:"key"`
	Text string `json:"text"`
}

// mailFile records what the entries printed and what the member sent, one
// JSON line per event; the runner's check reads it
// (e2e/pilotsim/mailcheck.py).
const mailFile = "logs/sim-mail.jsonl"

// mailEvent is one line of mailFile.
type mailEvent struct {
	At      string `json:"at"`
	Session string `json:"session"`
	Event   string `json:"event"` // hook, received, unread or sent
	Point   string `json:"point,omitempty"`
	Exit    int    `json:"exit"`
	Bytes   int    `json:"bytes,omitempty"`
	Message string `json:"message,omitempty"` // hub:cN#SEQ
	From    string `json:"from,omitempty"`
	Reply   bool   `json:"reply_required,omitempty"`
	Text    string `json:"text,omitempty"`
	Key     string `json:"key,omitempty"`
	Result  string `json:"result,omitempty"`
	Error   string `json:"error,omitempty"`
	Output  string `json:"output,omitempty"` // of an unread event: all the entry printed
}

// post is the turn's side of the messages. A failure of any of it is
// recorded and never fails the turn, as a failed hook does not.
type post struct {
	m        *member
	session  string
	answered map[string]bool
}

func (p *post) record(e mailEvent) {
	e.At, e.Session = p.m.now().UTC().Format(time.RFC3339Nano), p.session
	line, _ := json.Marshal(e)
	path := filepath.Join(p.m.home, filepath.FromSlash(mailFile))
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

// begin is the turn's start: its two points, then the scenario's message.
func (p *post) begin(ctx context.Context) {
	p.point(ctx, "SessionStart", map[string]any{"source": "startup"})
	p.point(ctx, "UserPromptSubmit", map[string]any{"prompt": p.m.prompt})
	if s := p.m.sc.Mail; s != nil {
		args := map[string]any{"to": []string{s.To}, "subject": "Pilot simulation", "text": s.Text, "reply_required": true}
		if conv, seq, ok := strings.Cut(s.To, "#"); ok {
			n, _ := strconv.Atoi(seq)
			args = map[string]any{"conversation": conv, "reply_to": n, "subject": "Pilot simulation", "text": s.Text}
		}
		p.send(ctx, s.Key, args)
	}
}

// end is the turn's end. A refused stop gives the turn its reason once.
func (p *post) end(ctx context.Context) {
	if p.point(ctx, "Stop", map[string]any{"stop_hook_active": false}) {
		p.point(ctx, "Stop", map[string]any{"stop_hook_active": true})
	}
	p.point(ctx, "SessionEnd", map[string]any{"reason": "other"})
}

// point runs the settings' entries of one point, takes in what they print,
// and reports whether one refused the stop.
func (p *post) point(ctx context.Context, point string, in map[string]any) (blocked bool) {
	entries, err := hookEntries(p.m.home, point)
	if err != nil {
		p.record(mailEvent{Event: "hook", Point: point, Exit: -1, Error: err.Error()})
		return false
	}
	maps.Copy(in, map[string]any{"session_id": p.session, "cwd": p.m.home, "hook_event_name": point})
	raw, _ := json.Marshal(in)
	for _, h := range entries {
		out, code, err := runHook(ctx, p.m.home, h, raw)
		e := mailEvent{Event: "hook", Point: point, Exit: code, Bytes: len(out)}
		if err != nil {
			e.Error = err.Error()
		}
		p.record(e)
		var ans struct {
			Decision string `json:"decision"`
			Reason   string `json:"reason"`
			Specific struct {
				Context string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		}
		if len(bytes.TrimSpace(out)) == 0 {
			continue
		}
		var got []mailEvent
		err = json.Unmarshal(out, &ans)
		if err == nil {
			got, err = parseMail(ans.Specific.Context + "\n" + ans.Reason)
		}
		if err == nil && len(got) == 0 {
			err = errors.New("no message recognised in it")
		}
		if err != nil {
			p.record(mailEvent{Event: "unread", Point: point, Bytes: len(out), Error: err.Error(), Output: string(out)})
		}
		blocked = blocked || ans.Decision == "block"
		for _, r := range got {
			r.Event, r.Point = "received", point
			p.record(r)
			p.reply(ctx, r)
		}
	}
	return blocked
}

// reply answers a message that asks for a reply, once per turn.
func (p *post) reply(ctx context.Context, r mailEvent) {
	conv, seq, _ := strings.Cut(r.Message, "#")
	n, err := strconv.Atoi(seq)
	if !r.Reply || p.answered[r.Message] || err != nil {
		return
	}
	p.answered[r.Message] = true
	p.send(ctx, "reply-"+r.Message, map[string]any{"conversation": conv, "reply_to": n, "subject": "Pilot simulation",
		"text": "Reply to " + r.Message})
}

func (p *post) send(ctx context.Context, key string, args map[string]any) {
	args["idempotency_key"] = key
	e := mailEvent{Event: "sent", Key: key}
	res, err := p.m.mcpAs(ctx, p.session, "send", args)
	e.Result, _, _ = strings.Cut(res, "\n")
	if err != nil {
		e.Exit, e.Error = 1, err.Error()
	}
	p.record(e)
}

// hookEntry is one command of the settings.
type hookEntry struct {
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

// hookEntries are the home's settings' commands at one point; a home
// without them, such as a previous release's, has none.
func hookEntries(home, point string) ([]hookEntry, error) {
	raw, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var doc struct {
		Hooks map[string][]struct {
			Hooks []hookEntry `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	var out []hookEntry
	for _, g := range doc.Hooks[point] {
		out = append(out, g.Hooks...)
	}
	return out, nil
}

// runHook runs one command as Claude Code does: through sh, in the home,
// with the point's JSON on standard input, within the entry's timeout.
func runHook(ctx context.Context, home string, h hookEntry, in []byte) ([]byte, int, error) {
	if h.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(h.Timeout)*time.Second)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", h.Command)
	cmd.Dir, cmd.Stdin, cmd.WaitDelay = home, bytes.NewReader(in), time.Second
	out, err := cmd.Output()
	code := 0
	if err != nil {
		code = -1
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		}
	}
	return out, code, err
}

// mailHead is the line aimem writes first above a message, and mailLine how
// any line about one begins (aimem's internal/msgstore/render.go,
// messageHeader, and deliver.go, noticeLine).
var (
	mailHead = regexp.MustCompile(`^(hub:c\d+#\d+) from (hub:\S+) at \S+(?:, in reply to #\d+)?$`)
	mailLine = regexp.MustCompile(`^hub:c\d+#\d+ from `)
	mailFlag = regexp.MustCompile(`^(?:important|(reply required)(?: by \S+)?)$`)
)

// parseMail reads the messages of a point's text: each head line, the line
// of flags where the next one is not the subject, and its text's lines
// after "| ". A line after "| " is the sender's words and never a head. A
// head or a flag in a form it does not know, a message shown only as a line
// included, is an error that quotes the line; the messages it could read
// are returned with it.
func parseMail(text string) (out []mailEvent, err error) {
	unknown := func(l string) {
		if err == nil {
			err = fmt.Errorf("a line the client does not know: %q", l)
		}
	}
	head := false // the line before this one was a head
	for _, l := range strings.Split(text, "\n") {
		afterHead := head
		head = false
		if h := mailHead.FindStringSubmatch(l); h != nil {
			out, head = append(out, mailEvent{Message: h[1], From: h[2]}), true
			continue
		}
		if mailLine.MatchString(l) {
			unknown(l)
			continue
		}
		if len(out) == 0 {
			continue
		}
		r := &out[len(out)-1]
		if t, ok := strings.CutPrefix(l, "| "); ok {
			r.Text = strings.TrimPrefix(r.Text+"\n"+t, "\n")
		} else if afterHead && !strings.HasPrefix(l, "subject: ") {
			for _, f := range strings.Split(l, ", ") {
				m := mailFlag.FindStringSubmatch(f)
				if m == nil {
					unknown(l)
					break
				}
				r.Reply = r.Reply || m[1] != ""
			}
		}
	}
	return out, err
}
