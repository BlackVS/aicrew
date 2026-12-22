package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// A member's hub name (docs/CREW-CONTRACT.md, "A member's hub name"). After
// each entry and resume the launcher asks aicrewd once to ensure the hub
// name of its membership, and then, when the home's managed settings deny a
// turn the key files, makes the name's key and binds the home to it with
// the home's own aimem. Nothing here stops the launcher or starts a turn:
// every failure is logged, and the client starts as it would without it.

const teamNamePath = "/v1/crew/team-name"

// The deny rules that guard the hub name's key files: a turn may neither
// read nor edit anything under the home's aimem/names. The key and the
// binding are made only when the home's .claude/settings.json holds both.
const (
	NameKeyDenyRead = "Read(/aimem/names/**)"
	NameKeyDenyEdit = "Edit(/aimem/names/**)"
)

// NameKeyDenyRules are the two rules, in the order the settings write them.
func NameKeyDenyRules() []string { return []string{NameKeyDenyRead, NameKeyDenyEdit} }

// TeamName is aicrewd's answer to an ensure.
type TeamName struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	State   string `json:"state"`
	Created bool   `json:"created"`
}

// teamNamer ensures the hub name of a session's membership.
type teamNamer interface {
	TeamName(ctx context.Context, token, client string) (TeamName, error)
}

// TeamName asks aicrewd once to ensure the hub name of the token's
// membership for client.
func (c *Crew) TeamName(ctx context.Context, token, client string) (TeamName, error) {
	body, err := json.Marshal(map[string]string{"client": client})
	if err != nil {
		return TeamName{}, err
	}
	var out TeamName
	if err := c.do(ctx, http.MethodPost, teamNamePath, "application/json", "", token, body, &out); err != nil {
		return TeamName{}, err
	}
	return out, nil
}

// HubNames is the home's aimem's owner commands for a hub name. Every
// command runs with the home's aimem state and its stored hub user token.
type HubNames interface {
	// HubNameShow prints the name as `aimem names hub show` does.
	HubNameShow(ctx context.Context, name string) (string, error)
	// HubNameKey makes a new key for the name into keyFile.
	HubNameKey(ctx context.Context, name, keyFile string) error
	// HubNameBind binds the checkout dir to the hub name with keyFile.
	HubNameBind(ctx context.Context, name, keyFile, dir string) error
}

func (a ExecAimem) namesHubArgs() []string {
	if a.Hub == "" {
		return nil
	}
	return []string{"--hub", a.Hub}
}

func (a ExecAimem) HubNameShow(ctx context.Context, name string) (string, error) {
	args := append(append([]string{"names", "hub", "show"}, a.namesHubArgs()...), name)
	return a.run(ctx, "", args...)
}

func (a ExecAimem) HubNameKey(ctx context.Context, name, keyFile string) error {
	args := append(append([]string{"names", "hub", "key"}, a.namesHubArgs()...), "--key-file", keyFile, name)
	_, err := a.run(ctx, "", args...)
	return err
}

func (a ExecAimem) HubNameBind(ctx context.Context, name, keyFile, dir string) error {
	args := append(append([]string{"names", "bind"}, a.namesHubArgs()...), "--key-file", keyFile, "--dir", dir, "hub:"+name)
	_, err := a.run(ctx, "", args...)
	return err
}

// NameKeyFile is aicrew's path of the hub name's key file in the home,
// under the aimem/names the deny rules cover.
func NameKeyFile(home, name string) string {
	return filepath.Join(home, "aimem", "names", "aicrew", name+".key")
}

