// Package forgeident keeps the hub's forge identities (task 01a27321-3c50):
// for each project, the account or GitHub App aicrewd's own forge reads
// use. The store holds an identity's public parts and the name of its
// secret's file; the secret lives in that file, in a private directory
// beside the store, and never in the store, its audit, a backup of the
// store, a log or an answer.
//
// The order of writes keeps one whole identity at every step: a set writes
// the new secret's file and syncs it, then commits the row that names it,
// then removes every file no row names; a remove commits the row's
// deletion, then removes the file. A file is read on every use and nothing
// is cached, so a replaced identity is used from the next request on, and
// a request that raced the replacement finds its file gone and answers
// unknown, never with a mix of two secrets.
package forgeident

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/privatefile"
	"github.com/BlackVS/aicrew/internal/redact"
	"github.com/BlackVS/aicrew/internal/store"
)

// DirName is the secrets' directory, beside the store's database.
const DirName = "forge-identities"

// The secrets' size limits. 12 KiB holds an RSA key of 4096 bits in PEM.
// Both fit the operator API's 16 KiB body when the secret needs no JSON
// escape, as a token's printable characters and a PEM key's do but for a
// quote and a backslash (two bytes each) and a PEM's line breaks; a secret
// whose escapes take it past the body's limit is refused by that limit.
const (
	MaxToken = 8 << 10
	MaxKey   = 12 << 10
)

// ErrUnknown is every token request that gives no token: the message says
// why, and names no secret.
var ErrUnknown = errors.New("forge identity unknown")

// ErrNotCompared is a set refused because one of aicrewd's own credential
// files could not be read to compare the secret with it. Nothing is
// written.
var ErrNotCompared = errors.New("the secret could not be compared with aicrewd's own credentials; nothing was set")

// ErrSecretLeft is a set or remove that committed but could not remove a
// secret file it replaced or removed: the committed change stands, and the
// file is removed at the next start.
var ErrSecretLeft = errors.New("a secret file was left behind and is removed at the next start of aicrewd")

// Dir is the secrets' directory for the store at storePath.
func Dir(storePath string) string { return filepath.Join(filepath.Dir(storePath), DirName) }

// Keeper sets, removes, shows and uses the identities.
type Keeper struct {
	dir    string
	st     *store.Store
	client *forge.Client
	now    func() time.Time
	remove func(string) error
	// own are aicrewd's own credential files: a secret equal to one of them
	// is refused.
	own []string
	// mu serializes sets, removes and sweeps, so a file's generation is the
	// one its row gets and a sweep never runs between a write and its
	// commit.
	mu sync.Mutex
}

// Open makes the directory private (creating it if needed), refuses one
// that is not, and removes every secret file no row of the store names: a
// set or remove an interruption left half done, or files a restored store
// no longer names.
func Open(ctx context.Context, storePath string, st *store.Store, client *forge.Client, own []string) (*Keeper, error) {
	dir := Dir(storePath)
	if err := privatefile.MakeDir(dir); err != nil {
		return nil, fmt.Errorf("forge identities' directory: %w", err)
	}
	if err := privatefile.CheckDir(dir); err != nil {
		return nil, fmt.Errorf("forge identities' directory: %w", err)
	}
	if client == nil {
		client = forge.NewClient()
	}
	k := &Keeper{dir: dir, st: st, client: client, now: time.Now, remove: os.Remove, own: own}
	if err := k.sweep(ctx); err != nil {
		return nil, err
	}
	return k, nil
}

// SetClock replaces the clock an app's JWT is signed at, for tests.
func (k *Keeper) SetClock(now func() time.Time) { k.now = now }

// SetOwn replaces aicrewd's own credential files, for tests of one that
// cannot be read.
func (k *Keeper) SetOwn(own []string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.own = own
}

// SetRemove replaces the function that removes a secret file, for tests of
// a removal that fails.
func (k *Keeper) SetRemove(remove func(string) error) { k.remove = remove }

// SetInput is a set: the public parts and the secret (a token, or an app's
// private key in PEM).
type SetInput struct {
	ProjectID      string
	Forge          string
	Host           string
	Kind           string
	Account        string
	AppID          int64
	InstallationID int64
	Secret         []byte
}

