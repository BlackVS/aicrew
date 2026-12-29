//go:build windows

package agent

import (
	"os"
	"testing"
	"time"
)

// A reader that has the record open while a refusal is written, right before
// the launcher exits: Windows refuses the replace, the write is tried again
// when the reader is done, and the refusal is not lost. Our own readers hold
// the record's lock; this one is another program's and holds none.
func TestContactReplacedUnderAnOpenReader(t *testing.T) {
	home := t.TempDir()
	if err := saveContact(home, "", time.Time{}, time.Now, Contact{At: time.Now(), Outcome: contactLeft, Request: askLeave, Session: "s0"}); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(contactPath(home))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var first error
	defer swap(&contactRename, func(from, to string) error {
		err := os.Rename(from, to)
		if first == nil {
			first = err
		}
		return err
	})()
	defer swap(&contactPause, func() { reader.Close() })()
	if err := saveContact(home, "", time.Time{}, time.Now, Contact{At: time.Now(), Outcome: contactRefused, Request: askEntry, Code: "role_forbidden"}); err != nil {
		t.Fatal(err)
	}
	if !docInUse(first) {
		t.Fatalf("the replace under an open reader: %v; the test shows nothing", first)
	}
	if got := lastContact(t, home); got.Outcome != contactRefused {
		t.Fatalf("recorded %+v", got)
	}
}
