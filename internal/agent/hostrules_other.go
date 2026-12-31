//go:build !linux && !darwin && !windows

package agent

import (
	"errors"
	"path/filepath"
)

// realDir is the folder path leads to, with every link resolved.
func realDir(path string) (string, error) { return filepath.EvalSymlinks(path) }

func readDiskSpace(string) (free, total uint64, err error) {
	return 0, 0, errors.New("aicrew-agent does not read it on this system")
}
