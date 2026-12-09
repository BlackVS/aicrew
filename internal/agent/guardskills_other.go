//go:build !windows

package agent

import "path"

// systemPath is p as the system reads it: on Linux and macOS the cleaned
// path, with a leading double slash read as one (absPath keeps it, for
// Windows' network paths).
func systemPath(p string) string { return path.Clean(p) }

// windowsDrivePath is x: drive-relative paths and administrative shares
// exist only on Windows.
func windowsDrivePath(x, dir string) string { return x }
