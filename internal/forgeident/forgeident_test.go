package forgeident

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"database/sql"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/privatefile"
	"github.com/BlackVS/aicrew/internal/privatefile/privatefiletest"
	"github.com/BlackVS/aicrew/internal/store"
)

const (
	project = "aicrew"
	host    = "git.example"
	token   = "glpat-forge-identity-under-test-0123"
)

var testNow = time.Unix(1_800_000_000, 0)

type env struct {
	t     *testing.T
	path  string
	st    *store.Store
	k     *Keeper
	op    store.Caller
	own   string
	n     int
	forge *forge.Client
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	own := filepath.Join(dir, "operator.token")
	f, err := privatefile.Create(own)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("aop_the-operators-own-credential-000\n")
	f.Close()
	op, _ := store.OperatorCaller("aicrew-operator")
	e := &env{t: t, path: filepath.Join(dir, "lib", "aicrew.db"), op: op, own: own}
	if err := os.MkdirAll(filepath.Dir(e.path), 0o700); err != nil {
		t.Fatal(err)
	}
	e.open()
	t.Cleanup(func() {
		if e.st != nil {
			e.st.Close()
		}
	})
	return e
}

// open opens the store and the keeper, as aicrewd's start does.
func (e *env) open() {
	e.t.Helper()
	st, err := store.Open(context.Background(), e.path)
	if err != nil {
		e.t.Fatal(err)
	}
	k, err := Open(context.Background(), e.path, st, e.forge, []string{e.own, ""})
	if err != nil {
		st.Close()
		e.t.Fatal(err)
	}
	e.st, e.k = st, k
}

func (e *env) close() {
	e.t.Helper()
	if err := e.st.Close(); err != nil {
		e.t.Fatal(err)
	}
	e.st, e.k = nil, nil
}

func (e *env) key() string { e.n++; return fmt.Sprintf("k-%d", e.n) }

func (e *env) set(in SetInput) (store.ForgeIdentity, error) {
	return e.k.Set(context.Background(), e.op, e.key(), in)
}

func tokenInput(secret string) SetInput {
	return SetInput{ProjectID: project, Forge: "gitlab", Host: host, Kind: store.IdentityToken, Account: "crew-bot",
		Secret: []byte(secret)}
}

func (e *env) files() []string {
	e.t.Helper()
	entries, err := os.ReadDir(Dir(e.path))
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, x := range entries {
		out = append(out, x.Name())
	}
	return out
}

func (e *env) token() (string, error) {
	_, tok, err := e.k.ForgeToken(context.Background(), project, host)
	return tok, err
}

func wantUnknown(t *testing.T, err error, reason string) {
	t.Helper()
	if !errors.Is(err, ErrUnknown) || !strings.Contains(err.Error(), reason) {
		t.Fatalf("%v, want unknown %q", err, reason)
	}
}

// A set token is the token a request gets, from its own private file; a
// replacement is used from the next request on and removes the old file;
// a removal answers unknown and removes the file.
func TestSetReplaceRemove(t *testing.T) {
	e := newEnv(t)
	_, err := e.token()
	wantUnknown(t, err, "no forge identity is set for project aicrew")

	id, err := e.set(tokenInput(token + "\n"))
	if err != nil || id.Generation != 1 || id.Host != host || id.Kind != store.IdentityToken {
		t.Fatalf("set: %+v, %v", id, err)
	}
	if err := privatefile.Check(filepath.Join(Dir(e.path), id.File)); err != nil {
		t.Fatalf("the secret file: %v", err)
	}
	if kind, tok, err := e.k.ForgeToken(context.Background(), project, "GIT.example:443"); err != nil || tok != token || kind != forge.GitLab {
		t.Fatalf("token: %s %q %v", kind, tok, err)
	}
	_, _, err = e.k.ForgeToken(context.Background(), project, "other.example")
	wantUnknown(t, err, "is for gitlab git.example, not for \"other.example\"")

	id2, err := e.set(tokenInput("glpat-the-replacement-token-0000000"))
	if err != nil || id2.Generation != 2 || id2.File == id.File {
		t.Fatalf("replace: %+v, %v", id2, err)
	}
	if tok, err := e.token(); err != nil || tok != "glpat-the-replacement-token-0000000" {
		t.Fatalf("after replace: %q %v", tok, err)
	}
	if got := e.files(); len(got) != 1 || got[0] != id2.File {
		t.Fatalf("files after replace: %v", got)
	}

	if _, err := e.k.Remove(context.Background(), e.op, e.key(), project); err != nil {
		t.Fatal(err)
	}
	_, err = e.token()
	wantUnknown(t, err, "no forge identity is set")
	if got := e.files(); len(got) != 0 {
		t.Fatalf("files after remove: %v", got)
	}
	if _, err := e.k.Remove(context.Background(), e.op, e.key(), project); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("remove twice: %v", err)
	}
}

