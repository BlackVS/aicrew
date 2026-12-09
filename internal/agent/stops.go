package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The stops this home's launcher asked for, by attempt (merge rule A, part
// 2). The open attempts aicrewd lists carry an attempt's phase but no mark
// of a requested stop, and a stop may be asked of an accepted attempt; only
// the team's coordinator asks, through its own launcher, so the launcher
// notes each stop before it asks and the merge step never merges a noted
// attempt.

// StopsFile is where the notes are kept, under the home.
const StopsFile = "state/stops.json"

// stopKeep is how long a note is kept.
const stopKeep = 30 * 24 * time.Hour

// stopsMu orders the step server's notes in one process.
var stopsMu sync.Mutex

// readStops reads the notes: none when the file is missing, an error when it
// is there and cannot be read, so that a caller fails closed.
func readStops(home string) (map[string]time.Time, error) {
	raw, err := os.ReadFile(filepath.Join(home, filepath.FromSlash(StopsFile)))
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]time.Time{}, nil
	}
	if err != nil {
		return nil, err
	}
	stops := map[string]time.Time{}
	if err := json.Unmarshal(raw, &stops); err != nil {
		return nil, fmt.Errorf("%s: %w", StopsFile, err)
	}
	return stops, nil
}

// noteStop records that the launcher is asking attempt id to stop.
func noteStop(home, id string, at time.Time) error {
	stopsMu.Lock()
	defer stopsMu.Unlock()
	stops, err := readStops(home)
	if err != nil {
		return err
	}
	for k, t := range stops {
		if at.Sub(t) > stopKeep {
			delete(stops, k)
		}
	}
	stops[id] = at.UTC()
	b, _ := json.MarshalIndent(stops, "", "  ")
	p := filepath.Join(home, filepath.FromSlash(StopsFile))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return writeAtomic(p, append(b, '\n'))
}
