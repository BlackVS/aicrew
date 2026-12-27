package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/BlackVS/aicrew/internal/filelock"
)

// The home's last contact with aicrewd: what aicrewd answered to the
// launcher's last entry, resume, refresh or leave, or to join's own entry.
// `aicrew-agent check` reads it and asks aicrewd nothing, so its answer is
// as old as the record's time. One line is kept, and each contact replaces
// it.

// The outcomes of a contact, a closed list.
const (
	contactEntered   = "entered"   // aicrewd took an entry or a resume, and the home holds the session
	contactRefreshed = "refreshed" // the handle was refreshed, and aimem has it
	contactLeft      = "left"      // aicrewd took the leave
	contactEnded     = "ended"     // context_stale: the session is over, and a new entry may be taken
	contactRefused   = "refused"   // a final refusal
	contactRetrying  = "retrying"  // no answer, or one after which the launcher asks again
	contactLocal     = "local"     // a cause on this host kept the launcher from it
)

// What the contact asked for.
const (
	askEntry   = "entry"
	askResume  = "resume"
	askRefresh = "refresh"
	askLeave   = "leave"
)

// The causes of a local outcome, a closed list: aimem's own text is in the
// launcher's log and never here.
const (
	causeProof   = "aimem_proof"
	causeBinding = "aimem_binding"
	causeHandle  = "aimem_handle"
	causeRequest = "request"
)

// Contact is the record. It holds no secret and no text of aicrewd, the hub
// or aimem: a code from aicrewd is held to codeText.
type Contact struct {
	Version int       `json:"version"`
	At      time.Time `json:"at"`
	Outcome string    `json:"outcome"`
	Request string    `json:"request"`
	// Session is the session the contact was about; empty for a new entry
	// that made none.
	Session string `json:"session,omitempty"`
	Code    string `json:"code,omitempty"`
	Cause   string `json:"cause,omitempty"`
	// Due is when the launcher that wrote the line plans its next contact.
	Due time.Time `json:"due,omitzero"`
}

const (
	// malformedCode stands for a code that is not codeText.
	malformedCode = "malformed_code"
	// maxContactFile bounds the record the reader reads.
	maxContactFile = 4 << 10
	// maxDue bounds how far ahead a next contact is planned: past any
	// token's life.
	maxDue = 24 * time.Hour
)

var (
	codeText    = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	sessionText = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
)

func contactPath(home string) string { return filepath.Join(home, "state", "aicrew-contact.json") }

// bounded is c with the strings that came from aicrewd held to their form.
func (c Contact) bounded() Contact {
	if c.Code != "" && !codeText.MatchString(c.Code) {
		c.Code = malformedCode
	}
	if !sessionText.MatchString(c.Session) {
		c.Session = ""
	}
	return c
}

// valid reports whether c is a line a launcher of this version writes.
func (c Contact) valid() bool {
	if c.Version != 1 || c.At.IsZero() || !slices.Contains([]string{askEntry, askResume, askRefresh, askLeave}, c.Request) {
		return false
	}
	code, cause, due := c.Code != "", c.Cause != "", !c.Due.IsZero()
	switch c.Outcome {
	case contactEntered, contactRefreshed:
		return !code && !cause && due && c.Due.After(c.At) && !c.Due.After(c.At.Add(maxDue))
	case contactLeft:
		return !code && !cause && !due
	case contactEnded, contactRefused:
		return code && !cause && !due
	case contactRetrying:
		return !cause && !due
	case contactLocal:
		return !code && !due && slices.Contains([]string{causeProof, causeBinding, causeHandle, causeRequest}, c.Cause)
	}
	return false
}

// A write is tried contactTries times, contactPause apart: about a second
// while another process holds the record's lock or, on Windows, has the
// file open. The start that writes goes on after it either way.
const contactTries = 50

// contactPause and contactRename are the wait between two tries and the
// replace; tests stand at them.
var (
	contactPause  = func() { time.Sleep(20 * time.Millisecond) }
	contactRename = os.Rename
)

// errContactOther is a line about a session that is not the home's: the
// home records another, whose own launcher's line stays.
var errContactOther = errors.New("the home records another session")

