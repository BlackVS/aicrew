package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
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

// localCauses are the causes on this host that each request can end in.
var localCauses = map[string][]string{
	askEntry:   {causeProof, causeBinding, causeRequest},
	askResume:  {causeProof, causeBinding, causeRequest},
	askRefresh: {causeHandle, causeRequest},
	askLeave:   {causeRequest},
}

// valid reports whether c is a line a launcher of this version writes: the
// combinations that the engine's requests can end in, and no other. The
// codes of aicrewd are an open list, so only those are excluded that the
// launcher itself acts on: invalid_token is never recorded, and a session
// answered context_stale is ended, or a refresh of it resumed.
func (c Contact) valid() bool {
	if c.Version != 1 || c.At.IsZero() || localCauses[c.Request] == nil ||
		c.Code != "" && !codeText.MatchString(c.Code) || c.Session != "" && !sessionText.MatchString(c.Session) {
		return false
	}
	// Only an entry that made no session is about none.
	entry, made := c.Request == askEntry, c.Outcome == contactEntered || c.Cause == causeBinding
	if held := c.Session != ""; held == (entry && !made) {
		return false
	}
	if c.inSession() == c.Due.IsZero() || (c.Outcome == contactLocal) != (c.Cause != "") || c.Code == "invalid_token" {
		return false
	}
	code, stale := c.Code != "", c.Code == "context_stale"
	switch c.Outcome {
	case contactEntered:
		return !code && (entry || c.Request == askResume) && c.dueInBounds()
	case contactRefreshed:
		return !code && c.Request == askRefresh && c.dueInBounds()
	case contactLeft:
		return !code && c.Request == askLeave
	case contactEnded:
		return stale && (c.Request == askResume || c.Request == askLeave)
	case contactRefused:
		return code && (entry || !stale)
	case contactRetrying:
		return !(stale && c.Request == askRefresh)
	case contactLocal:
		return !code && slices.Contains(localCauses[c.Request], c.Cause)
	}
	return false
}

// dueInBounds says that the next contact is planned as Engine.contact does.
func (c Contact) dueInBounds() bool {
	return !c.Due.Before(c.At.Add(refreshFloor)) && !c.Due.After(c.At.Add(maxDue))
}

// file is the record's file for c. The reader takes no other bytes for c, so
// a field twice, an unknown one or another spelling of a value is no record.
// A release that adds a field therefore raises the version.
func (c Contact) file() ([]byte, error) {
	c.At, c.Due = c.At.UTC(), c.Due.UTC()
	raw, err := json.MarshalIndent(c, "", "  ")
	return append(raw, '\n'), err
}

// A write is tried contactTries times, contactPause apart: about a second
// while another process holds the record's lock or, on Windows, has the
// file open. The start that writes goes on after it either way.
const contactTries = 50

// contactPause is the wait between two tries; contactCreate, contactRename
// and contactRemove are the staged file, the replace and the removal. Tests
// stand at them.
var (
	contactPause  = func() { time.Sleep(20 * time.Millisecond) }
	contactCreate = os.CreateTemp
	contactRename = os.Rename
	contactRemove = os.Remove
)

var (
	// errContactOther is a line about a session that is not the home's: the
	// home records another, whose own launcher's line stays.
	errContactOther = errors.New("the home records another session")
	// errContactLater is a line that another launcher's later one overtook.
	errContactLater = errors.New("the record holds a later contact")
)

// anothersContact says that a line was not written because the record holds
// that of another launcher, or the home its session.
func anothersContact(err error) bool {
	return errors.Is(err, errContactOther) || errors.Is(err, errContactLater)
}

// unwritten is why a line was not written, as a report says it: a file
// error is its operation and its reason, without the paths, which could take
// the report's whole room. The reason comes from the error's type and never
// from a search of its text.
func unwritten(err error) string {
	if all, ok := err.(interface{ Unwrap() []error }); ok {
		var each []string
		for _, e := range all.Unwrap() {
			each = append(each, unwritten(e))
		}
		return strings.Join(each, "; ")
	}
	var file *os.PathError
	var two *os.LinkError
	var record *notSessionRecord
	switch {
	case errors.Is(err, filelock.ErrBusy):
		return "the home's session record is locked"
	case errors.As(err, &file):
		return file.Op + ": " + file.Err.Error()
	case errors.As(err, &two):
		return two.Op + ": " + two.Err.Error()
	case errors.As(err, &record):
		return "the home's session record is not one that the launcher writes"
	}
	return err.Error()
}

// contactInUse says that a try failed only because another process holds the
// lock or has the file open.
func contactInUse(err error) bool { return errors.Is(err, filelock.ErrBusy) || docInUse(err) }

