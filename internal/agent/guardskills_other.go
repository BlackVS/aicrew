//go:build !windows

package agent

// systemPath is p as the system reads it: on Linux and macOS the cleaned
// path itself.
func systemPath(p string) string { return p }

// windowsDrivePath is x: drive-relative paths and administrative shares
// exist only on Windows.
func windowsDrivePath(x, dir string) string { return x }
