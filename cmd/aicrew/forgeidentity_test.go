package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/privatefile"
	"github.com/BlackVS/aicrew/internal/privatefile/privatefiletest"
	"github.com/BlackVS/aicrew/internal/server"
)

const fiSecret = "glpat-cli-test-secret-0123456789ab"

func forgeIdentity(t *testing.T, stdin *os.File, args ...string) (int, string, string) {
	t.Helper()
	var out, errs bytes.Buffer
	code := runForgeIdentity(context.Background(), args, stdin, &out, &errs)
	return code, out.String(), errs.String()
}

// set from an owner-only file and from a pipe, show and remove reach
// aicrewd; no output carries the secret back.
func TestForgeIdentityCommand(t *testing.T) {
	serve(t)
	secretFile := filepath.Join(t.TempDir(), "forge.token")
	f, err := privatefile.Create(secretFile)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(fiSecret + "\n")
	f.Close()
	base := []string{"set", "--project", "aicrew", "--forge", "gitlab", "--host", "git.example", "--kind", "token",
		"--account", "crew-bot"}
	code, out, errs := forgeIdentity(t, nil, append(base, "--secret-file", secretFile)...)
	var id opapi.ForgeIdentity
	if code != 0 || json.Unmarshal([]byte(out), &id) != nil || id.Generation != 1 || id.Secret != "present" {
		t.Fatalf("set from a file: %d %s %s", code, out, errs)
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() { w.WriteString(fiSecret + "-2\n"); w.Close() }()
	code, out2, errs := forgeIdentity(t, r, append(base, "--secret-file", "-")...)
	r.Close()
	if code != 0 || !strings.Contains(out2, `"generation": 2`) {
		t.Fatalf("set from a pipe: %d %s %s", code, out2, errs)
	}
	code, shown, errs := forgeIdentity(t, nil, "show")
	if code != 0 || !strings.Contains(shown, `"account": "crew-bot"`) {
		t.Fatalf("show: %d %s %s", code, shown, errs)
	}
	code, removed, errs := forgeIdentity(t, nil, "remove", "--project", "aicrew")
	if code != 0 {
		t.Fatalf("remove: %d %s", code, errs)
	}
	for _, s := range []string{out, out2, shown, removed} {
		if strings.Contains(s, fiSecret) {
			t.Fatalf("an output carries the secret: %s", s)
		}
	}
}

// The secret is never taken from an argument, a file others can read, or
// past its bound; usage errors exit 2 before anything is read.
func TestForgeIdentityRefusals(t *testing.T) {
	t.Setenv("AICREW_URL", "")
	exposed := filepath.Join(t.TempDir(), "exposed.token")
	os.WriteFile(exposed, []byte(fiSecret), 0o644)
	if err := privatefiletest.Expose(exposed); err != nil {
		t.Fatal(err)
	}
	base := []string{"set", "--project", "aicrew", "--forge", "gitlab", "--host", "git.example", "--kind", "token",
		"--account", "crew-bot"}
	if code, _, errs := forgeIdentity(t, nil, append(base, "--secret-file", exposed)...); code != 1 ||
		!strings.Contains(errs, "aicrew: the secret file: ") || strings.Contains(errs, fiSecret) {
		t.Fatalf("an exposed file: %d %s", code, errs)
	}
	// The same file redirected to standard input is refused too: no check
	// would see its privacy there.
	redirected, err := os.Open(exposed)
	if err != nil {
		t.Fatal(err)
	}
	defer redirected.Close()
	if code, _, errs := forgeIdentity(t, redirected, append(base, "--secret-file", "-")...); code != 1 ||
		!strings.Contains(errs, errStdinNotPipe.Error()) {
		t.Fatalf("a redirected file: %d %s", code, errs)
	}
	big := filepath.Join(t.TempDir(), "big.token")
	f, _ := privatefile.Create(big)
	f.Write(bytes.Repeat([]byte("a"), maxSecretRead+1))
	f.Close()
	if code, _, errs := forgeIdentity(t, nil, append(base, "--secret-file", big)...); code != 1 ||
		!strings.Contains(errs, "longer than") {
		t.Fatalf("an oversize file: %d %s", code, errs)
	}
	for name, args := range map[string][]string{
		"no secret file":         base,
		"secret as argument":     append(base, "--secret", fiSecret),
		"token without account":  {"set", "--project", "p", "--forge", "gitlab", "--host", "h", "--kind", "token", "--secret-file", "-"},
		"app without ids":        {"set", "--project", "p", "--forge", "github", "--host", "h", "--kind", "github-app", "--secret-file", "-"},
		"app with account":       {"set", "--project", "p", "--forge", "github", "--host", "h", "--kind", "github-app", "--app-id", "1", "--installation-id", "2", "--account", "a", "--secret-file", "-"},
		"unknown kind":           {"set", "--project", "p", "--forge", "github", "--host", "h", "--kind", "oauth", "--secret-file", "-"},
		"remove without project": {"remove"},
		"unknown verb":           {"rotate"},
	} {
		if code, _, _ := forgeIdentity(t, nil, args...); code != 2 {
			t.Fatalf("%s: exit %d, want 2", name, code)
		}
	}
}

// A set or remove whose replaced or removed file could not be deleted
// prints so on standard error and exits 1; the change stands, and a
// repeat is harmless.
func TestForgeIdentitySecretLeft(t *testing.T) {
	serve(t, func(s *server.Server) {
		s.ForgeIdentities().SetRemove(func(string) error { return errors.New("disk refused") })
	})
	secretFile := filepath.Join(t.TempDir(), "forge.token")
	f, err := privatefile.Create(secretFile)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(fiSecret + "\n")
	f.Close()
	set := []string{"set", "--project", "aicrew", "--forge", "gitlab", "--host", "git.example", "--kind", "token",
		"--account", "crew-bot", "--secret-file", secretFile}
	if code, _, errs := forgeIdentity(t, nil, set...); code != 0 {
		t.Fatalf("first set: %d %s", code, errs)
	}
	const left = "aicrew: a secret file was left behind and is removed at the next start of aicrewd"
	code, out, errs := forgeIdentity(t, nil, set...)
	if code != 1 || !strings.Contains(errs, left) || !strings.Contains(out, `"generation": 2`) {
		t.Fatalf("replace: %d %s %s", code, out, errs)
	}
	code, out, errs = forgeIdentity(t, nil, "remove", "--project", "aicrew")
	if code != 1 || !strings.Contains(errs, left) || !strings.Contains(out, `"project_id": "aicrew"`) {
		t.Fatalf("remove: %d %s %s", code, out, errs)
	}
	if code, _, errs := forgeIdentity(t, nil, "remove", "--project", "aicrew"); code != 1 || !strings.Contains(errs, "no forge identity") {
		t.Fatalf("remove again: %d %s", code, errs)
	}
}

// A secret typed at a terminal is refused: standard input that is a
// character device is never read.
func TestForgeIdentityRefusesTerminal(t *testing.T) {
	dev := os.DevNull
	f, err := os.Open(dev)
	if err != nil {
		t.Skip(err)
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || info.Mode()&os.ModeCharDevice == 0 {
		t.Skipf("%s is not a character device here", dev)
	}
	if _, err := readSecret("-", f); err != errTerminal {
		t.Fatalf("a character device: %v", err)
	}
}
