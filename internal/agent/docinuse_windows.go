//go:build windows

package agent

import (
	"errors"

	"golang.org/x/sys/windows"
)

// docInUse says an open of agent.json failed because another process was
// replacing it at that moment: Windows refuses to open a file that is being
// replaced (a sharing violation, or access denied while the rename runs).
func docInUse(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}
