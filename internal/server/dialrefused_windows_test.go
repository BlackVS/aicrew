//go:build windows

package server

import (
	"errors"

	"golang.org/x/sys/windows"
)

// dialRefused reports whether a dial was refused: a closed port on Windows
// answers WSAECONNREFUSED, which syscall.ECONNREFUSED does not match there.
func dialRefused(err error) bool { return errors.Is(err, windows.WSAECONNREFUSED) }

// dialReset reports whether a dial was reset, as one queued on a listener
// that closes is.
func dialReset(err error) bool { return errors.Is(err, windows.WSAECONNRESET) }
