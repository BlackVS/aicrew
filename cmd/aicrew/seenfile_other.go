//go:build !windows

package main

// fileInUse is Windows' refusal of a file another process has open; a
// POSIX system replaces and opens such a file.
func fileInUse(error) bool { return false }