// Every state of a token's file answers unknown with its reason.
func TestTokenFileStates(t *testing.T) {
	e := newEnv(t)
	id, err := e.set(tokenInput(token))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(Dir(e.path), id.File)
	rewrite := func(b []byte) {
		t.Helper()
		os.Remove(path)
		f, err := privatefile.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write(b)
		f.Close()
	}
	for _, c := range []struct {
		name    string
		content []byte
		reason  string
	}{
		{"empty", nil, "its secret file is empty"},
		{"whitespace", []byte(" \n\t\n"), "its secret file is empty"},
		{"too large", bytes.Repeat([]byte("a"), MaxToken+3), "its secret file is too large"},
		{"a space inside", []byte("glpat-a b\n"), "its secret is malformed"},
		{"a control character", []byte("glpat-a\x01b\n"), "its secret is malformed"},
		{"a leading blank line", []byte("\nglpat-abc\n"), "its secret is malformed"},
	} {
		rewrite(c.content)
		_, err := e.token()
		wantUnknown(t, err, c.reason)
		if strings.Contains(err.Error(), "glpat") {
			t.Fatalf("%s: the error quotes the file: %v", c.name, err)
		}
	}
	rewrite([]byte(token + "\r\nsecond line\n"))
	if tok, err := e.token(); err != nil || tok != token {
		t.Fatalf("first line: %q %v", tok, err)
	}
	if err := privatefiletest.Expose(path); err != nil {
		t.Fatal(err)
	}
	_, err = e.token()
	wantUnknown(t, err, "its secret file is not private")
	if st, _ := e.k.Show(context.Background(), e.op, ""); len(st) != 1 || st[0].Secret != "not private" {
		t.Fatalf("show: %+v", st)
	}
	os.Remove(path)
	_, err = e.token()
	wantUnknown(t, err, "its secret file is missing")
	if st, _ := e.k.Show(context.Background(), e.op, project); len(st) != 1 || st[0].Secret != "missing" {
		t.Fatalf("show: %+v", st)
	}
}

// A token line at the limit is the token; one byte over answers unknown,
// whatever the read's own allowance for a line's end.
func TestTokenLineLimit(t *testing.T) {
	e := newEnv(t)
	id, err := e.set(tokenInput(token))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(Dir(e.path), id.File)
	for _, c := range []struct {
		content string
		ok      bool
	}{
		{strings.Repeat("a", MaxToken), true},
		{strings.Repeat("a", MaxToken) + "\n", true},
		{strings.Repeat("a", MaxToken) + "\r\n", true},
		{strings.Repeat("a", MaxToken+1), false},
		{strings.Repeat("a", MaxToken+1) + "\n", false},
	} {
		os.Remove(path)
		f, err := privatefile.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(c.content)
		f.Close()
		tok, err := e.token()
		if c.ok && (err != nil || len(tok) != MaxToken) {
			t.Fatalf("%d bytes: %d, %v", len(c.content), len(tok), err)
		}
		if !c.ok {
			wantUnknown(t, err, "its secret file is too large")
		}
	}
}

