//go:build !windows

package main

// fileInUse is Windows' refusal of a file another process has open; a
// POSIX system replaces and opens such a file.
func fileInUse(error) bool { return false }

// seenReplacing is not set: a POSIX rename is atomic, so a reader never
// finds the seen set missing while another wait replaces it.
var seenReplacing func(path string) bool
