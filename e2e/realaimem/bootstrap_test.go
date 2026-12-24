//go:build realaimem

package realaimem

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/BlackVS/aicrew/internal/optoken"
)

// bootstrap brings up the hub and aicrewd and provisions the team, in the
// pilot runbook's order (aimem docs/PILOT-HUB-RUNBOOK.md at the pin):
//  1. TLS: the run's CA, a leaf for the hub and one for aicrewd;
//  2. the hub, terminating TLS itself;
//  3. the project (tasks on, process selected, its repository bound);
//  4. and 5. aicrew provisioned as the identity peer (aimem identity peer
//     provision): its one peer credential and the hub's ID in one
//     directory, with the per-operation files of an older provisioning
//     beside them;
//  6. aicrewd's configuration by the operator commands, from the 0.2.0
//     aimem block: aicrewd config migrate -cred-dir, then aicrew hub add,
//     which moves the hub to the one peer credential;
//     aicrewd started on it;
//  7. the team by aicrew team setup: registered on that hub (team.register),
//     the grant it prints run by the hub's admin, and setup run again
//     finding the project granted, read live (team.read); then the hub's
//     outbound credential (introspection and coordination);
//  8. the members' aimem users and tokens, and their aicrew invitations;
//  9. the reconciliation loop, and the peer check end to end;
//  10. each member's aimem client, `aicrew-agent join`, and its launcher.
func (h *harness) bootstrap(specs ...memberSpec) {
	t := h.t
	t.Helper()
	h.newCA()
	h.forge = h.startForge()
	hubCert, hubKey, hubPin := h.leaf("hub")
	aCert, aKey, aPin := h.leaf("aicrewd")
	h.hubPin, h.aicrewdPin = hubPin, aPin
	h.hubPort, h.aicrewdPort = freePort(t), freePort(t)
	h.hubURL = fmt.Sprintf("https://127.0.0.1:%d", h.hubPort)
	h.aicrewdURL = fmt.Sprintf("https://127.0.0.1:%d", h.aicrewdPort)
	// The fault proxies (b4b-1): the members reach the hub, and the members
	// and the hub reach aicrewd, through them. Each presents its target's
	// own run key, so the members' CA trust and the SPKI pins still hold.
	h.hubProxy = h.newFaultProxy("hub", hubCert, hubKey, h.hubURL)
	h.aicrewdProxy = h.newFaultProxy("aicrewd", aCert, aKey, h.aicrewdURL)
	h.adminToken = secret(t, "e2e-admin-")
	h.adminFile = filepath.Join(h.root, "admin.token")
	h.knowSecret(h.adminToken)
	h.writePrivate(h.adminFile, []byte(h.adminToken+"\n"))

	// 2. The hub.
	hubDir := h.mkdir(filepath.Join(h.root, "hub"))
	introFile := filepath.Join(hubDir, "introspection.token") // written by aicrew in step 5
	hubEnv := h.isolatedEnv(hubDir,
		fmt.Sprintf("AIMEM_HTTP_LISTEN=127.0.0.1:%d", h.hubPort),
		"AIMEM_HTTP_TOKEN="+h.adminToken,
		"AIMEM_TLS_CERT="+hubCert, "AIMEM_TLS_KEY="+hubKey,
		"AIMEM_INTROSPECTION_TOKEN_FILE="+introFile)
	h.hubProc = h.start("aimem-hub", hubEnv, hubDir, filepath.Join(h.bin, "aimem"), "serve")
	h.waitFor("the hub's TLS listener", 60*time.Second, func() bool {
		resp, err := h.httpClient.Get(h.hubURL + "/v1/status")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	// The host-side commands reach the hub through its local socket.
	host := h.hostEnv()

	// 3. The project, and its process: a real repository, so the instruction
	// digest is the manifest's at the pinned commit. The process pins a
	// skill, and the hub holds the skills set by the hub administrator's
	// documented import (`aimem skills import --from-archive`), so a member
	// gets the skill the way a person's members do: join installs it inside
	// the team's conversation (task 01a1f3a6-77d3).
	h.importSkills(host)
	h.makeProcess()
	h.must(host, nil, h.aimem(), "tasks", "on", "-p", projectID)
	// The process repository has no tag: aimem takes its commit with --commit.
	h.must(host, nil, h.aimem(), "process", "select", processRepo, processCommit, processManifest, "--commit", "-p", projectID)
	// The project's repository: recorded, never fetched; every offer and
	// claim names it, and aicrewd checks it against the hub's.
	h.must(host, nil, h.aimem(), "project", "repo", "set", "--project", projectID, "--kind", repoKind, "--url", h.forge.repoURL(),
		"--access", "write")

	// 4 and 5. The peer, provisioned in one command: the hub registers it
	// and writes its one peer credential, which lists every operation, and
	// the hub's ID into one directory, as aicrew's operator commands read
	// them (aicrew hub add --cred-dir).
	aDir := h.mkdir(filepath.Join(h.root, "aicrewd"))
	h.storePath = filepath.Join(aDir, "aicrew.db")
	credDir := filepath.Join(aDir, "aimem-creds")
	h.must(host, nil, h.identity("peer", "provision", serviceID,
		"--endpoint", h.aicrewdProxy.url+"/v1/crew/introspect", "--peer-trust-pin", h.aicrewdPin,
		"--output-dir", credDir, "--expires", "30d")...)
	h.knowSecretFile(filepath.Join(credDir, "aimem-peer.token"))
	// The per-operation files a hub provisioned before aimem 0.24.0 left
	// beside it, which the 0.2.0 block below names and `config migrate`
	// binds. The pinned aimem's provision writes none, so each is issued.
	redeem, read := filepath.Join(credDir, "aimem-redeem.token"), filepath.Join(credDir, "aimem-read.token")
	for _, c := range [][2]string{{"identity.redeem", redeem}, {"reservation.read", read},
		{"team.register", filepath.Join(credDir, "aimem-team-register.token")},
		{"team.read", filepath.Join(credDir, "aimem-team-read.token")},
		{"board.read", filepath.Join(credDir, "aimem-board-read.token")},
		{"review.read", filepath.Join(credDir, "aimem-review-read.token")}} {
		h.must(host, nil, h.identity("cred", "issue", serviceID, "--operation", c[0], "--expires", "30d", "--output", c[1])...)
		h.knowSecretFile(c[1])
	}
	idFile, err := os.ReadFile(filepath.Join(credDir, "aimem-hub-id"))
	if err != nil {
		t.Fatalf("peer provision wrote no hub ID: %v", err)
	}
	h.hubID = strings.TrimSpace(string(idFile))
	list := h.must(host, nil, h.identity("peer", "list")...)
	if m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(serviceID) + `\s+enabled\s+hub\s+(\S+)`).FindStringSubmatch(list); m == nil || m[1] != h.hubID {
		t.Fatalf("the hub ID provision wrote (%s) is not the peer list's:\n%s", h.hubID, list)
	}

	// 6. aicrewd's configuration, by the operator commands, starting from the
	// shape of 0.2.0 an upgraded hub has: the single aimem block, which
	// `aicrewd config migrate -cred-dir` moves into aimem_hubs with the hub's
	// ID and the per-operation credentials from the directory, and which
	// `aicrew hub add` then moves to the one peer credential, after its live
	// team read.
	// aicrewd reaches the hub through the fault proxy too (F6 holds its
	// reads back), and the proxy presents the hub's own run key. The
	// operator administers through its API, with `aicrew`, while it runs:
	// the team on that hub, then aimem's introspection credential.
	aEnv := h.isolatedEnv(aDir)
	opToken, err := optoken.Generate()
	if err != nil {
		t.Fatal(err)
	}
	opFile := filepath.Join(aDir, "operator.token")
	if err := optoken.Write(opFile, opToken); err != nil {
		t.Fatal(err)
	}
	h.knowSecretFile(opFile)
	legacy := map[string]any{
		"store_path": h.storePath, "listen_addr": fmt.Sprintf("127.0.0.1:%d", h.aicrewdPort),
		"tls_cert_file": aCert, "tls_key_file": aKey, "service_id": serviceID, "operator_token_file": opFile,
		"aimem": map[string]any{"base_url": h.hubProxy.url, "tls_trust_mode": "spki_sha256", "tls_trust_value": h.hubPin,
			"redemption_token_file": redeem, "read_token_file": read},
	}
	cfgPath := filepath.Join(aDir, "aicrewd.json")
	raw, _ := json.MarshalIndent(legacy, "", "  ")
	h.writePrivate(cfgPath, raw)
	out := h.must(aEnv, nil, filepath.Join(h.bin, "aicrewd"), "config", "migrate", "-config", cfgPath,
		"-name", hubName, "-cred-dir", credDir)
	if !strings.Contains(out, "the aimem block is now an aimem_hubs entry") || strings.Contains(out, "Still to supply") {
		t.Fatalf("aicrewd config migrate did not complete the hub:\n%s", out)
	}
	out = h.must(aEnv, nil, filepath.Join(h.bin, "aicrew"), "hub", "add", hubName, "--config", cfgPath,
		"--base-url", h.hubProxy.url, "--tls-trust-mode", "spki_sha256", "--tls-trust-value", h.hubPin, "--cred-dir", credDir)
	if !strings.Contains(out, "Restart aicrewd") {
		t.Fatalf("aicrew hub add:\n%s", out)
	}
	h.checkBoundHub(cfgPath, credDir)
	h.launchAicrewd(aEnv, aDir, cfgPath)
	opEnv := append(append([]string{}, aEnv...), "AICREW_URL="+h.aicrewdURL, "AICREW_TLS_TRUST_MODE=spki_sha256",
		"AICREW_TLS_TRUST_VALUE="+h.aicrewdPin, "AICREW_OPERATOR_TOKEN_FILE="+opFile)
	h.checkIsolated(opEnv)
	h.opEnv = opEnv

	// 7. The team, by `aicrew team setup`: it creates and registers the team
	// on that hub, and prints the one grant the hub's admin still has to
	// give, by the name aicrewd registered; the admin runs exactly that
	// command, and setup run again finds every project granted.
	h.setupTeam(opEnv, host)
	h.must(opEnv, nil, filepath.Join(h.bin, "aicrew"), "hub-credential", "issue",
		"-hub", h.hubID, "--output", introFile)
	h.knowSecretFile(introFile)

	// 8. The members' users, tokens and invitations.
	var mems []*member
	for _, sp := range specs {
		mems = append(mems, h.prepareMember(sp, opEnv))
	}

	// 9. The reconciliation loop, and the peer check end to end.
	h.waitFor("aicrewd's reconciliation loop", 10*time.Second, func() bool {
		b, _ := os.ReadFile(h.aicrewdLog)
		return bytes.Contains(b, []byte("reconcile: started"))
	})
	out = h.must(host, nil, h.identity("peer", "check", serviceID)...)
	if !strings.Contains(out, "introspection works") {
		t.Fatalf("the hub's introspection of aicrewd: %s", out)
	}

	// 10. The members join.
	for _, mem := range mems {
		h.joinMember(mem)
	}
}

// checkBoundHub checks the hub the operator commands bound in cfgPath: one
// aimem_hubs entry, no aimem block, the hub's ID and the one peer
// credential from credDir, with no per-operation file beside it.
func (h *harness) checkBoundHub(cfgPath, credDir string) {
	h.t.Helper()
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		h.t.Fatal(err)
	}
	var c struct {
		Aimem     json.RawMessage `json:"aimem"`
		AimemHubs []struct {
			Name                string `json:"name"`
			HubID               string `json:"hub_id"`
			PeerTokenFile       string `json:"peer_token_file"`
			RedemptionTokenFile string `json:"redemption_token_file"`
			ReadTokenFile       string `json:"read_token_file"`
		} `json:"aimem_hubs"`
	}
	if err := json.Unmarshal(raw, &c); err != nil || c.Aimem != nil || len(c.AimemHubs) != 1 {
		h.t.Fatalf("aicrewd.json after migrate and hub add (%v):\n%s", err, raw)
	}
	hb := c.AimemHubs[0]
	if hb.Name != hubName || hb.HubID != h.hubID || hb.PeerTokenFile != filepath.Join(credDir, "aimem-peer.token") ||
		hb.RedemptionTokenFile != "" || hb.ReadTokenFile != "" {
		h.t.Fatalf("the bound hub: %+v", hb)
	}
}