// Set checks the secret, writes it to a new file, records the identity and
// removes the file it replaces. A refusal is store.ErrInvalid and names
// what failed, never the secret, its length or a part of it; ErrNotCompared
// when an own credential file cannot be read. A set that committed but left
// the replaced file returns the identity with ErrSecretLeft.
func (k *Keeper) Set(ctx context.Context, op store.Caller, key string, in SetInput) (store.ForgeIdentity, error) {
	host, err := forge.NormalizeHost(in.Host)
	if err != nil {
		return store.ForgeIdentity{}, fmt.Errorf("%w: %v", store.ErrInvalid, err)
	}
	secret, err := checkSecret(in.Kind, in.Secret)
	if err != nil {
		return store.ForgeIdentity{}, err
	}
	switch own, err := k.ownCredential(secret); {
	case err != nil:
		return store.ForgeIdentity{}, ErrNotCompared
	case own:
		return store.ForgeIdentity{}, fmt.Errorf("%w: the secret is one of aicrewd's own credentials", store.ErrInvalid)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	gen := int64(1)
	if cur, err := k.st.ForgeIdentityOf(ctx, in.ProjectID); err == nil {
		gen = cur.Generation + 1
	} else if !errors.Is(err, store.ErrNotFound) {
		return store.ForgeIdentity{}, err
	}
	name, err := fileName(in.ProjectID, gen)
	if err != nil {
		return store.ForgeIdentity{}, err
	}
	path := filepath.Join(k.dir, name)
	if err := writeSecret(path, secret); err != nil {
		return store.ForgeIdentity{}, err
	}
	id, err := k.st.SetForgeIdentity(ctx, op, key, store.ForgeIdentityInput{ProjectID: in.ProjectID, Forge: in.Forge,
		Host: host, Kind: in.Kind, Account: in.Account, AppID: in.AppID, InstallationID: in.InstallationID, File: name})
	if err != nil {
		_ = os.Remove(path)
		return store.ForgeIdentity{}, err
	}
	if err := k.sweepLocked(ctx); err != nil {
		return id, ErrSecretLeft
	}
	return id, nil
}

// Remove deletes the project's identity, then its file. A removal that
// committed but left the file returns the identity with ErrSecretLeft.
func (k *Keeper) Remove(ctx context.Context, op store.Caller, key, projectID string) (store.ForgeIdentity, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	id, err := k.st.RemoveForgeIdentity(ctx, op, key, projectID)
	if err != nil {
		return id, err
	}
	if err := k.sweepLocked(ctx); err != nil {
		return id, ErrSecretLeft
	}
	return id, nil
}

// Status is an identity as show gives it: its public parts and the state
// of its secret's file, read without its content.
type Status struct {
	store.ForgeIdentity
	// Secret is "present", "missing" or why the file is not usable.
	Secret string
}

// Show lists the identities, or the one project's. Operator only.
func (k *Keeper) Show(ctx context.Context, op store.Caller, projectID string) ([]Status, error) {
	ids, err := k.st.ForgeIdentities(ctx, op, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]Status, 0, len(ids))
	for _, id := range ids {
		state := "present"
		switch err := k.checkFile(id.File); {
		case errors.Is(err, os.ErrNotExist):
			state = "missing"
		case err != nil:
			state = "not private"
		}
		out = append(out, Status{ForgeIdentity: id, Secret: state})
	}
	return out, nil
}

// ForgeToken is the token the project's identity gives for host: the token
// itself, or an app's installation token exchanged for this request alone.
// Any other answer is ErrUnknown with the reason. Nothing is cached, and
// no route reaches this.
func (k *Keeper) ForgeToken(ctx context.Context, projectID, host string) (forge.Kind, string, error) {
	u, err := k.Use(ctx, projectID, host)
	return u.Kind, u.Token, err
}

// Use is one use of a project's identity: the row read and the token it
// gave, so a caller judges the identity it used and not a later one.
type Use struct {
	Identity store.ForgeIdentity
	Kind     forge.Kind
	Token    string
}