// saveContact replaces the record with c. known is the session the writer
// last read or wrote in the home's session record, empty for none: a home
// that records any other session than known or c's own keeps its line
// (errContactOther).
//
// The session record's lock is held for one compare and one rename of each
// try and never across a pause, so a writer of the session record waits no
// longer for this one than for another writer of that record.
func saveContact(home, known string, c Contact) error {
	c.Version = 1
	c = c.bounded()
	if !c.valid() {
		return errors.New("the line is not one of the record's")
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(contactPath(home))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".aicrew-contact-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // gone after the rename
	_, werr := tmp.Write(append(raw, '\n'))
	if err := errors.Join(werr, tmp.Close()); err != nil {
		return err
	}
	for try := 1; ; try++ {
		err := replaceContact(home, known, c.Session, tmp.Name())
		if err == nil || try == contactTries || !errors.Is(err, filelock.ErrBusy) && !docInUse(err) {
			return err
		}
		contactPause()
	}
}

// replaceContact is one try of saveContact, under the session record's lock.
func replaceContact(home, known, session, tmp string) error {
	unlock, err := filelock.TryLock(recordLockPath(home))
	if err != nil {
		return err
	}
	defer unlock()
	st, ok, err := loadState(home)
	if err != nil {
		return err
	}
	if ok && st.SessionID != known && st.SessionID != session {
		return errContactOther
	}
	return contactRename(tmp, contactPath(home))
}

// loadContact reads the record; ok is false when there is none. The caller
// holds the session record's lock. A file that is not a record of this
// version is an error that names the path and never the content.
func loadContact(home string) (c Contact, ok bool, err error) {
	path := contactPath(home)
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return Contact{}, false, nil
	}
	notRecord := fmt.Errorf("the record of the last contact, %s, cannot be read", path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxContactFile {
		return Contact{}, false, notRecord
	}
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &c) != nil {
		return Contact{}, false, notRecord
	}
	if c = c.bounded(); !c.valid() {
		return Contact{}, false, notRecord
	}
	return c, true, nil
}

// contact records c, whose time is now. A write that fails is logged once
// and changes nothing else.
func (e *Engine) contact(c Contact) {
	c.At = e.Now().UTC()
	if c.Outcome == contactEntered || c.Outcome == contactRefreshed {
		// The plan is never in the past, nor past the record's bound: a
		// host clock far from aicrewd's makes such a plan.
		at, _ := e.next()
		c.Due = at.UTC()
		if first := c.At.Add(refreshFloor); c.Due.Before(first) {
			c.Due = first
		}
		if last := c.At.Add(maxDue); c.Due.After(last) {
			c.Due = last
		}
	}
	err := saveContact(e.Cfg.Home, e.recorded, c)
	if err == nil || errors.Is(err, errContactOther) {
		return
	}
	e.once("contact", func() {
		e.Log.Warn("the last contact with aicrewd was not recorded; `aicrew-agent check` shows an older one", "error", err.Error())
	})
}

// failed is c's outcome when it ended in err. again says the engine asks
// once more after a refusal that is final by itself. ok is false for a
// refused token: it says only that another start of the agent holds the
// session, whose own launcher reports it.
func (c Contact) failed(err error, again bool) (_ Contact, ok bool) {
	switch c.Code = codeOf(err); {
	case c.Code == "invalid_token":
		return Contact{}, false
	case again || Retryable(err):
		c.Outcome = contactRetrying
	case c.Code == "context_stale" && c.Session != "":
		c.Outcome = contactEnded
	case c.Code != "":
		c.Outcome = contactRefused
	default:
		c.Outcome, c.Cause = contactLocal, causeRequest
	}
	return c, true
}

// contactFailed records a contact that failed with err. A stop is nothing
// aicrewd said, and is not recorded.
func (e *Engine) contactFailed(ctx context.Context, c Contact, err error, again bool) {
	if c, ok := c.failed(err, again); ok && ctx.Err() == nil {
		e.contact(c)
	}
}

// contactLocalCause records that a cause on this host kept the engine from
// what it asked for.
func (e *Engine) contactLocalCause(ctx context.Context, c Contact, cause string) {
	if ctx.Err() != nil {
		return
	}
	c.Outcome, c.Cause = contactLocal, cause
	e.contact(c)
}
