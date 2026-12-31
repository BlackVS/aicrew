//go:build windows

package agent

import (
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// realDir is the folder path leads to, with every link and junction
// resolved. filepath.EvalSymlinks leaves a junction as it is.
func realDir(path string) (string, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(p, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer windows.CloseHandle(h)
	// A volume without a drive letter has a name of the second kind alone.
	const volumeNameGUID = 1
	buf := make([]uint16, windows.MAX_LONG_PATH)
	for _, flags := range []uint32{0, volumeNameGUID} {
		var n uint32
		if n, err = windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), flags); err == nil {
			s := windows.UTF16ToString(buf[:n])
			if unc, ok := strings.CutPrefix(s, `\\?\UNC\`); ok {
				return `\\` + unc, nil
			}
			if flags == 0 {
				s = strings.TrimPrefix(s, `\\?\`)
			}
			return s, nil
		}
	}
	return "", &os.PathError{Op: "resolve", Path: path, Err: err}
}

// readDiskSpace is what the user may still write to path's disk, and the
// size of the disk or of the user's quota.
func readDiskSpace(path string) (free, total uint64, err error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, err
	}
	err = windows.GetDiskFreeSpaceEx(p, &free, &total, nil)
	return free, total, err
}