// ErrNoIdentity is a project with no forge identity: the product merges
// nothing there. It is also ErrUnknown.
var ErrNoIdentity = errors.New("no forge identity is set")

// Use reads the project's identity and gives its token for host, as
// ForgeToken does, with the identity it read. Every failure is ErrUnknown,
// and a project with none is ErrNoIdentity too.
func (k *Keeper) Use(ctx context.Context, projectID, host string) (Use, error) {
	id, err := k.st.ForgeIdentityOf(ctx, projectID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return Use{}, fmt.Errorf("%w: %w for project %s", ErrUnknown, ErrNoIdentity, projectID)
	case err != nil:
		return Use{}, fmt.Errorf("%w: the forge identity of project %s cannot be read: %v", ErrUnknown, projectID, err)
	}
	if h, err := forge.NormalizeHost(host); err != nil || h != id.Host {
		return Use{}, fmt.Errorf("%w: the forge identity of project %s is for %s %s, not for %q", ErrUnknown,
			projectID, id.Forge, id.Host, host)
	}
	u := Use{Identity: id, Kind: forge.Kind(id.Forge)}
	switch id.Kind {
	case store.IdentityToken:
		b, err := k.readFile(id, MaxToken+2)
		if err != nil {
			return Use{}, err
		}
		line, _, _ := bytes.Cut(b, []byte("\n"))
		line = bytes.TrimSuffix(line, []byte("\r"))
		if len(line) > MaxToken {
			return Use{}, fmt.Errorf("%w: the forge identity of project %s: its secret file is too large", ErrUnknown, projectID)
		}
		if !printable(line) {
			return Use{}, fmt.Errorf("%w: the forge identity of project %s: its secret is malformed", ErrUnknown, projectID)
		}
		u.Token = string(line)
		return u, nil
	case store.IdentityApp:
		b, err := k.readFile(id, MaxKey)
		if err != nil {
			return Use{}, err
		}
		key, err := forge.ParseAppKey(b)
		if err != nil {
			return Use{}, fmt.Errorf("%w: the forge identity of project %s: its key is not an RSA private key of %d bits or more",
				ErrUnknown, projectID, forge.MinAppKeyBits)
		}
		jwt, err := forge.AppJWT(id.AppID, key, k.now())
		if err != nil {
			return Use{}, fmt.Errorf("%w: the forge identity of project %s: %v", ErrUnknown, projectID, err)
		}
		tok, err := k.client.InstallationToken(ctx, id.Host, jwt, id.InstallationID)
		if err != nil {
			return Use{}, fmt.Errorf("%w: %s", ErrUnknown, exchangeRefusal(err, id, jwt))
		}
		u.Token = tok
		return u, nil
	}
	return Use{}, fmt.Errorf("%w: the forge identity of project %s: its kind %q is not known to this aicrewd", ErrUnknown,
		projectID, id.Kind)
}

// Account is the account name under which the forge shows what id did: a
// token identity's account as the operator set it, and for an app the
// login the forge gives the app, read from the forge with the app's own
// key every time (an app may be renamed). Every failure is ErrUnknown.
func (k *Keeper) Account(ctx context.Context, id store.ForgeIdentity) (string, error) {
	switch id.Kind {
	case store.IdentityToken:
		return id.Account, nil
	case store.IdentityApp:
		b, err := k.readFile(id, MaxKey)
		if err != nil {
			return "", err
		}
		key, err := forge.ParseAppKey(b)
		if err != nil {
			return "", fmt.Errorf("%w: the forge identity of project %s: its key is not an RSA private key of %d bits or more",
				ErrUnknown, id.ProjectID, forge.MinAppKeyBits)
		}
		jwt, err := forge.AppJWT(id.AppID, key, k.now())
		if err != nil {
			return "", fmt.Errorf("%w: the forge identity of project %s: %v", ErrUnknown, id.ProjectID, err)
		}
		login, err := k.client.AppLogin(ctx, id.Host, jwt)
		if err != nil {
			return "", fmt.Errorf("%w: the hub's app %d's account was not read: %s", ErrUnknown, id.AppID, refusalText(err, jwt))
		}
		return login, nil
	}
	return "", fmt.Errorf("%w: the forge identity of project %s: its kind %q is not known to this aicrewd", ErrUnknown,
		id.ProjectID, id.Kind)
}

