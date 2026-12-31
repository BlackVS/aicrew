// Package storecopy gives a test a new store without running every schema
// step again: it makes one new store in the test process and copies its
// file. For tests only.
//
// It takes the function that opens a store as an argument and imports no
// package of this module, so that the tests inside internal/store can use it
// too.
package storecopy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// Stores opens new stores of type S.
type Stores[S io.Closer] struct {
	open func(ctx context.Context, path string) (S, error)
	file func() ([]byte, error)
}

// New returns the Stores that open opens: store.Open. The first Open of the
// Stores makes the one new store that every Open copies.
func New[S io.Closer](open func(ctx context.Context, path string) (S, error)) *Stores[S] {
	s := &Stores[S]{open: open}
	s.file = sync.OnceValues(func() ([]byte, error) {
		dir, err := os.MkdirTemp("", "aicrew-new-store")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir) //nolint:errcheck // a temporary directory
		return s.make(filepath.Join(dir, "aicrew.db"))
	})
	return s
}

// Open opens a new store at path, where no file may be yet. A test of a
// schema step, of a migration or of the first open of an empty file calls
// store.Open instead: here the schema steps have already run.
func (s *Stores[S]) Open(ctx context.Context, path string) (S, error) {
	var none S
	raw, err := s.file()
	if err != nil {
		return none, fmt.Errorf("make the new store to copy: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return none, err
	}
	_, err = f.Write(raw)
	if err := errors.Join(err, f.Close()); err != nil {
		return none, err
	}
	return s.open(ctx, path)
}

// make makes a new store at path with every schema step, closes it and
// returns its file.
func (s *Stores[S]) make(path string) ([]byte, error) {
	st, err := s.open(context.Background(), path)
	if err != nil {
		return nil, err
	}
	if err := st.Close(); err != nil {
		return nil, err
	}
	// A log left beside the file would hold a part of the store.
	for _, suffix := range []string{"-wal", "-journal"} {
		if _, err := os.Stat(path + suffix); !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("the closed store has a file %s beside it: %v", suffix, err)
		}
	}
	return os.ReadFile(path)
}