// A set whose secret cannot be compared with one of aicrewd's own
// credential files (that file unreadable) is refused before anything is
// written.
func TestSetRefusedWhenOwnCredentialUnreadable(t *testing.T) {
	e := newEnv(t)
	if err := os.Remove(e.own); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(e.own, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := e.set(tokenInput(token)); !errors.Is(err, ErrNotCompared) {
		t.Fatalf("set: %v, want ErrNotCompared", err)
	}
	os.Remove(e.own)
	if _, err := e.set(tokenInput(token)); !errors.Is(err, ErrNotCompared) {
		t.Fatalf("set with the file gone: %v, want ErrNotCompared", err)
	}
	if got := e.files(); len(got) != 0 {
		t.Fatalf("files written: %v", got)
	}
	if ids, _ := e.st.ForgeIdentities(context.Background(), e.op, ""); len(ids) != 0 {
		t.Fatalf("identities: %+v", ids)
	}
}

// A replace or remove whose file deletion fails after the commit returns
// the committed identity with ErrSecretLeft; the file stays, and the next
// start removes it.
func TestSecretLeftAfterCommit(t *testing.T) {
	e := newEnv(t)
	first, err := e.set(tokenInput(token))
	if err != nil {
		t.Fatal(err)
	}
	e.k.SetRemove(func(string) error { return errors.New("disk refused") })
	second, err := e.set(tokenInput("glpat-the-replacement-token-0000000"))
	if !errors.Is(err, ErrSecretLeft) || second.Generation != 2 {
		t.Fatalf("replace: %+v, %v", second, err)
	}
	if tok, err := e.token(); err != nil || tok != "glpat-the-replacement-token-0000000" {
		t.Fatalf("the replacement stands: %q %v", tok, err)
	}
	removed, err := e.k.Remove(context.Background(), e.op, e.key(), project)
	if !errors.Is(err, ErrSecretLeft) || removed.File != second.File {
		t.Fatalf("remove: %+v, %v", removed, err)
	}
	_, err = e.token()
	wantUnknown(t, err, "no forge identity is set")
	if got := strings.Join(e.files(), ","); !strings.Contains(got, first.File) || !strings.Contains(got, second.File) {
		t.Fatalf("the files left: %s", got)
	}
	if _, err := e.k.Remove(context.Background(), e.op, e.key(), project); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("remove again: %v", err)
	}
	e.close()
	e.open()
	if got := e.files(); len(got) != 0 {
		t.Fatalf("after the start: %v", got)
	}
}

// The refusal text removes the exact JWT and its signature alone, apart
// from the shape rules: these inputs match no shape and no opaque run.
func TestRefusalTextExact(t *testing.T) {
	jwt := "hdr.claims.Sig-123"
	got := refusalText(errors.New("bad hdr.claims.Sig-123 and Sig-123 and hdr.claims"), jwt)
	if want := "bad [redacted] and [redacted] and hdr.claims"; got != want {
		t.Fatalf("refusal text: %q, want %q", got, want)
	}
}

// A set refuses a secret it cannot use, and writes nothing.
func TestSetRefusals(t *testing.T) {
	e := newEnv(t)
	key, _ := rsa.GenerateKey(rand.Reader, 1024)
	small := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	app := func(secret []byte) SetInput {
		return SetInput{ProjectID: project, Forge: "github", Host: "github.com", Kind: store.IdentityApp, AppID: 1,
			InstallationID: 2, Secret: secret}
	}
	cases := map[string]SetInput{
		"empty token":          tokenInput(""),
		"blank token":          tokenInput("  \n"),
		"token too long":       tokenInput(strings.Repeat("a", MaxToken+1)),
		"token with a space":   tokenInput("glpat-a b"),
		"token with a newline": tokenInput("glpat-a\nb"),
		"token with a tab":     tokenInput("glpat-a\tb"),
		"non-ascii token":      tokenInput("glpat-ä"),
		"operator's own":       tokenInput("aop_the-operators-own-credential-000"),
		"no account":           {ProjectID: project, Forge: "gitlab", Host: host, Kind: store.IdentityToken, Secret: []byte(token)},
		"bad project":          {ProjectID: "a/b", Forge: "gitlab", Host: host, Kind: store.IdentityToken, Account: "x", Secret: []byte(token)},
		"bad host":             {ProjectID: project, Forge: "gitlab", Host: "https://x/", Kind: store.IdentityToken, Account: "x", Secret: []byte(token)},
		"unknown forge":        {ProjectID: project, Forge: "bitbucket", Host: host, Kind: store.IdentityToken, Account: "x", Secret: []byte(token)},
		"unknown kind":         {ProjectID: project, Forge: "gitlab", Host: host, Kind: "oauth", Account: "x", Secret: []byte(token)},
		"empty key":            app(nil),
		"key not pem":          app([]byte("not a key")),
		"rsa 1024":             app(small),
		"key too long":         app(bytes.Repeat([]byte("a"), MaxKey+1)),
		"app on gitea":         {ProjectID: project, Forge: "gitea", Host: host, Kind: store.IdentityApp, AppID: 1, InstallationID: 2, Secret: appKeyPEM(t)},
		"app id 0":             {ProjectID: project, Forge: "github", Host: "github.com", Kind: store.IdentityApp, InstallationID: 2, Secret: appKeyPEM(t)},
		"installation id -1":   {ProjectID: project, Forge: "github", Host: "github.com", Kind: store.IdentityApp, AppID: 1, InstallationID: -1, Secret: appKeyPEM(t)},
	}
	for name, in := range cases {
		_, err := e.set(in)
		if !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("%s: %v, want invalid", name, err)
		}
		if len(in.Secret) > 4 && strings.Contains(err.Error(), string(in.Secret)) {
			t.Fatalf("%s: the refusal quotes the secret: %v", name, err)
		}
		if got := e.files(); len(got) != 0 {
			t.Fatalf("%s: files left: %v", name, got)
		}
	}
	if ids, _ := e.st.ForgeIdentities(context.Background(), e.op, ""); len(ids) != 0 {
		t.Fatalf("identities: %+v", ids)
	}
}

