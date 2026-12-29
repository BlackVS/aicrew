package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/BlackVS/aicrew/internal/filelock"
)

// State is the nonsecret recovery record of the agent's current team
// session, kept in the agent home's state/ directory so that a restarted
// client resumes the session instead of starting another. It never holds a
// token, receipt or handle.
type State struct {
	Version   int    `json:"version"`
	AgentID   string `json:"agent_id"`
	TeamID    string `json:"team_id"`
	ServiceID string `json:"service_id"`
	HubID     string `json:"hub_id"`
	SessionID string `json:"session_id"`
	// Role is the member's role in the team at the session's last entry or
	// resume.
	Role      string    `json:"role,omitempty"`
	AimemFile string    `json:"aimem_session_file,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

func statePath(home string) string { return filepath.Join(home, "state", "aicrew-session.json") }

// LoadState reads the record under its lock; ok is false when there is
// none. A home without a state directory has none, and nothing is created;
// in an existing one the read creates the lock file. A read that cannot
// take the lock fails with the lock's error, never "no record": a member
// that read no record by mistake would enter beside its own session. On
// Windows the lock also keeps a reader's open file from refusing a
// writer's rename.
func LoadState(home string) (State, bool, error) {
	if _, err := os.Stat(filepath.Dir(statePath(home))); errors.Is(err, os.ErrNotExist) {
		return State{}, false, nil
	}
	unlock, err := lockRecord(home)
	if err != nil {
		return State{}, false, err
	}
	defer unlock()
	return loadState(home)
}

// notSessionRecord is loadState's error for a file whose content is not a
// session record.
type notSessionRecord struct{ path string }

func (n *notSessionRecord) Error() string { return n.path + " is not a session record" }

// loadState reads the record; the caller holds its lock.
func loadState(home string) (State, bool, error) {
	raw, err := os.ReadFile(statePath(home))
	if errors.Is(err, os.ErrNotExist) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	var s State
	if err := json.Unmarshal(raw, &s); err != nil || s.Version != 1 || s.SessionID == "" {
		return State{}, false, &notSessionRecord{path: statePath(home)}
	}
	return s, true, nil
}

// recordLockPath is the lock every access to the record takes: LoadState and
// changeRecord.
func recordLockPath(home string) string { return filepath.Join(home, "state", "aicrew-session.lock") }

// recordLockWait bounds the wait for the record's lock. The lock is held for
// one write of a record under 1 KiB and a rename, or one read and a remove:
// milliseconds. Five seconds is far beyond that on a slow disk, and short
// enough that a stuck holder is reported, not waited out.
const recordLockWait = 5 * time.Second

// lockRecord takes the record's lock. It is a leaf: held only for the file
// operation on the record, never across a network call, a child process or
// another lock, so it cannot be part of a lock cycle with the home's locks
// or the serve lock.
func lockRecord(home string) (func(), error) {
	path := recordLockPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), recordLockWait)
	defer cancel()
	unlock, err := filelock.Lock(ctx, path)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("%s: another aicrew process has held the home's session record for over %s", path, recordLockWait)
	}
	return unlock, err
}

// RecordTaken reports that the home's record names a session other than the
// one the caller last read or wrote: another launcher of the home recorded
// its own meanwhile.
type RecordTaken struct{ Session string }

func (r *RecordTaken) Error() string {
	return "another launcher of this home recorded session " + r.Session + " meanwhile; that record stays, and this launcher " +
		"holds no session. Next: if no other launcher of the home runs, start again; the start resumes the recorded session"
}

// changeRecord is the only writer of the record: it replaces the record with
// next, or removes it when next is nil. known is the session that the caller
// last read or wrote there, empty for none. A record that names another
// session stays as it is (*RecordTaken), and so does one that cannot be
// read. Read, compared and changed under one lock, so no launcher loses the
// session of another. A missing record is nobody's: it may be written, and
// its removal is done.
func changeRecord(home, known string, next *State) error {
	dir := filepath.Dir(statePath(home))
	if _, err := os.Stat(dir); next == nil && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	unlock, err := lockRecord(home)
	if err != nil {
		return err
	}
	defer unlock()
	if st, ok, err := loadState(home); err != nil {
		return err
	} else if ok && st.SessionID != known {
		return &RecordTaken{Session: st.SessionID}
	}
	if next == nil {
		if err := os.Remove(statePath(home)); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	s := *next
	s.Version = 1
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".aicrew-session-*.json")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(append(raw, '\n'))
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		os.Remove(tmp.Name())
		return errors.Join(werr, cerr)
	}
	if err := os.Rename(tmp.Name(), statePath(home)); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}
