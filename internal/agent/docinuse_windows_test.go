//go:build windows

package agent

import (
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

// Both refusals Windows gives an open during a replace are read again; a
// missing file or any other error is not.
func TestDocInUse(t *testing.T) {
	for err, want := range map[error]bool{
		&os.PathError{Op: "open", Path: "agent.json", Err: windows.ERROR_SHARING_VIOLATION}: true,
		&os.PathError{Op: "open", Path: "agent.json", Err: windows.ERROR_ACCESS_DENIED}:     true,
		&os.PathError{Op: "open", Path: "agent.json", Err: windows.ERROR_FILE_NOT_FOUND}:    false,
		&os.PathError{Op: "open", Path: "agent.json", Err: windows.ERROR_INVALID_NAME}:      false,
	} {
		if got := docInUse(err); got != want {
			t.Errorf("%v: %v, want %v", err, got, want)
		}
	}
}
