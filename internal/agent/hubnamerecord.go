package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The outcome of the last ensure of the home's hub name (task R5, table d):
// what the launcher or join did, which `aicrew-agent check` reports. It is
// what aicrew did, never what aimem holds: aimem has no command that prints
// a binding, so a binding removed by hand after the step is not seen.

// hubNameRecordFile is the record, under the home's owner-only state.
func hubNameRecordPath(home string) string { return filepath.Join(home, "state", "hub-name.json") }

// The key step's outcomes as recorded.
const (
	keyMade       = "made"        // a new key was made
	keyKept       = "kept"        // the key in the home was kept
	keyWaiting    = "waiting"     // D absent or unreadable: no key step
	keyNotRegular = "not_regular" // K is not a regular file: no key step
	keyFailed     = "failed"      // aimem's key command failed
	keyNotClient  = "no_client"   // a client whose tools the deny rules do not bind
)

// HubNameRecord is the record's content. Every string is held to one line
// of at most maxRecordText bytes when it is written and when it is read.
type HubNameRecord struct {
	Version int       `json:"version"`
	At      time.Time `json:"at"`
	// Name and Address are the ensured name; empty after a refusal.
	Name    string `json:"name,omitempty"`
	Address string `json:"address,omitempty"`
	// Code and NextAction are a refusal's; empty after a name.
	Code       string `json:"code,omitempty"`
	NextAction string `json:"next_action,omitempty"`
	// Key is the key step's outcome, and KeyDetail its reason.
	Key       string `json:"key,omitempty"`
	KeyDetail string `json:"key_detail,omitempty"`
	// BoundAt is when the last binding step succeeded; BindError is
	// aimem's line when it failed.
	BoundAt   *time.Time `json:"bound_at,omitempty"`
	BindError string     `json:"bind_error,omitempty"`
}

// maxRecordText bounds each string of the record and of check's lines.
const maxRecordText = 300

// oneLine is s with every control character removed (a newline included),
// cut to at most n bytes on a rune boundary.
func oneLine(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// bounded is r with each string held to oneLine's bound.
func (r HubNameRecord) bounded() HubNameRecord {
	for _, p := range []*string{&r.Name, &r.Address, &r.Code, &r.NextAction, &r.Key, &r.KeyDetail, &r.BindError} {
		*p = oneLine(*p, maxRecordText)
	}
	return r
}

// SaveHubNameRecord writes the record by a temporary file and a rename in
// the home's state directory, owner-only as the directory is.
func SaveHubNameRecord(home string, r HubNameRecord) error {
	r = r.bounded()
	r.Version = 1
	dir := filepath.Dir(hubNameRecordPath(home))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".hub-name-*.json")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(append(raw, '\n'))
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		os.Remove(tmp.Name())
		return errors.Join(werr, cerr)
	}
	if err := os.Rename(tmp.Name(), hubNameRecordPath(home)); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// maxRecordFile bounds the record the reader reads.
const maxRecordFile = 16 << 10

// LoadHubNameRecord reads the record; ok is false when there is none. A
// file that is too large, half-written, or not a record of this version is
// an error that names the path and never the content.
func LoadHubNameRecord(home string) (HubNameRecord, bool, error) {
	path := hubNameRecordPath(home)
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return HubNameRecord{}, false, nil
	}
	notRecord := fmt.Errorf("the hub name's record %s cannot be read", path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxRecordFile {
		return HubNameRecord{}, false, notRecord
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return HubNameRecord{}, false, notRecord
	}
	var r HubNameRecord
	if json.Unmarshal(raw, &r) != nil || r.Version != 1 || r.At.IsZero() || (r.Name == "") == (r.Code == "") {
		return HubNameRecord{}, false, notRecord
	}
	return r.bounded(), true, nil
}
