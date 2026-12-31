//go:build linux || darwin

package agent

import (
	"path/filepath"

	"golang.org/x/sys/unix"
)

// realDir is the folder path leads to, with every link resolved.
func realDir(path string) (string, error) { return filepath.EvalSymlinks(path) }

// readDiskSpace is what the user may still write to path's disk, and that
// with what is used.
func readDiskSpace(path string) (free, total uint64, err error) {
	var st unix.Statfs_t
	for err = unix.EINTR; err == unix.EINTR; {
		err = unix.Statfs(path, &st)
	}
	if err != nil {
		return 0, 0, err
	}
	size := uint64(st.Bsize)
	free = uint64(st.Bavail) * size
	return free, (uint64(st.Blocks)-uint64(st.Bfree))*size + free, nil
}