// Only the operator sets, removes or shows an identity.
func TestOperatorOnly(t *testing.T) {
	e := newEnv(t)
	agent, err := store.AgentCaller("agent-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.k.Set(context.Background(), agent, "k", tokenInput(token)); !errors.Is(err, store.ErrForbidden) {
		t.Fatalf("an agent's set: %v", err)
	}
	if got := e.files(); len(got) != 0 {
		t.Fatalf("an agent's set left %v", got)
	}
	if _, err := e.k.Show(context.Background(), agent, ""); !errors.Is(err, store.ErrForbidden) {
		t.Fatalf("an agent's show: %v", err)
	}
	if _, err := e.k.Remove(context.Background(), agent, "k", project); !errors.Is(err, store.ErrForbidden) {
		t.Fatalf("an agent's remove: %v", err)
	}
}

// No byte of a secret reaches the store: not its rows, audit or receipts,
// in the database or its write-ahead log.
func TestSecretNeverInTheStore(t *testing.T) {
	e := newEnv(t)
	pemKey := appKeyPEM(t)
	if _, err := e.set(tokenInput(token)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.set(SetInput{ProjectID: "other", Forge: "github", Host: "github.com", Kind: store.IdentityApp,
		AppID: 5, InstallationID: 6, Secret: pemKey}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.k.Remove(context.Background(), e.op, e.key(), "other"); err != nil {
		t.Fatal(err)
	}
	body := pemBody(pemKey)
	check := func(where string, b []byte) {
		t.Helper()
		for _, s := range []string{token, body[:40], body[len(body)-40:]} {
			if bytes.Contains(b, []byte(s)) {
				t.Fatalf("%s holds a secret", where)
			}
		}
	}
	for _, suffix := range []string{"", "-wal"} {
		if b, err := os.ReadFile(e.path + suffix); err == nil {
			check("aicrew.db"+suffix, b)
		}
	}
	e.close()
	db, err := sql.Open("sqlite", e.path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var audit string
	if err := db.QueryRow(`SELECT group_concat(input, '|') FROM audit WHERE operation LIKE 'forge_identity.%'`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(audit, `"project_id":"aicrew"`) {
		t.Fatalf("the audit does not record the sets: %s", audit)
	}
	check("the audit", []byte(audit))
	b, _ := os.ReadFile(e.path)
	check("aicrew.db after close", b)
}

// A store that moves back under the files (a restored backup, the
// installer's rollback) answers unknown for an identity whose file a later
// replacement removed, and the start removes the later file: an older
// secret is never read as current.
func TestRestoredStore(t *testing.T) {
	e := newEnv(t)
	first, err := e.set(tokenInput(token))
	if err != nil {
		t.Fatal(err)
	}
	e.close()
	backup := t.TempDir()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if b, err := os.ReadFile(e.path + suffix); err == nil {
			if err := os.WriteFile(filepath.Join(backup, "db"+suffix), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	e.open()
	second, err := e.set(tokenInput("glpat-the-later-token-000000000000"))
	if err != nil {
		t.Fatal(err)
	}
	e.close()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Remove(e.path + suffix)
		if b, err := os.ReadFile(filepath.Join(backup, "db"+suffix)); err == nil {
			if err := os.WriteFile(e.path+suffix, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	e.open()
	id, err := e.st.ForgeIdentityOf(context.Background(), project)
	if err != nil || id.File != first.File {
		t.Fatalf("the restored row: %+v, %v", id, err)
	}
	_, err = e.token()
	wantUnknown(t, err, "its secret file is missing")
	for _, f := range e.files() {
		if f == second.File {
			t.Fatal("the later file survived the start")
		}
	}
	if _, err := e.set(tokenInput(token)); err != nil {
		t.Fatal(err)
	}
	if tok, err := e.token(); err != nil || tok != token {
		t.Fatalf("set again: %q %v", tok, err)
	}
}

// The start removes the secret files no row names, and leaves every other
// entry of the directory.
func TestStartSweeps(t *testing.T) {
	e := newEnv(t)
	id, err := e.set(tokenInput(token))
	if err != nil {
		t.Fatal(err)
	}
	e.close()
	dir := Dir(e.path)
	orphan := "0123456789abcdef.3.fedcba9876543210"
	other := "notes.txt"
	for _, n := range []string{orphan, other} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e.open()
	got := strings.Join(e.files(), ",")
	if strings.Contains(got, orphan) || !strings.Contains(got, other) || !strings.Contains(got, id.File) {
		t.Fatalf("after the start: %s", got)
	}
}

// A row of a kind this build does not know answers unknown.
func TestUnknownKind(t *testing.T) {
	e := newEnv(t)
	if _, err := e.set(tokenInput(token)); err != nil {
		t.Fatal(err)
	}
	e.close()
	db, err := sql.Open("sqlite", e.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE forge_identities SET kind = 'future-kind'`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	e.open()
	_, err = e.token()
	wantUnknown(t, err, `its kind "future-kind" is not known to this aicrewd`)
}

func appKeyPEM(t *testing.T) []byte {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
}

// pemBody is the base64 of a PEM block, without its lines' breaks.
func pemBody(b []byte) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return strings.Join(lines[1:len(lines)-1], "")
}

// An app identity is exchanged for an installation token on each request,
// with a JWT signed by its key; a refusal answers unknown and names neither
// the JWT nor a token the forge echoes.
func TestAppIdentity(t *testing.T) {
	keyPEM := appKeyPEM(t)
	key, err := forge.ParseAppKey(keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	var mode string
	exchanges := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/app/installations/42/access_tokens" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		jwt := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		want, _ := forge.AppJWT(7, key, testNow)
		if jwt != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		exchanges++
		switch mode {
		case "cut-short":
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_`))
		case "echo":
			w.WriteHeader(http.StatusUnprocessableEntity)
			// The forge's message is cut at 300 bytes, so the secrets come
			// first: the token, a JWT's shape and the JWT sent, whose
			// signature is the part that is secret.
			sig := jwt[strings.LastIndex(jwt, ".")+1:]
			fmt.Fprintf(w, `{"message":"ghs_echoedinstallationtoken0 eyJabc.def.ghi %s %s"}`, sig, jwt)
		case "401", "403", "404":
			code, _ := strconv.Atoi(mode)
			w.WriteHeader(code)
			fmt.Fprintf(w, `{"message":"ghs_echoedinstallationtoken0 %s"}`, jwt)
		case "202":
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{}`))
		case "empty":
			w.WriteHeader(http.StatusCreated)
		case "not-json":
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`<html>ok</html>`))
		case "token-type":
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"token":12345}`))
		case "no-token":
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"expires_at":"2026-12-14T08:00:00Z"}`))
		default:
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_installation%d00000000"}`, exchanges)
		}
	}))
	defer srv.Close()
	forgeHost := strings.TrimPrefix(srv.URL, "https://")

	dir := t.TempDir()
	path := filepath.Join(dir, "aicrew.db")
	st, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	k, err := Open(context.Background(), path, st, &forge.Client{HTTP: srv.Client()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	k.SetClock(func() time.Time { return testNow })
	op, _ := store.OperatorCaller("aicrew-operator")
	if _, err := k.Set(context.Background(), op, "k1", SetInput{ProjectID: project, Forge: "github", Host: forgeHost,
		Kind: store.IdentityApp, AppID: 7, InstallationID: 42, Secret: keyPEM}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		kind, tok, err := k.ForgeToken(context.Background(), project, forgeHost)
		if err != nil || kind != forge.GitHub || tok != fmt.Sprintf("ghs_installation%d00000000", i) {
			t.Fatalf("request %d: %s %q %v", i, kind, tok, err)
		}
	}
	// A key file that no longer holds an RSA key of 2048 bits answers
	// unknown, and nothing is sent to the forge.
	ids, _ := st.ForgeIdentities(context.Background(), op, project)
	keyPath := filepath.Join(Dir(path), ids[0].File)
	os.Remove(keyPath)
	f, err := privatefile.Create(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("-----BEGIN RSA PRIVATE KEY-----\nAAAA\n-----END RSA PRIVATE KEY-----\n")
	f.Close()
	before := exchanges
	_, _, err = k.ForgeToken(context.Background(), project, forgeHost)
	wantUnknown(t, err, "its key is not an RSA private key of 2048 bits or more")
	if exchanges != before {
		t.Fatal("a broken key reached the forge")
	}
	os.Remove(keyPath)
	_, _, err = k.ForgeToken(context.Background(), project, forgeHost)
	wantUnknown(t, err, "its secret file is missing")
	if _, err := k.Set(context.Background(), op, "k2", SetInput{ProjectID: project, Forge: "github", Host: forgeHost,
		Kind: store.IdentityApp, AppID: 7, InstallationID: 42, Secret: keyPEM}); err != nil {
		t.Fatal(err)
	}

	mode = "echo"
	_, _, err = k.ForgeToken(context.Background(), project, forgeHost)
	wantUnknown(t, err, "the forge refused the hub's installation token (422)")
	jwt, _ := forge.AppJWT(7, key, testNow)
	sig := jwt[strings.LastIndex(jwt, ".")+1:]
	noSecret := func(err error) {
		t.Helper()
		for _, s := range []string{sig[:24], "ghs_echoedinstallationtoken0", "eyJabc.def.ghi"} {
			if strings.Contains(err.Error(), s) {
				t.Fatalf("the refusal quotes %q: %v", s, err)
			}
		}
	}
	noSecret(err)
	// Each case the forge's answer can be, worded by its status alone
	// (observed on GitHub: a wrong or uninstalled installation is 404).
	for _, c := range []struct{ mode, want string }{
		{"401", "the forge refused the hub's app 7 (401): its key or the app is no longer valid"},
		{"403", "the forge refused the hub's installation token (403)"},
		{"404", "the forge knows no installation 42 of the hub's app 7 (404): it was uninstalled, or the ID is wrong"},
		{"202", "the forge's answer to the hub's token request carried no usable token"},
		{"no-token", "the forge's answer to the hub's token request carried no usable token"},
		{"token-type", "the forge's answer to the hub's token request carried no usable token"},
		{"empty", "the forge's answer to the hub's token request carried no usable token"},
		{"not-json", "the forge's answer to the hub's token request carried no usable token"},
		{"cut-short", "the forge did not answer the hub's token request"},
	} {
		mode = c.mode
		_, _, err = k.ForgeToken(context.Background(), project, forgeHost)
		wantUnknown(t, err, c.want)
		if err.Error() != ErrUnknown.Error()+": "+c.want {
			t.Fatalf("%s: %v", c.mode, err)
		}
		noSecret(err)
	}
	srv.Close()
	_, _, err = k.ForgeToken(context.Background(), project, forgeHost)
	wantUnknown(t, err, "the forge did not answer the hub's token request")
}

// A request that read the row before a replacement finds that row's file
// gone and answers unknown: it never reads a mix of the two secrets.
func TestReplacedBetweenReadAndUse(t *testing.T) {
	e := newEnv(t)
	if _, err := e.set(tokenInput(token)); err != nil {
		t.Fatal(err)
	}
	old, err := e.st.ForgeIdentityOf(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.set(tokenInput("glpat-the-replacement-token-0000000")); err != nil {
		t.Fatal(err)
	}
	_, err = e.k.readFile(old, MaxToken+2)
	wantUnknown(t, err, "its secret file is missing")
}

// A row naming a file aicrewd does not write (a path, another shape) is
// never joined to a path: it answers unknown.
func TestRowWithForeignFileName(t *testing.T) {
	e := newEnv(t)
	if _, err := e.set(tokenInput(token)); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(filepath.Dir(Dir(e.path)), "outside.token")
	if err := os.WriteFile(outside, []byte("glpat-outside-the-directory-00000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.close()
	db, err := sql.Open("sqlite", e.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE forge_identities SET file = '../outside.token'`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	e.open()
	_, err = e.token()
	wantUnknown(t, err, "the secret file's name is not one aicrewd writes")
	if st, _ := e.k.Show(context.Background(), e.op, ""); len(st) != 1 || st[0].Secret != "not private" {
		t.Fatalf("show: %+v", st)
	}
}
