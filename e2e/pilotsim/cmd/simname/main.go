// Command simname is the pilot simulation's direct call of aicrewd's ensure
// route, POST /v1/crew/team-name (aicrew task 01a297c1-6d07, criterion 4):
//
//	simname -home HOME -client claude|opencode
//
// It runs in a member's container, as the member, against the member's
// running team session. It proves afresh with the home's aimem and resumes
// the session the home records, which is the one way to hold a member's
// session token outside its launcher, then asks the route once with that
// token and prints the route's status and body as one JSON line. It does
// not leave the session: the launcher it fenced resumes the session itself
// at its next refresh (agent.Engine.refresh). The run calls it once, after
// the scenarios that need the member's launcher undisturbed.
//
// Exit 0 when the route answered 200, 1 when it answered anything else or
// could not be asked, 2 on a usage error.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/BlackVS/aicrew/internal/agent"
)

func main() {
	home := flag.String("home", "", "the member's agent home")
	client := flag.String("client", "claude", "the client the route is asked for")
	flag.Parse()
	if *home == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: simname -home HOME [-client claude|opencode]")
		os.Exit(2)
	}
	if err := run(*home, *client, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "simname:", err)
		os.Exit(1)
	}
}

func key(purpose string) string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "simname-" + purpose + "-" + hex.EncodeToString(b[:])
}

func run(home, client string, out io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cfg, err := agent.LoadConfig(home)
	if err != nil {
		return err
	}
	st, ok, err := agent.LoadState(home)
	switch {
	case err != nil:
		return err
	case !ok || st.SessionID == "":
		return fmt.Errorf("%s records no team session", home)
	}
	crew, err := agent.NewCrew(cfg, nil)
	if err != nil {
		return err
	}
	aimem := agent.Serialize(agent.ExecAimem{Command: cfg.AimemCommand, Hub: cfg.AimemHub, Home: cfg.Home}, agent.LockDir(cfg.Home))
	ch, err := crew.Challenge(ctx, key("challenge"), cfg.AgentID)
	if err != nil {
		return fmt.Errorf("the challenge: %w", err)
	}
	receipt, err := aimem.Proof(ctx, ch.ServiceID, ch.HubID, ch.ID)
	if err != nil {
		return fmt.Errorf("the proof: %w", err)
	}
	entry, err := crew.Enter(ctx, key("resume"), receipt, ch.ServiceID, ch.ID, "", st.SessionID)
	if err != nil {
		return fmt.Errorf("the resume of session %s: %w", st.SessionID, err)
	}
	tc, err := cfg.Trust.ClientConfig(nil)
	if err != nil {
		return err
	}
	hc := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: tc},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	body, _ := json.Marshal(map[string]string{"client": client})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(cfg.URL, "/")+"/v1/crew/team-name",
		bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+entry.Token)
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("the ensure: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return fmt.Errorf("the ensure's answer: %w", err)
	}
	var answer any
	if json.Unmarshal(raw, &answer) != nil {
		answer = string(raw)
	}
	line, _ := json.Marshal(map[string]any{"status": resp.StatusCode, "body": answer})
	fmt.Fprintln(out, string(line))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the ensure answered %d", resp.StatusCode)
	}
	return nil
}
