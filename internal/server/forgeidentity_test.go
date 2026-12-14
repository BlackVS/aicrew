package server

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

// The operator sets, shows and removes a forge identity over the operator
// API; no answer, log line or audit record carries the secret back, and an
// architect's credential is refused on every one of its routes.
func TestForgeIdentityRoutes(t *testing.T) {
	e := setupAPI(t)
	const secret = "glpat-route-test-secret-0123456789"
	set := opapi.ForgeIdentitySetRequest{ProjectID: "aicrew", Forge: "gitlab", Host: "Git.Example", Kind: "token",
		Account: "crew-bot", Secret: secret}

	op, _ := store.OperatorCaller("op-test")
	_, arch, err := e.store.IssueArchitectCredential(context.Background(), op, "arch-key", "architect")
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range []struct {
		method, path string
		body         any
	}{{http.MethodPost, opapi.ForgeIdentitySetPath, set}, {http.MethodGet, opapi.ForgeIdentitiesPath, nil},
		{http.MethodPost, opapi.ForgeIdentityRemovePath, opapi.ForgeIdentityRemoveRequest{ProjectID: "aicrew"}}} {
		adminRefused(t, e.admin(t, rt.method, rt.path, arch, rt.body, nil), http.StatusUnauthorized, opapi.CodeUnauthorized)
	}

	var id opapi.ForgeIdentity
	got := e.admin(t, http.MethodPost, opapi.ForgeIdentitySetPath, e.opToken, set, &id)
	if got.status != http.StatusOK || id.Host != "git.example" || id.Generation != 1 || id.Secret != "present" {
		t.Fatalf("set: %d %s", got.status, got.raw)
	}
	var ids []opapi.ForgeIdentity
	shown := e.admin(t, http.MethodGet, opapi.ForgeIdentitiesPath+"?project=aicrew", e.opToken, nil, &ids)
	if shown.status != http.StatusOK || len(ids) != 1 || ids[0].Account != "crew-bot" || ids[0].Secret != "present" {
		t.Fatalf("show: %d %s", shown.status, shown.raw)
	}
	if _, tok, err := e.srv.ForgeIdentities().ForgeToken(context.Background(), "aicrew", "git.example"); err != nil || tok != secret {
		t.Fatalf("the hub's own use: %v", err)
	}
	bad := set
	bad.Secret = "glpat-a b-" + secret
	refused := e.admin(t, http.MethodPost, opapi.ForgeIdentitySetPath, e.opToken, bad, nil)
	adminRefused(t, refused, http.StatusBadRequest, opapi.CodeInvalid)
	// A token at its limit fits the operator API's body.
	long := set
	long.Secret = "glpat-" + strings.Repeat("a", 8<<10-6)
	if got := e.admin(t, http.MethodPost, opapi.ForgeIdentitySetPath, e.opToken, long, nil); got.status != http.StatusOK {
		t.Fatalf("a token at its limit: %d %s", got.status, got.raw)
	}
	removed := e.admin(t, http.MethodPost, opapi.ForgeIdentityRemovePath, e.opToken,
		opapi.ForgeIdentityRemoveRequest{ProjectID: "aicrew"}, &id)
	if removed.status != http.StatusOK || id.ProjectID != "aicrew" {
		t.Fatalf("remove: %d %s", removed.status, removed.raw)
	}
	for where, text := range map[string]string{"set": got.raw, "show": shown.raw, "refusal": refused.raw,
		"remove": removed.raw, "logs": e.logs.String()} {
		if strings.Contains(text, secret) {
			t.Fatalf("the %s carries the secret: %s", where, text)
		}
	}
	if !strings.Contains(e.logs.String(), "forge_identity.set") {
		t.Fatal("the set is not logged")
	}
}

// A remove whose file deletion fails after the commit answers 200 with the
// public parts and the note, and logs its own outcome; no path is shown.
func TestForgeIdentityRouteSecretLeft(t *testing.T) {
	e := setupAPI(t)
	set := opapi.ForgeIdentitySetRequest{ProjectID: "aicrew", Forge: "gitlab", Host: "git.example", Kind: "token",
		Account: "crew-bot", Secret: "glpat-route-left-secret-0123456789"}
	if got := e.admin(t, http.MethodPost, opapi.ForgeIdentitySetPath, e.opToken, set, nil); got.status != http.StatusOK {
		t.Fatalf("set: %d %s", got.status, got.raw)
	}
	e.srv.ForgeIdentities().SetRemove(func(string) error { return errors.New("disk refused") })
	var id opapi.ForgeIdentity
	got := e.admin(t, http.MethodPost, opapi.ForgeIdentityRemovePath, e.opToken,
		opapi.ForgeIdentityRemoveRequest{ProjectID: "aicrew"}, &id)
	if got.status != http.StatusOK || id.ProjectID != "aicrew" || !strings.Contains(id.Note, "removed at the next start") ||
		strings.Contains(got.raw, "forge-identities") {
		t.Fatalf("remove: %d %s", got.status, got.raw)
	}
	if !strings.Contains(e.logs.String(), "removed_secret_left") {
		t.Fatal("the outcome is not logged")
	}
}

// A set refused because an own credential file cannot be read answers 500
// with the fixed sentence, and its log line carries no reference: the
// project ID it was sent with was never validated.
func TestForgeIdentityRouteNotCompared(t *testing.T) {
	e := setupAPI(t)
	e.srv.ForgeIdentities().SetOwn([]string{filepath.Join(t.TempDir(), "gone")})
	set := opapi.ForgeIdentitySetRequest{ProjectID: "bad project", Forge: "gitlab", Host: "git.example", Kind: "token",
		Account: "crew-bot", Secret: "glpat-route-not-compared-0123456789"}
	got := e.admin(t, http.MethodPost, opapi.ForgeIdentitySetPath, e.opToken, set, nil)
	if got.status != http.StatusInternalServerError || !strings.Contains(got.raw, "could not be compared") {
		t.Fatalf("set: %d %s", got.status, got.raw)
	}
	if logs := e.logs.String(); !strings.Contains(logs, "forge_identity.set") || strings.Contains(logs, "bad project") {
		t.Fatalf("the log line: %s", logs)
	}
}