// exchangeRefusal words a failed exchange by the case the forge's answer
// is, as observed on GitHub on 2026-12-14 (aicrew task 01a2607b-34f3,
// observations O1 to O9). The forge's own message is never quoted: the
// status says the case. An error the client made itself, with no answer of
// the forge in it, is passed through the redaction.
func exchangeRefusal(err error, id store.ForgeIdentity, jwt string) string {
	var st *forge.StatusError
	switch {
	case errors.Is(err, forge.ErrNoToken):
		return "the forge's answer to the hub's token request carried no usable token"
	case errors.Is(err, forge.ErrUnreachable):
		return "the forge did not answer the hub's token request"
	case errors.Is(err, forge.ErrNotFound):
		return fmt.Sprintf("the forge knows no installation %d of the hub's app %d (404): it was uninstalled, or the ID is wrong",
			id.InstallationID, id.AppID)
	case errors.Is(err, forge.ErrForbidden):
		return "the forge refused the hub's installation token (403)"
	case errors.Is(err, forge.ErrRejected):
		return fmt.Sprintf("the forge refused the hub's app %d (401): its key or the app is no longer valid", id.AppID)
	case errors.As(err, &st) && st.Code >= 200 && st.Code < 300:
		return "the forge's answer to the hub's token request carried no usable token"
	case errors.As(err, &st):
		return fmt.Sprintf("the forge refused the hub's installation token (%d)", st.Code)
	}
	return "the hub's token request failed: " + refusalText(err, jwt)
}

// opaqueRun is a run of base64url characters long enough to be key or
// token material (a JWT's signature, or a part of one the forge's message
// was cut in) rather than a word of a message.
var opaqueRun = regexp.MustCompile(`[A-Za-z0-9_-]{64,}`)

// refusalText is a forge's refusal of an exchange without the JWT sent, its
// signature, the known token shapes and any opaque run.
func refusalText(err error, jwt string) string {
	return opaqueRun.ReplaceAllString(redact.Text(err.Error(), jwt, jwtSignature(jwt)), redact.Marker)
}

// jwtSignature is jwt's signature: with the header and the claims, which
// are no secret, it makes the JWT whole again, so an echo of it alone is
// redacted too.
func jwtSignature(jwt string) string {
	if i := strings.LastIndexByte(jwt, '.'); i >= 0 {
		return jwt[i+1:]
	}
	return ""
}

// checkSecret is the secret as its file holds it, or the reason it is
// refused.
func checkSecret(kind string, b []byte) ([]byte, error) {
	switch kind {
	case store.IdentityToken:
		t := bytes.TrimSuffix(bytes.TrimSuffix(b, []byte("\n")), []byte("\r"))
		switch {
		case len(bytes.TrimSpace(t)) == 0:
			return nil, fmt.Errorf("%w: the token is empty", store.ErrInvalid)
		case len(t) > MaxToken:
			return nil, fmt.Errorf("%w: the token is longer than %d bytes", store.ErrInvalid, MaxToken)
		case !printable(t):
			return nil, fmt.Errorf("%w: the token holds a space, a control character or a byte outside printable ASCII", store.ErrInvalid)
		}
		return append(append([]byte(nil), t...), '\n'), nil
	case store.IdentityApp:
		switch {
		case len(bytes.TrimSpace(b)) == 0:
			return nil, fmt.Errorf("%w: the key is empty", store.ErrInvalid)
		case len(b) > MaxKey:
			return nil, fmt.Errorf("%w: the key is longer than %d bytes", store.ErrInvalid, MaxKey)
		}
		if _, err := forge.ParseAppKey(b); err != nil {
			return nil, fmt.Errorf("%w: the key is not an RSA private key of %d bits or more in PEM", store.ErrInvalid, forge.MinAppKeyBits)
		}
		return append([]byte(nil), b...), nil
	}
	return nil, fmt.Errorf("%w: identity kind %q is not token or github-app", store.ErrInvalid, kind)
}

