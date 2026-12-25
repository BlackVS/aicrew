//go:build windows

package exetemp

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func dir(t testing.TB) string {
	d, err := os.MkdirTemp("", Prefix+"*")
	if err != nil {
		t.Fatalf("a directory for the test's executables: %v", err)
	}
	t.Cleanup(func() { remove(t, d) })
	return d
}

// remove removes d, once, and judges a refusal by who uses its files.
func remove(t testing.TB, d string) {
	refused := os.RemoveAll(d)
	if refused == nil {
		return
	}
	var left, foreign []string
	_ = filepath.WalkDir(d, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return nil
		}
		pids, err := users(path)
		if err != nil {
			foreign = append(foreign, fmt.Sprintf("%s: users unknown: %v", e.Name(), err))
		}
		for _, pid := range pids {
			text, own := describe(pid, d)
			if own {
				left = append(left, e.Name()+" is used by "+text)
			} else {
				foreign = append(foreign, e.Name()+" is used by "+text)
			}
		}
		return nil
	})
	if len(left) > 0 {
		t.Errorf("the test left its executables in use: %s (%v)", strings.Join(append(left, foreign...), "; "), refused)
		return
	}
	if len(foreign) == 0 {
		foreign = []string{"no process uses its files now"}
	}
	t.Logf("left behind: %s: %s (%v)", d, strings.Join(foreign, "; "), refused)
}

// maxUsers bounds the processes asked for.
const maxUsers = 255

// users are the processes that use path, running it, mapping it or holding it
// open, by the system's own list.
func users(path string) ([]uint32, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(h)
	// FILE_PROCESS_IDS_USING_FILE_INFORMATION: a count, then the ids.
	const fileProcessIdsUsingFileInformation = 47
	var list struct {
		n   uint32
		ids [maxUsers]uintptr
	}
	var iosb windows.IO_STATUS_BLOCK
	if err := windows.NtQueryInformationFile(h, &iosb, (*byte)(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)),
		fileProcessIdsUsingFileInformation); err != nil {
		return nil, err
	}
	var pids []uint32
	for _, id := range list.ids[:min(list.n, maxUsers)] {
		pids = append(pids, uint32(id))
	}
	return pids, nil
}

// describe names the process pid, with its services, and says whether the
// test left it: it is the test's own process, or its program lies inside d.
// A process whose program cannot be read is not the test's: a test may read
// every process it starts.
func describe(pid uint32, d string) (text string, own bool) {
	if pid == uint32(os.Getpid()) {
		return fmt.Sprintf("the test itself (pid %d)", pid), true
	}
	image, err := imagePath(pid)
	name := filepath.Base(image)
	if err != nil {
		name = listedName(pid)
	}
	text = fmt.Sprintf("pid %d %s", pid, name)
	if s := services(pid); len(s) > 0 {
		text += " (service " + strings.Join(s, ", ") + ")"
	}
	return text, err == nil && inside(image, d)
}

func imagePath(pid uint32) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// inside reports whether path lies in d. It compares the directories, not
// their spellings: the temporary directory may be given by a short name.
func inside(path, d string) bool {
	want, err := os.Stat(d)
	if err != nil {
		return false
	}
	for p := filepath.Dir(path); ; p = filepath.Dir(p) {
		if got, err := os.Stat(p); err == nil && os.SameFile(got, want) {
			return true
		}
		if p == filepath.Dir(p) {
			return false
		}
	}
}

// listedName is pid's program by the system's process list, which names also
// the processes that may not be opened.
func listedName(pid uint32) string {
	const unknown = "of unknown name"
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return unknown
	}
	defer windows.CloseHandle(snap)
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err := windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if e.ProcessID == pid {
			return windows.UTF16ToString(e.ExeFile[:])
		}
	}
	return unknown
}

// services names the running services of the process pid.
func services(pid uint32) []string {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT|windows.SC_MANAGER_ENUMERATE_SERVICE)
	if err != nil {
		return nil
	}
	defer windows.CloseServiceHandle(m)
	// The first call says how much room the list needs.
	var need, n uint32
	buf := make([]windows.ENUM_SERVICE_STATUS_PROCESS, 1)
	for range 2 {
		size := uint32(len(buf)) * uint32(unsafe.Sizeof(buf[0]))
		err = windows.EnumServicesStatusEx(m, windows.SC_ENUM_PROCESS_INFO, windows.SERVICE_WIN32, windows.SERVICE_ACTIVE,
			(*byte)(unsafe.Pointer(&buf[0])), size, &need, &n, nil, nil)
		if err != windows.ERROR_MORE_DATA {
			break
		}
		buf = make([]windows.ENUM_SERVICE_STATUS_PROCESS, (size+need)/uint32(unsafe.Sizeof(buf[0]))+16)
	}
	if err != nil {
		return nil
	}
	var out []string
	for _, s := range buf[:n] {
		if s.ServiceStatusProcess.ProcessId == pid {
			out = append(out, windows.UTF16PtrToString(s.ServiceName))
		}
	}
	slices.Sort(out)
	return out
}
