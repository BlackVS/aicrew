package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// What an ensure records for check (task R5, table d), one row per outcome.
func TestEnsureNameRecords(t *testing.T) {
	at := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	ok := TeamName{Name: "worker.crew", Address: "hub:worker.crew", State: "active"}
	keyed := "hub:worker.crew\n  key:     gen 1\n"
	for _, tc := range []struct {
		name     string
		settings string
		keyFile  string
		answer   TeamName
		err      error
		names    *fakeNames
		want     HubNameRecord
		bound    bool
	}{
		{name: "made and bound", settings: denyBoth, answer: ok, names: &fakeNames{},
			want: HubNameRecord{Name: "worker.crew", Address: "hub:worker.crew", Key: keyMade}, bound: true},
		{name: "kept and bound", settings: denyBoth, keyFile: "file", answer: ok, names: &fakeNames{show: keyed},
			want: HubNameRecord{Name: "worker.crew", Address: "hub:worker.crew", Key: keyKept}, bound: true},
		{name: "kept, H unknown", settings: denyBoth, keyFile: "file", answer: ok, names: &fakeNames{showErr: errors.New("timeout")},
			want: HubNameRecord{Name: "worker.crew", Address: "hub:worker.crew", Key: keyKept,
				KeyDetail: "the hub's key state could not be read"}, bound: true},
		{name: "waiting for the rule", answer: ok, names: &fakeNames{},
			want: HubNameRecord{Name: "worker.crew", Address: "hub:worker.crew", Key: keyWaiting,
				KeyDetail: "the home's deny rule for the key files is absent"}},
		{name: "waiting, settings unreadable", settings: `{"permissions":{"deny":[null]}}`, answer: ok, names: &fakeNames{},
			want: HubNameRecord{Name: "worker.crew", Address: "hub:worker.crew", Key: keyWaiting,
				KeyDetail: "the home's .claude/settings.json cannot be read: its permissions.deny holds an element that is not a non-empty string"}},
		{name: "key file a directory", settings: denyBoth, keyFile: "dir", answer: ok, names: &fakeNames{},
			want: HubNameRecord{Name: "worker.crew", Address: "hub:worker.crew", Key: keyNotRegular}},
		{name: "key failed", settings: denyBoth, answer: ok, names: &fakeNames{keyErr: errors.New("aimem names hub failed: refused")},
			want: HubNameRecord{Name: "worker.crew", Address: "hub:worker.crew", Key: keyFailed, KeyDetail: "aimem names hub failed: refused"}},
		{name: "bind failed", settings: denyBoth, answer: ok, names: &fakeNames{bindErr: errors.New("aimem names bind failed:\nrefused")},
			want: HubNameRecord{Name: "worker.crew", Address: "hub:worker.crew", Key: keyMade, BindError: "aimem names bind failed:refused"}},
		{name: "a definitive refusal", err: &Refusal{Status: 409, Code: "team_names_no_credential", NextAction: "move the binding"},
			names: &fakeNames{}, want: HubNameRecord{Code: "team_names_no_credential", NextAction: "move the binding"}},
		{name: "an older aicrewd", err: &Refusal{Status: 404, Code: "not_found"}, names: &fakeNames{},
			want: HubNameRecord{Code: "not_found", NextAction: olderCrewNextAction}},
		{name: "a retryable refusal", err: &Refusal{Status: 503, Code: "name_outcome_unknown", NextAction: "repeat"},
			names: &fakeNames{}, want: HubNameRecord{Code: "name_outcome_unknown", NextAction: "repeat"}},
		{name: "no answer", err: &TransportError{Err: errors.New("timeout")}, names: &fakeNames{},
			want: HubNameRecord{Code: codeNoAnswer, NextAction: "the next start or resume ensures it again"}},
		{name: "not a name", answer: TeamName{Name: "../x"}, names: &fakeNames{},
			want: HubNameRecord{Code: codeInvalidName, NextAction: "the next start or resume ensures it again"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if tc.settings != "" {
				writeSettings(t, home, tc.settings)
			}
			k := NameKeyFile(home, "worker.crew")
			switch tc.keyFile {
			case "file":
				if err := os.MkdirAll(filepath.Dir(k), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(k, []byte("key"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "dir":
				if err := os.MkdirAll(k, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			e, _ := nameEngine(t, home, "claude", tc.names)
			e.Now = func() time.Time { return at }
			e.Crew = &fakeNamer{answer: tc.answer, err: tc.err}
			got, asked := e.ensureName(context.Background())
			if !asked {
				t.Fatal("no ensure was asked")
			}
			saved, ok, err := LoadHubNameRecord(home)
			if err != nil || !ok {
				t.Fatalf("the record: %v %v", ok, err)
			}
			if tc.want.Key == keyNotRegular {
				tc.want.KeyDetail = k
			}
			tc.want.At = at
			if tc.bound {
				tc.want.BoundAt = &at
			}
			for _, r := range []HubNameRecord{got, saved} {
				r.Version = 0
				if !sameRecord(r, tc.want) {
					t.Fatalf("recorded %+v, want %+v", r, tc.want)
				}
			}
		})
	}
}

func sameRecord(a, b HubNameRecord) bool {
	if (a.BoundAt == nil) != (b.BoundAt == nil) || a.BoundAt != nil && !a.BoundAt.Equal(*b.BoundAt) {
		return false
	}
	a.BoundAt, b.BoundAt = nil, nil
	a.At, b.At = a.At.UTC(), b.At.UTC()
	return a == b
}

// An engine without a client asks nothing and records nothing.
func TestEnsureNameWithoutClientRecordsNothing(t *testing.T) {
	home := t.TempDir()
	e, _ := nameEngine(t, home, "", &fakeNames{})
	e.Crew = &fakeNamer{}
	if _, asked := e.ensureName(context.Background()); asked {
		t.Fatal("an engine without a client asked")
	}
	if _, ok, err := LoadHubNameRecord(home); ok || err != nil {
		t.Fatalf("a record without an ensure: %v %v", ok, err)
	}
}

// The record's reader (task R5, table d, the last row): a file that is not
// a whole record of this version cannot be read, and nothing of its content
// is repeated.
func TestLoadHubNameRecord(t *testing.T) {
	home := t.TempDir()
	if _, ok, err := LoadHubNameRecord(home); ok || err != nil {
		t.Fatalf("no record: %v %v", ok, err)
	}
	at := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	if err := SaveHubNameRecord(home, HubNameRecord{At: at, Name: "worker.crew", Address: "hub:worker.crew\n\x1b[31m" + strings.Repeat("é", 400)}); err != nil {
		t.Fatal(err)
	}
	r, ok, err := LoadHubNameRecord(home)
	if err != nil || !ok {
		t.Fatalf("a whole record: %v %v", ok, err)
	}
	if strings.ContainsAny(r.Address, "\n\x1b") || len(r.Address) > maxRecordText || !strings.HasPrefix(r.Address, "hub:worker.crew[31mé") {
		t.Fatalf("an unbounded address: %q", r.Address)
	}
	path := hubNameRecordPath(home)
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm()&0o077 != 0 && runtime.GOOS != "windows" {
		t.Fatalf("the record's mode: %v %v", fi.Mode(), err)
	}
	for name, content := range map[string]string{
		"half-written":    `{"version":1,"at":"2026-12-21T10:00:00Z","name":"wor`,
		"empty":           ``,
		"not an object":   `[1]`,
		"another version": `{"version":2,"at":"2026-12-21T10:00:00Z","name":"worker.crew"}`,
		"no time":         `{"version":1,"name":"worker.crew"}`,
		"neither":         `{"version":1,"at":"2026-12-21T10:00:00Z"}`,
		"both":            `{"version":1,"at":"2026-12-21T10:00:00Z","name":"a","code":"b"}`,
		"too large":       `{"version":1,"at":"2026-12-21T10:00:00Z","name":"` + strings.Repeat("x", maxRecordFile) + `"}`,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, ok, err := LoadHubNameRecord(home)
		if ok || err == nil || !strings.Contains(err.Error(), "cannot be read") || strings.Contains(err.Error(), "wor\"") {
			t.Errorf("%s: %v %v", name, ok, err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := LoadHubNameRecord(home); ok || err == nil {
		t.Errorf("a directory: %v %v", ok, err)
	}
}

func TestOneLine(t *testing.T) {
	for in, want := range map[string]string{
		"plain":           "plain",
		"two\nlines":      "twolines",
		"tab\there":       "tabhere",
		"\x00nul\x7fdel":  "nuldel",
		"\u0085next line": "next line",
	} {
		if got := oneLine(in, 300); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	if got := oneLine(strings.Repeat("é", 200), 5); got != "éé" {
		t.Errorf("cut on a rune boundary: %q", got)
	}
}