// validHubName is aimem's rule for a name (msgstore's ValidName): 1 to 64
// lowercase letters, digits, '-' and '.', starting with a letter or a
// digit. A name aicrewd answers is used as a file name only when it holds.
var validHubName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`)

// The refusals after which the member goes on without a hub name, said
// once per run: the hub cannot ensure names, aicrewd holds no credential
// for it, or an older aicrewd has no route (or the team no hub profile).
var nameUnavailable = []string{"team_names_unsupported", "team_names_no_credential", "not_found"}

// olderCrewNextAction is the step for an aicrewd that has no ensure route,
// which says none itself.
const olderCrewNextAction = "The operator upgrades aicrewd to this member's aicrew release, which has the hub-name route."

// The codes the record carries for an outcome without a refusal's own.
const (
	codeNoAnswer    = "no_answer"    // aicrewd did not answer, or not in time
	codeInvalidName = "invalid_name" // aicrewd answered a name that is not one
)

// retryNextAction is the step for an outcome that names none.
const retryNextAction = "the next start or resume ensures it again"

// codeOfStatus is the recorded code of an answer that held no code of its
// own: its HTTP status, or no_answer when there was none.
func codeOfStatus(status int) string {
	if status == 0 {
		return codeNoAnswer
	}
	return fmt.Sprintf("http_%d", status)
}

// ensureName ensures the session's hub name, then makes its key and
// binding under the guard. It logs every outcome, records it in the home
// (SaveHubNameRecord) and returns it; ok is false when no ensure was asked.
// The start goes on whatever happens here.
func (e *Engine) ensureName(ctx context.Context) (rec HubNameRecord, ok bool) {
	if e.NameClient == "" {
		return HubNameRecord{}, false
	}
	n, isNamer := e.Crew.(teamNamer)
	if !isNamer {
		return HubNameRecord{}, false
	}
	rec = HubNameRecord{At: e.now()}
	defer func() {
		rec = rec.bounded()
		if err := SaveHubNameRecord(e.Cfg.Home, rec); err != nil {
			e.Log.Warn("the hub name's outcome was not recorded for check", "reason", err.Error())
		}
	}()
	tn, err := n.TeamName(ctx, e.stepToken(), e.NameClient)
	if err != nil {
		rec.Code, rec.NextAction = e.nameRefused(err)
		return rec, true
	}
	if !validHubName.MatchString(tn.Name) {
		e.Log.Warn("the hub name was not ensured: aicrewd answered a name that is not one")
		rec.Code, rec.NextAction = codeInvalidName, retryNextAction
		return rec, true
	}
	e.Log.Info("the hub name is ensured", "name", tn.Name, "address", tn.Address, "created", tn.Created)
	rec.Name, rec.Address = tn.Name, tn.Address
	e.keyAndBind(ctx, tn.Name, &rec)
	return rec, true
}

// now is the engine's clock, time.Now when a test set none.
func (e *Engine) now() time.Time {
	if e.Now == nil {
		return time.Now()
	}
	return e.Now()
}

// nameRefused logs a refused ensure and returns its code and next action.
// A code that is blank, or that the record's bound would change, is none of
// aicrewd's and is replaced by the answer's status: the record is read again
// by its code, so a cleaned one could pass for a definitive refusal.
func (e *Engine) nameRefused(err error) (code, next string) {
	var r *Refusal
	if !errors.As(err, &r) {
		e.Log.Warn("the hub name was not ensured; the next start or resume ensures it again", "reason", reason(err))
		var t *TransportError
		if errors.As(err, &t) {
			return codeOfStatus(t.Status), retryNextAction
		}
		return codeNoAnswer, retryNextAction
	}
	next = r.NextAction
	if strings.TrimSpace(r.Code) == "" || oneLine(r.Code, maxRecordText) != r.Code {
		if strings.TrimSpace(oneLine(next, maxRecordText)) == "" {
			next = retryNextAction
		}
		code = codeOfStatus(r.Status)
		e.Log.Warn("the hub name was not ensured: aicrewd's refusal has no usable code", "code", code, "next_action", next)
		return code, next
	}
	if slices.Contains(nameUnavailable, r.Code) {
		if r.Code == "not_found" && next == "" {
			// An aicrewd from before the route answers a bare not_found.
			next = olderCrewNextAction
		}
		e.once("name-unavailable", func() {
			e.Log.Warn("the member goes on without a hub name", "code", r.Code, "next_action", next)
		})
		return r.Code, next
	}
	e.Log.Warn("the hub name was not ensured", "code", r.Code, "next_action", r.NextAction)
	return r.Code, next
}

// once runs f the first time key is seen in this run.
func (e *Engine) once(key string, f func()) {
	if e.said == nil {
		e.said = map[string]bool{}
	}
	if !e.said[key] {
		e.said[key] = true
		f()
	}
}

// The states of the guard's inputs (the description of task R4, "The key
// and binding guard: its table").
const (
	statePresent    = "present"
	stateAbsent     = "absent"
	stateUnreadable = "unreadable"

	keyStateKeyed    = "keyed"
	keyStateNotKeyed = "not keyed"
	keyStateUnknown  = "unknown"
)

// maxSettings bounds the managed settings file the guard reads.
const maxSettings = 64 << 10

// denyRuleState reads D: whether the home's .claude/settings.json denies
// both NameKeyDenyRules. why says what made it unreadable.
func denyRuleState(home string) (state, why string) {
	f, err := os.Open(filepath.Join(home, ".claude", "settings.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return stateAbsent, ""
	}
	if err != nil {
		return stateUnreadable, "it could not be opened"
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxSettings+1))
	switch {
	case err != nil:
		return stateUnreadable, "it could not be read"
	case len(raw) > maxSettings:
		return stateUnreadable, "it is larger than 64 KiB"
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return stateUnreadable, "it is not a JSON object"
	}
	permsRaw, ok := doc["permissions"]
	if !ok {
		return stateAbsent, ""
	}
	var perms map[string]json.RawMessage
	if json.Unmarshal(permsRaw, &perms) != nil || perms == nil {
		return stateUnreadable, "its permissions are not an object"
	}
	denyRaw, ok := perms["deny"]
	if !ok {
		return stateAbsent, ""
	}
	// Each element is decoded on its own: a null decodes into a string as
	// "" with no error, and an element that is not a non-empty string is
	// one whose effect on the client's rules is not known.
	var elems []json.RawMessage
	if json.Unmarshal(denyRaw, &elems) != nil || elems == nil {
		return stateUnreadable, "its permissions.deny is not a list of strings"
	}
	deny := make([]string, 0, len(elems))
	for _, el := range elems {
		var r string
		if bytes.Equal(bytes.TrimSpace(el), []byte("null")) || json.Unmarshal(el, &r) != nil || r == "" {
			return stateUnreadable, "its permissions.deny holds an element that is not a non-empty string"
		}
		deny = append(deny, r)
	}
	for _, r := range NameKeyDenyRules() {
		if !slices.Contains(deny, r) {
			return stateAbsent, ""
		}
	}
	return statePresent, ""
}

// keyFileState reads K: present only for a regular file, never a link or a
// directory.
func keyFileState(path string) string {
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return stateAbsent
	case err != nil || !fi.Mode().IsRegular():
		return stateUnreadable
	}
	return statePresent
}

// keyLine is the one key line `aimem names hub show` prints (aimem
// v0.28.0, cmd/aimem/names_hub.go): a key's generation, none or revoked.
var keyLine = regexp.MustCompile(`^  key:     (gen [1-9][0-9]*|none|revoked)$`)

// hubKeyState reads H from show's output: keyed, not keyed, or unknown for
// anything else (no key line, more than one, another spelling).
func hubKeyState(out string) string {
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimLeft(l, " \t"), "key:") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 {
		return keyStateUnknown
	}
	m := keyLine.FindStringSubmatch(lines[0])
	switch {
	case m == nil:
		return keyStateUnknown
	case strings.HasPrefix(m[1], "gen "):
		return keyStateKeyed
	}
	return keyStateNotKeyed
}

// keyAndBind makes the name's key and binding under the guard. A key is
// replaced only when the file is absent or the hub says exactly that the
// name has no key; never on a guess.
func (e *Engine) keyAndBind(ctx context.Context, name string, rec *HubNameRecord) {
	if e.NameClient != "claude" {
		rec.Key = keyNotClient
		e.once("key-client", func() {
			e.Log.Info("no key or binding for the hub name: the home's deny rules do not bind this client's tools",
				"client", e.NameClient)
		})
		return
	}
	if e.Names == nil {
		rec.Key, rec.KeyDetail = keyWaiting, "this aimem makes no key"
		return
	}
	home, err := filepath.Abs(e.Cfg.Home)
	if err != nil {
		home = e.Cfg.Home
	}
	switch d, why := denyRuleState(home); d {
	case stateAbsent:
		rec.Key, rec.KeyDetail = keyWaiting, "the home's deny rule for the key files is absent"
		e.once("deny-absent", func() {
			e.Log.Info("the hub name's key and binding wait for the home's deny rule (written by a later `aicrew-agent join`)")
		})
		return
	case stateUnreadable:
		rec.Key, rec.KeyDetail = keyWaiting, "the home's .claude/settings.json cannot be read: "+why
		e.once("deny-unreadable", func() {
			e.Log.Warn("the hub name's key and binding wait: the home's .claude/settings.json cannot be read", "reason", why)
		})
		return
	}
	k := NameKeyFile(home, name)
	makeKey := false
	switch keyFileState(k) {
	case stateUnreadable:
		e.Log.Warn("the hub name's key file is not a regular file; no key or binding was made", "path", k)
		rec.Key, rec.KeyDetail = keyNotRegular, k
		return
	case stateAbsent:
		makeKey = true
	default:
		out, err := e.Names.HubNameShow(ctx, name)
		h := keyStateUnknown
		if err == nil {
			h = hubKeyState(out)
		}
		switch h {
		case keyStateKeyed:
			e.Log.Info("the hub holds the hub name's key; it is kept", "name", name)
		case keyStateNotKeyed:
			e.Log.Info("the hub holds no key for the hub name; a new key is made", "name", name)
			makeKey = true
		case keyStateUnknown:
			e.Log.Warn("the hub name's key could not be checked; it is kept", "name", name)
			rec.KeyDetail = "the hub's key state could not be read"
		}
	}
	if makeKey {
		if err := os.MkdirAll(filepath.Dir(k), 0o700); err != nil {
			e.Log.Warn("the hub name's key was not made", "path", k, "reason", err.Error())
			rec.Key, rec.KeyDetail = keyFailed, err.Error()
			return
		}
		if err := e.Names.HubNameKey(ctx, name, k); err != nil {
			e.Log.Warn("the hub name's key was not made", "path", k, "reason", err.Error())
			rec.Key, rec.KeyDetail = keyFailed, err.Error()
			return
		}
		e.Log.Info("the hub name's key is made", "name", name, "path", k)
		rec.Key = keyMade
	} else {
		rec.Key = keyKept
	}
	if err := e.Names.HubNameBind(ctx, name, k, home); err != nil {
		e.Log.Warn("the home is not bound to its hub name", "name", name, "reason", err.Error())
		rec.BindError = err.Error()
		return
	}
	at := e.now()
	rec.BoundAt = &at
	e.Log.Info("the home is bound to its hub name", "name", name)
}