// saveContact replaces the record with c. known is the session the writer
// last read or wrote in the home's session record, empty for none, own the
// time of the last line it wrote itself, and now is this host's clock.
//
// The session record's lock is held for one try and never across a pause,
// so a writer of the session record waits no longer for this one than for
// another writer of that record.
func saveContact(home, known string, own time.Time, now func() time.Time, c Contact) error {
	c.Version = 1
	c = c.bounded()
	if !c.valid() {
		return errors.New("the line is not one of the record's")
	}
	w := contactWrite{home: home, known: known, own: own, now: now, line: c}
	w.tmp, w.failed = stageContact(filepath.Dir(contactPath(home)), c)
	defer os.Remove(w.tmp) // gone after the rename
	for try := 1; ; try++ {
		done, err := w.replaceContact(try == contactTries)
		if done || try == contactTries {
			return err
		}
		contactPause()
	}
}

// stageContact writes c to a file of its own beside the record. The path is
// that of the file it made, also when it could not be written.
func stageContact(dir string, c Contact) (string, error) {
	raw, err := c.file()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := contactCreate(dir, ".aicrew-contact-*.json")
	if err != nil {
		return "", err
	}
	_, werr := tmp.Write(raw)
	return tmp.Name(), errors.Join(werr, tmp.Close())
}

// contactWrite is one write of the record.
type contactWrite struct {
	home, known string
	own         time.Time
	now         func() time.Time
	line        Contact
	tmp         string // the staged line
	failed      error  // why the line is given up; nil while it may be written
}

// replaceContact is one try of w, under the session record's lock; done says
// that no further try would help, and last that there is none.
//
// A home that records any session but known or the line's own keeps its
// record, and so does one whose record is later than the line: the record
// does not go back in time. The writer's own last line counts for nothing
// there, and neither does a record ahead of this host's clock, or a clock
// that was set back would keep it.
//
// A line that is given up takes the record away when that would be read as
// in session although the line says otherwise.
func (w *contactWrite) replaceContact(last bool) (done bool, err error) {
	unlock, err := filelock.TryLock(recordLockPath(w.home))
	if err != nil {
		return !contactInUse(err), errors.Join(w.failed, err)
	}
	defer unlock()
	st, held, err := loadState(w.home)
	if err != nil {
		return true, errors.Join(w.failed, err)
	}
	if held && st.SessionID != w.known && st.SessionID != w.line.Session {
		return true, errContactOther
	}
	there, found, _ := loadContact(w.home) // one that cannot be read is replaced
	if found && there.At.After(w.line.At) && !there.At.Equal(w.own) && !there.At.After(w.now()) {
		return true, errContactLater
	}
	if w.failed == nil {
		err := contactRename(w.tmp, contactPath(w.home))
		if err == nil || !last && contactInUse(err) {
			return err == nil, err
		}
		w.failed = err
	}
	if !w.line.outOfSession() || !found || !there.inSession() || !held || there.Session != st.SessionID {
		return true, w.failed
	}
	err = contactRemove(contactPath(w.home))
	return !contactInUse(err), errors.Join(w.failed, err)
}

// inSession says that c is read as in session while the home holds c's.
func (c Contact) inSession() bool {
	return c.Outcome == contactEntered || c.Outcome == contactRefreshed
}

// outOfSession says that the session c is about may not be read as in
// session any more. A leave that was taken is not among them: the home
// forgets the session right after it.
func (c Contact) outOfSession() bool { return !c.inSession() && c.Outcome != contactLeft }

// loadContact reads the record; ok is false when there is none. The caller
// holds the session record's lock. A file that no launcher of this version
// writes is an error that names the path and never the content.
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
	if !c.valid() {
		return Contact{}, false, notRecord
	}
	if own, err := c.file(); err != nil || !bytes.Equal(raw, own) {
		return Contact{}, false, notRecord
	}
	return c, true, nil
}

// contact records c, whose time is now. A write that fails is logged once
// and changes nothing else.
func (e *Engine) contact(c Contact) {
	now := e.Now()
	// The record has this host's clock alone: a time read by the process
	// also counts its running time, and the two part when the clock is set.
	c = c.bounded()
	c.At = now.UTC().Round(0)
	if c.inSession() {
		// The wait is the one Run takes. The plan is never in the past, nor
		// past the record's bound: a host clock far from aicrewd's makes such
		// a plan.
		at, _ := e.next()
		c.Due = c.At.Add(min(max(at.Sub(now), refreshFloor), maxDue))
	}
	err := saveContact(e.Cfg.Home, e.recorded, e.contacted, e.Now, c)
	e.last, e.lastUnrecorded = c, err
	if err == nil {
		e.contacted = c.At
	}
	if err == nil || anothersContact(err) {
		return
	}
	e.once("contact", func() {
		e.Log.Warn("the last contact with aicrewd was not recorded; `aicrew-agent check` does not show it", "error", err.Error())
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
