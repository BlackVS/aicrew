package storecopy

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BlackVS/aicrew/internal/store"
)

// The copies stand for new stores only while every new store is the same: a
// schema step that writes a time or a random value into a new store would
// give all tests one value.
func TestEveryNewStoreIsTheSame(t *testing.T) {
	stores := New(store.Open)
	copied, err := stores.file()
	if err != nil {
		t.Fatal(err)
	}
	// SQLite's own clock functions count in whole seconds: make the second
	// store in a later one.
	for first := time.Now().Unix(); time.Now().Unix() == first; {
		time.Sleep(10 * time.Millisecond)
	}
	made, err := stores.make(filepath.Join(t.TempDir(), "aicrew.db"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(copied, made) {
		t.Fatal("two new stores differ, so a copy of one does not stand for a new store: a schema step writes a time or a random value")
	}
}

// Two stores opened from the copy are two stores: what one holds, the other
// does not, and a file that is already there is refused and kept.
func TestOpenCopiesToANewFile(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	stores := New(store.Open)
	op, err := store.OperatorCaller("op-1")
	if err != nil {
		t.Fatal(err)
	}
	a, err := stores.Open(ctx, filepath.Join(dir, "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	agent, err := a.CreateAgent(ctx, op, "key-1", store.NewAgent{Label: "builder"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := stores.Open(ctx, filepath.Join(dir, "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	other, err := b.CreateAgent(ctx, op, "key-1", store.NewAgent{Label: "builder"})
	if err != nil || other.ID == agent.ID {
		t.Fatalf("the second store answers with the first one's agent: %+v %v", other, err)
	}

	taken := filepath.Join(dir, "taken.db")
	if err := os.WriteFile(taken, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := stores.Open(ctx, taken); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("open over a file: %v", err)
	}
	if raw, err := os.ReadFile(taken); err != nil || string(raw) != "kept" {
		t.Fatalf("the file that was there: %q %v", raw, err)
	}
}

// No command links a package that is for tests only, on any system it is
// built for.
func TestNoCommandLinksTestSupport(t *testing.T) {
	const module = "github.com/BlackVS/aicrew/"
	for _, goos := range []string{"linux", "darwin", "windows"} {
		cmd := exec.Command("go", "list", "-deps", module+"cmd/...")
		cmd.Env = append(os.Environ(), "GOOS="+goos)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list for %s: %v", goos, err)
		}
		linked := map[string]bool{}
		for _, pkg := range strings.Fields(string(out)) {
			linked[pkg] = true
		}
		if !linked[module+"internal/store"] || !linked[module+"internal/agent"] {
			t.Fatalf("go list for %s does not name the packages of the commands", goos)
		}
		for _, pkg := range []string{"exetemp", "schematest", "storecopy"} {
			if linked[module+"internal/"+pkg] {
				t.Errorf("a command links internal/%s on %s, which is for tests only", pkg, goos)
			}
		}
	}
}