// printable is a non-empty run of printable ASCII without a space.
func printable(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	for _, c := range b {
		if c <= ' ' || c > '~' {
			return false
		}
	}
	return true
}

// ownCredential reports whether secret equals one of aicrewd's own
// credential files; an error when one that is configured cannot be read,
// so the comparison never passes for want of a read.
func (k *Keeper) ownCredential(secret []byte) (bool, error) {
	s := bytes.TrimSpace(secret)
	for _, p := range k.own {
		if p == "" {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return false, err
		}
		if bytes.Equal(bytes.TrimSpace(b), s) {
			return true, nil
		}
	}
	return false, nil
}

// fileName is a new secret file's name for the project's generation.
func fileName(projectID string, gen int64) (string, error) {
	var r [8]byte
	if _, err := rand.Read(r[:]); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(projectID))
	return hex.EncodeToString(sum[:8]) + "." + strconv.FormatInt(gen, 10) + "." + hex.EncodeToString(r[:]), nil
}

// writeSecret creates path, private from its creation, with b, and syncs
// it; a failure leaves no file.
func writeSecret(path string, b []byte) error {
	f, err := privatefile.Create(path)
	if err != nil {
		return fmt.Errorf("write the forge identity's secret: %w", err)
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("write the forge identity's secret: %w", err)
	}
	return nil
}

// errBadName is a row whose file name is not one this package writes (a
// newer writer, or an edit by hand): it is never joined to a path.
var errBadName = errors.New("the secret file's name is not one aicrewd writes")

// checkFile is nil for a private regular file, an error matching
// os.ErrNotExist for a missing one, or privatefile's reason.
func (k *Keeper) checkFile(name string) error {
	if !store.IdentityFilePattern.MatchString(name) {
		return errBadName
	}
	path := filepath.Join(k.dir, name)
	if _, err := os.Lstat(path); err != nil {
		return err
	}
	return privatefile.Check(path)
}

// readFile is the identity's secret file, at most limit bytes, or ErrUnknown
// with the file's state.
func (k *Keeper) readFile(id store.ForgeIdentity, limit int64) ([]byte, error) {
	what := "the forge identity of project " + id.ProjectID
	switch err := k.checkFile(id.File); {
	case errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("%w: %s: its secret file is missing", ErrUnknown, what)
	case errors.Is(err, errBadName):
		return nil, fmt.Errorf("%w: %s: %v", ErrUnknown, what, err)
	case err != nil:
		if _, serr := os.Lstat(filepath.Join(k.dir, id.File)); serr != nil {
			return nil, fmt.Errorf("%w: %s: its secret file cannot be read", ErrUnknown, what)
		}
		return nil, fmt.Errorf("%w: %s: its secret file is not private: %v", ErrUnknown, what, err)
	}
	f, err := os.Open(filepath.Join(k.dir, id.File))
	if err != nil {
		return nil, fmt.Errorf("%w: %s: its secret file cannot be read", ErrUnknown, what)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("%w: %s: its secret file cannot be read", ErrUnknown, what)
	case int64(len(b)) > limit:
		return nil, fmt.Errorf("%w: %s: its secret file is too large", ErrUnknown, what)
	case len(bytes.TrimSpace(b)) == 0:
		return nil, fmt.Errorf("%w: %s: its secret file is empty", ErrUnknown, what)
	}
	return b, nil
}

func (k *Keeper) sweep(ctx context.Context) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.sweepLocked(ctx)
}

// sweepLocked removes every secret file that no row names. Other entries
// of the directory are left alone.
func (k *Keeper) sweepLocked(ctx context.Context) error {
	named, err := k.st.ForgeIdentityFiles(ctx)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(k.dir)
	if err != nil {
		return fmt.Errorf("forge identities' directory: %w", err)
	}
	for _, e := range entries {
		if !store.IdentityFilePattern.MatchString(e.Name()) || named[e.Name()] || !e.Type().IsRegular() {
			continue
		}
		if err := k.remove(filepath.Join(k.dir, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove a replaced forge identity's secret: %w", err)
		}
	}
	return nil
}