// setupTeam sets up the team e2e on the hub with `aicrew team setup`: the
// first run registers it and prints the grant still to give, which the
// hub's admin runs as printed; the second finds the project granted.
func (h *harness) setupTeam(opEnv, host []string) {
	t := h.t
	t.Helper()
	aicrew := filepath.Join(h.bin, "aicrew")
	r := h.run(opEnv, nil, aicrew, "team", "setup", "e2e", "--hub", hubName, "--project", projectID)
	grant := regexp.MustCompile(`(?m)^\s*aimem identity team grant (.+)$`).FindAllStringSubmatch(r.stdout, -1)
	if r.code != 3 || !strings.Contains(r.stdout, "team e2e is registered on hub "+hubName) || len(grant) != 1 {
		t.Fatalf("aicrew team setup, first run: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	// The line names the hub's URL and the admin's token file as
	// placeholders for the admin, and the note under it says what each one
	// is; the harness's identity helper passes its own real hub flags, so
	// only the line's grant fields go on.
	fields := "--peer " + serviceID + " --team-name e2e --project " + projectID
	if want := fields + " --hub HUB_URL --admin-token-file ADMIN_TOKEN_FILE"; grant[0][1] != want {
		t.Fatalf("team setup prints the grant %q, want %q", grant[0][1], want)
	}
	if !strings.Contains(r.stdout, "\n  HUB_URL is the hub's TLS listener") ||
		!strings.Contains(r.stdout, "\n  ADMIN_TOKEN_FILE is a file only the admin can read") {
		t.Fatalf("team setup's note on the placeholders:\n%s", r.stdout)
	}
	h.must(host, nil, h.identity(append([]string{"team", "grant"}, strings.Fields(fields)...)...)...)
	r = h.run(opEnv, nil, aicrew, "team", "setup", "e2e", "--hub", hubName, "--project", projectID)
	if r.code != 0 || !strings.Contains(r.stdout, "team e2e is already registered on hub "+hubName) ||
		!strings.Contains(r.stdout, "granted: "+projectID) || !strings.Contains(r.stdout, "every project is granted") ||
		strings.Contains(r.stdout, "aimem identity team grant") {
		t.Fatalf("aicrew team setup, second run: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	var team struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(h.must(opEnv, nil, aicrew, "team", "show", "-team-name", "e2e")), &team); err != nil || team.ID == "" {
		t.Fatalf("aicrew team show printed no team: %v", err)
	}
	h.teamID = team.ID
}

// launchAicrewd starts aicrewd on the configuration at cfgPath, waiting for
// its listener.
func (h *harness) launchAicrewd(env []string, dir, cfgPath string) {
	h.t.Helper()
	h.aicrewdProc = h.start("aicrewd", env, dir, filepath.Join(h.bin, "aicrewd"), "-config", cfgPath)
	h.aicrewdLog = h.aicrewdProc.log
	h.waitFor("aicrewd's listener", 30*time.Second, func() bool {
		resp, err := h.httpClient.Get(h.aicrewdURL + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
}

// memberSpec names a member and its team role.
type memberSpec struct{ name, role string }

func (h *harness) aimem() string { return filepath.Join(h.bin, "aimem") }

// hostEnv is the hub host's environment: the hub's state and socket, for
// `aimem tasks`, `process` and `access`, and the identity commands.
func (h *harness) hostEnv() []string {
	return h.isolatedEnv(filepath.Join(h.root, "hub"))
}

// identity is an `aimem identity …` command over the hub's TLS listener,
// as the hub's admin.
func (h *harness) identity(args ...string) []string {
	return append(append([]string{h.aimem(), "identity"}, args...),
		"--hub", h.hubURL, "--admin-token-file", h.adminFile, "--hub-ca-file", h.caFile)
}

// prepareMember provisions one member as the runbook's step 6 and aicrew's
// onboarding do: an aimem user with an admin-issued user token, and an
// aicrew invitation pinned to that user, issued through aicrewd's operator
// API while it runs.
// The token and the code stay in memory.
func (h *harness) prepareMember(sp memberSpec, aEnv []string) *member {
	t := h.t
	t.Helper()
	name, role := sp.name, sp.role
	host := h.hostEnv()
	var user struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(h.must(host, nil, h.aimem(), "access", "user-add", "e2e-"+name)), &user); err != nil || user.ID == "" {
		t.Fatalf("user-add %s: %v", name, err)
	}
	var tok struct {
		Secret string `json:"secret"`
		Token  struct {
			Scope string `json:"scope"`
		} `json:"token"`
	}
	expiry := time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if err := json.Unmarshal([]byte(h.must(host, nil, h.aimem(), "access", "token-issue-user", user.ID, "e2e-"+name, expiry)), &tok); err != nil ||
		tok.Token.Scope != "user" || !strings.HasPrefix(tok.Secret, "aimem_user_") {
		t.Fatalf("token-issue-user %s: scope %q %v", name, tok.Token.Scope, err)
	}

	dir := h.mkdir(filepath.Join(h.root, "m", name))
	mem := &member{name: name, role: role, dir: dir, userID: user.ID, home: filepath.Join(dir, "a"), token: tok.Secret}
	h.knowSecret(tok.Secret)
	// The member's home reads the run's forge under the run's CA.
	mem.env = h.isolatedEnv(dir, "SSL_CERT_FILE="+h.caFile)
	// The member's aimem installation is the one in its agent home (D-STORE),
	// which aicrew-agent gives every aimem process it starts there: the
	// operator provisions it with the home's two variables.
	installation := h.mkdir(filepath.Join(mem.home, "aimem"))
	for i, kv := range mem.env {
		switch k, _, _ := strings.Cut(kv, "="); k {
		case "AIMEM_STATE_DIR":
			mem.env[i] = k + "=" + installation
		case "AIMEM_SOCKET":
			mem.env[i] = k + "=" + filepath.Join(installation, "aimem.sock")
		}
	}
	h.checkIsolated(mem.env)
	codeFile := filepath.Join(h.mkdir(filepath.Join(h.root, "codes")), name+".code")
	h.must(aEnv, nil, filepath.Join(h.bin, "aicrew"), "invitation", "issue",
		"-team", h.teamID, "-role", role, "-hub", h.hubID, "-label", name,
		"-expect-user", user.ID, "--output", codeFile)
	code, err := os.ReadFile(codeFile)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(codeFile)
	mem.code = strings.TrimSpace(string(code))
	h.knowSecret(mem.code)
	return mem
}

// joinMember gives the member's aimem the hub, runs the real
// `aicrew-agent join` at a terminal, and starts the member's launcher,
// whose step channel the scenarios use.
func (h *harness) joinMember(mem *member) {
	t := h.t
	t.Helper()
	name := mem.name
	// join provisions the member's aimem installation in its home itself:
	// the hub, with the run's CA copied into the home, and the member's user
	// token as its checkpoint and task credential, read from an owner-only
	// file and given to aimem on its standard input, never as an argument.
	tokenFile := filepath.Join(mem.dir, "member.token")
	h.writePrivate(tokenFile, []byte(mem.token+"\n"))
	h.knowSecretFile(tokenFile)
	mem.token = ""
	// The member's own forge token, verified and written by join (--cred).
	forgeTok := h.forge.member(name)
	h.knowSecret(forgeTok)
	forgeFile := filepath.Join(mem.dir, "forge.token")
	h.writePrivate(forgeFile, []byte(forgeTok+"\n"))
	h.join(mem, mem.code, "-aimem-url", h.hubProxy.url, "-aimem-token-file", tokenFile, "-aimem-ca-file", h.caFile,
		"--cred", h.forge.host+"="+forgeFile)
	mem.code = ""
	os.Remove(tokenFile)
	os.Remove(forgeFile)
	var cred struct {
		Credential string `json:"credential"`
		State      string `json:"state"`
	}
	if out := h.must(mem.env, nil, h.aimem(), "hub", "credential", hubName, "--json"); json.Unmarshal([]byte(out), &cred) != nil ||
		cred.Credential != "set" || cred.State != "active" {
		t.Fatalf("%s's aimem credential: %s", name, out)
	}

	// The launcher's client is a stand-in that only keeps the session open:
	// the scenarios drive the steps through its channel.
	h.setClientCommand(mem, "/bin/sleep")
	// The client is a stand-in, not Claude Code: no first instruction (-no-start).
	mem.launcher = h.start("launcher-"+name, mem.env, mem.home, filepath.Join(h.bin, "aicrew-agent"),
		"run", "-client", "claude", "-home", mem.home, "-no-start", "--", "86400")
	h.waitFor(name+"'s step channel", 60*time.Second, func() bool {
		r := h.run(mem.env, nil, filepath.Join(h.bin, "aicrew-agent"), "step", "pending", "-home", mem.home)
		return r.code == 0
	})
	h.members[name] = mem
}

// join runs `aicrew-agent join` at a pseudo-terminal and types the code at
// its hidden prompt.
func (h *harness) join(mem *member, code string, extra ...string) {
	t := h.t
	t.Helper()
	master, slave, err := openPTY()
	if err != nil {
		t.Fatalf("a terminal for join: %v", err)
	}
	defer master.Close()
	args := append([]string{"join", "-label", mem.name, "-home", mem.home,
		"-url", h.aicrewdProxy.url, "-tls-trust-mode", "spki_sha256", "-tls-trust-value", h.aicrewdPin,
		"-aimem-hub", hubName, "-aimem-command", filepath.Join(h.bin, "aimem-timed"), "-client", "claude", "-json"}, extra...)
	cmd := exec.Command(filepath.Join(h.bin, "aicrew-agent"), args...)
	cmd.Env = mem.env
	cmd.Stdin = slave
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &lockedBuffer{b: &errb}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	slave.Close()
	go func() { // drain the terminal's output
		buf := make([]byte, 4096)
		for {
			if _, err := master.Read(buf); err != nil {
				return
			}
		}
	}()
	deadline := time.Now().Add(90 * time.Second)
	for !strings.Contains(cmd.Stderr.(*lockedBuffer).String(), "Invitation code: ") {
		if time.Now().After(deadline) {
			cmd.Process.Kill()
			t.Fatalf("%s's join showed no prompt:\nstdout: %s\nstderr: %s", mem.name, out.String(), cmd.Stderr.(*lockedBuffer).String())
		}
		time.Sleep(200 * time.Millisecond)
	}
	if _, err := master.Write([]byte(code + "\n")); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		// A blocked join exits 1 with its report; the report decides.
		if err != nil && !json.Valid(out.Bytes()) {
			t.Fatalf("join %s: %v\n%s\n%s", mem.name, err, out.String(), cmd.Stderr.(*lockedBuffer).String())
		}
	case <-time.After(3 * time.Minute):
		cmd.Process.Kill()
		t.Fatalf("join %s did not finish", mem.name)
	}
	var rep struct {
		Status   string `json:"status"`
		Reason   string `json:"reason"`
		AgentID  string `json:"agent_id"`
		Redeemed bool   `json:"redeemed"`
		Skills   *struct {
			Project   string   `json:"project"`
			Installed []string `json:"installed"`
			Opened    bool     `json:"opened"`
		} `json:"skills"`
		Check *struct {
			Status     string `json:"status"`
			Reason     string `json:"reason"`
			Components []struct {
				Name  string `json:"name"`
				State string `json:"state"`
			} `json:"components"`
		} `json:"check"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || !rep.Redeemed || rep.AgentID == "" {
		t.Fatalf("join %s did not redeem and link the home: %v %s", mem.name, err, out.String())
	}
	// The member's user holds no personal grant, so join got the skill only
	// inside the team's conversation: it opened one, installed the skill the
	// process pins from the hub for the team's project, and closed it.
	if rep.Skills == nil || !rep.Skills.Opened || rep.Skills.Project != projectID || len(rep.Skills.Installed) == 0 ||
		!strings.HasPrefix(rep.Skills.Installed[0], "installed "+skillName+" "+skillsVersion+" ") {
		t.Fatalf("join %s did not install the skills inside the team's conversation: %s", mem.name, out.String())
	}
	if _, err := os.Stat(filepath.Join(mem.home, ".claude", "skills", skillName, "SKILL.md")); err != nil {
		t.Fatalf("join %s: the skill is not in the home: %v", mem.name, err)
	}
	// The home is linked before join checks its dependencies and client
	// (1a81-5a). The run's client is a stand-in, not Claude Code, so a check
	// blocked on the client alone is expected; anything else is not, and a
	// skills reason never is.
	switch {
	case rep.Status == "ready" || rep.Status == "restart_required":
	case rep.Status == "blocked" && rep.Check != nil && strings.HasPrefix(rep.Check.Reason, "claude_") &&
		rep.Check.Reason != "claude_skills" && rep.Reason == rep.Check.Reason:
		for _, c := range rep.Check.Components {
			if c.Name == "aimem" && c.State != "supported" && c.State != "newer" && c.State != "unknown" {
				t.Fatalf("join %s: the check judged aimem %s: %s", mem.name, c.State, out.String())
			}
			if c.Name == "ai-skills" && c.State != "supported" && c.State != "newer" {
				t.Fatalf("join %s: the check judged the installed skills %s: %s", mem.name, c.State, out.String())
			}
		}
		mem.checkNote = "linked; the client check is blocked on the stand-in client (" + rep.Check.Reason + ")"
	default:
		t.Fatalf("join %s: %s", mem.name, out.String())
	}
	cfg := h.agentConfig(mem)
	mem.agentID, _ = cfg["agent_id"].(string)
	if mem.agentID == "" {
		t.Fatalf("%s's agent.json names no agent", mem.name)
	}
}

func (h *harness) agentConfig(mem *member) map[string]any {
	raw, err := os.ReadFile(filepath.Join(mem.home, "agent.json"))
	if err != nil {
		h.t.Fatal(err)
	}
	var f map[string]any
	if err := json.Unmarshal(raw, &f); err != nil {
		h.t.Fatal(err)
	}
	sec, _ := f["aicrew"].(map[string]any)
	if sec == nil {
		h.t.Fatalf("%s's agent.json has no aicrew section", mem.name)
	}
	return sec
}

// setClientCommand sets the launcher's client in the agent home's aicrew
// section (a documented field).
func (h *harness) setClientCommand(mem *member, path string) {
	file := filepath.Join(mem.home, "agent.json")
	raw, err := os.ReadFile(file)
	if err != nil {
		h.t.Fatal(err)
	}
	var f map[string]any
	if err := json.Unmarshal(raw, &f); err != nil {
		h.t.Fatal(err)
	}
	f["aicrew"].(map[string]any)["client_command"] = path
	out, _ := json.MarshalIndent(f, "", "  ")
	info, _ := os.Stat(file)
	if err := os.WriteFile(file, out, info.Mode().Perm()); err != nil {
		h.t.Fatal(err)
	}
}

// restartAicrewd starts aicrewd again on its store and configuration.
func (h *harness) restartAicrewd() {
	h.t.Helper()
	old := h.aicrewdProc
	old.stop(20 * time.Second)
	h.aicrewdProc = h.start("aicrewd", old.cmd.Env, old.cmd.Dir, old.cmd.Args...)
	h.aicrewdLog = h.aicrewdProc.log
	h.waitFor("aicrewd's listener", 30*time.Second, func() bool {
		resp, err := h.httpClient.Get(h.aicrewdURL + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
}

// The skill the process pins, and the release set the hub imports with it:
// laid out as an ai-skills release archive (one leading directory, VERSION
// at its root, skills/<name>/SKILL.md), beside its SHA256SUMS.
const (
	skillName     = "oh-code-review"
	skillsVersion = "1.43.0"
)

// importSkills writes the set's archive and SHA256SUMS and imports it on
// the hub's host as its administrator does.
func (h *harness) importSkills(host []string) {
	h.t.Helper()
	dir := h.mkdir(filepath.Join(h.root, "skills-set"))
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	top := "aiskills-" + skillsVersion + "/"
	for _, f := range []struct{ name, body string }{
		{top + "VERSION", skillsVersion + "\n"},
		{top + "skills/" + skillName + "/SKILL.md", "---\nname: " + skillName + "\ndescription: the e2e run's review skill\n---\n\n# Review\n"},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			h.t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			h.t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		h.t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		h.t.Fatal(err)
	}
	archive := filepath.Join(dir, "aiskills-"+skillsVersion+".tar.gz")
	sum := sha256.Sum256(buf.Bytes())
	if err := os.WriteFile(archive, buf.Bytes(), 0o644); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(hex.EncodeToString(sum[:])+"  "+filepath.Base(archive)+"\n"), 0o644); err != nil {
		h.t.Fatal(err)
	}
	h.must(host, nil, h.aimem(), "skills", "import", "--from-archive", archive)
}

// makeProcess commits a process set aimem accepts (a manifest and its
// handbook) to a repository of its own, sets processCommit and
// instructionHash from it, and points the hub host's git at it: aimem
// reads the set from processRepo when it selects it, and the hub host's
// own git configuration maps that URL to the repository, so the run needs
// no network.
func (h *harness) makeProcess() {
	h.t.Helper()
	h.processDir = h.mkdir(filepath.Join(h.root, "process"))
	if err := os.MkdirAll(filepath.Join(h.processDir, "process"), 0o755); err != nil {
		h.t.Fatal(err)
	}
	files := map[string]string{
		processManifest: "{\n  \"version\": 2,\n  \"handbook\": \"process/HANDBOOK.md\",\n  \"skills\": [{\"name\": \"" +
			skillName + "\", \"version\": \"" + skillsVersion + "\", \"source\": \"release\"}]\n}\n",
		"process/HANDBOOK.md": "# e2e process\n\nThe roles are coordinator, worker and independent.\n",
	}
	for p, body := range files {
		if err := os.WriteFile(filepath.Join(h.processDir, filepath.FromSlash(p)), []byte(body), 0o644); err != nil {
			h.t.Fatal(err)
		}
	}
	gitconfig := fmt.Sprintf("[url \"file://%s\"]\n\tinsteadOf = %s\n", filepath.ToSlash(h.processDir), processRepo)
	if err := os.WriteFile(filepath.Join(h.root, "hub", "home", ".gitconfig"), []byte(gitconfig), 0o644); err != nil {
		h.t.Fatal(err)
	}
	env := h.isolatedEnv(h.processDir)
	git := func(args ...string) string {
		return strings.TrimSpace(h.must(env, nil, append([]string{"git", "-C", h.processDir, "-c", "user.name=e2e",
			"-c", "user.email=e2e@example.test", "-c", "commit.gpgsign=false"}, args...)...))
	}
	git("init", "-q")
	git("add", "process")
	git("commit", "-q", "-m", "process")
	processCommit = git("rev-parse", "HEAD")
	instructionHash = h.processDigest(processCommit, processManifest)
}

// processDigest is the instruction digest of the process at commit, as a
// member computes it: sha256 of the manifest's exact bytes there.
func (h *harness) processDigest(commit, manifest string) string {
	h.t.Helper()
	out, err := exec.Command("git", "-C", h.processDir, "show", commit+":"+manifest).Output()
	if err != nil {
		h.t.Fatalf("read the manifest at %s: %v", commit, err)
	}
	sum := sha256.Sum256(out)
	return "sha256:" + hex.EncodeToString(sum[:])
}
