//go:build !windows

package agent

// docInUse is Windows' refusal of a file being replaced; a POSIX rename
// never refuses an open.
func docInUse(error) bool { return false }
