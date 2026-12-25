// Package exetemp gives a test a temporary directory for executables that it
// copies and runs. For tests only.
//
// On Windows a program that is in use cannot be deleted, and the user need not
// be the test's: a service of Windows that looks at newly run programs
// (InventorySvc) held one longer than the two seconds t.TempDir tries for, and
// failed a test that had passed.
package exetemp

import "testing"

// Prefix begins the name of every directory Dir makes on Windows, so one that
// had to be left in the system's temporary directory can be found.
const Prefix = "aicrew-test-exe-"

// Dir is t.TempDir for executables. On Windows it removes the directory once
// when the test ends. If that is refused, the test fails when it left the
// user of a file itself: a process that runs from the directory, or a file
// that the test still holds open. Any other user, such as a service, is
// logged with the directory, which stays. On other systems Dir is t.TempDir.
func Dir(t testing.TB) string {
	t.Helper()
	return dir(t)
}
