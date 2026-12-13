//go:build !windows

package server

import (
	"errors"
	"syscall"
)

// dialRefused reports whether a dial was refused, as a closed port answers.
func dialRefused(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }

// dialReset reports whether a dial was reset, as one queued on a listener
// that closes is.
func dialReset(err error) bool { return errors.Is(err, syscall.ECONNRESET) }
