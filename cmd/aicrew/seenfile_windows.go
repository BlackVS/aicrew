//go:build windows

package main

import (
	"errors"

	"golang.org/x/sys/windows"
)

// fileInUse says an operation on the seen set failed because another wait
// had the file open: Windows refuses to replace a file that is open for
// reading (access denied) and to open one that is being replaced (a sharing
// violation). A file that stays refused is retried only up to the bound.
func fileInUse(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}
