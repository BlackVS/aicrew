package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/BlackVS/aicrew/internal/store"
)

// newStoreFile is the file of a new store: store.Open made it once for the
// whole test process, with every schema step, and closed it.
var newStoreFile = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "aicrew-new-store")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir) //nolint:errcheck // a temporary directory
	return makeStoreFile(filepath.Join(dir, "aicrew.db"))
})

// makeStoreFile makes a new store at path, closes it and returns its file.
func makeStoreFile(path string) ([]byte, error) {
	st, err := store.Open(context.Background(), path)
	if err != nil {
		return nil, err
	}
	if err := st.Close(); err != nil {
		return nil, err
	}
	// A log left beside the file would hold a part of the store.
	for _, s := range []string{"-wal", "-journal"} {
		if _, err := os.Stat(path + s); !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("the closed store has a file %s beside it: %v", s, err)
		}
	}
	return os.ReadFile(path)
}

// openNewStore opens a new store at path, from a copy of newStoreFile. A
// store that runs every schema step takes about a second under the race
// detector, and most tests of the package start with one.
func openNewStore(ctx context.Context, path string) (*store.Store, error) {
	raw, err := newStoreFile()
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return nil, err
	}
	return store.Open(ctx, path)
}

// The copies stand for new stores only while every new store is the same: a
// schema step that writes a time or a random value into a new store would
// give all tests one value.
func TestEveryNewStoreIsTheSame(t *testing.T) {
	copied, err := newStoreFile()
	if err != nil {
		t.Fatal(err)
	}
	made, err := makeStoreFile(filepath.Join(t.TempDir(), "aicrew.db"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(copied, made) {
		t.Fatal("two new stores differ, so a copy of one does not stand for a new store: see openNewStore")
	}
}
