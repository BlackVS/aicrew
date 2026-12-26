//go:build windows

package exetemp

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A process started with holdEnv runs until its input is closed. Its value,
// when it is a path, is first mapped as a program, as a service that inspects
// it does.
const holdEnv = "AICREW_TEST_EXETEMP_HOLD"

func TestMain(m *testing.M) {
	if v := os.Getenv(holdEnv); v != "" {
		if filepath.IsAbs(v) {
			if _, err := windows.LoadLibraryEx(v, 0, windows.LOAD_LIBRARY_AS_IMAGE_RESOURCE); err != nil {
				fmt.Println(err)
				os.Exit(1)
			}
		}
		fmt.Println("holding")
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// recorder keeps what remove reports.
type recorder struct {
	testing.TB
	logs, errs []string
}

func (r *recorder) Logf(f string, a ...any)   { r.logs = append(r.logs, fmt.Sprintf(f, a...)) }
func (r *recorder) Errorf(f string, a ...any) { r.errs = append(r.errs, fmt.Sprintf(f, a...)) }

// scratch is a directory with a copy of this program, removed at the end
// whatever remove did with it: by Dir, since the copy is run.
func scratch(t *testing.T) (dir, copied string) {
	t.Helper()
	dir = Dir(t)
	raw, err := os.ReadFile(self(t))
	if err != nil {
		t.Fatal(err)
	}
	copied = filepath.Join(dir, "bin", "copied.exe")
	if err := os.Mkdir(filepath.Dir(copied), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copied, raw, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, copied
}

func self(t *testing.T) string {
	t.Helper()
	p, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// hold starts program as a process that holds, and ends it with the test.
func hold(t *testing.T, program, value string) (pid int) {
	t.Helper()
	cmd := exec.Command(program)
	cmd.Env = append(os.Environ(), holdEnv+"="+value)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stdin.Close(); _ = cmd.Wait() })
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || strings.TrimSpace(line) != "holding" {
		t.Fatalf("the holder said %q, %v", line, err)
	}
	return cmd.Process.Pid
}

// A process that runs from the directory was left by the test: it fails.
func TestAProcessLeftRunningFailsTheTest(t *testing.T) {
	dir, copied := scratch(t)
	pid := hold(t, copied, "run")
	r := &recorder{TB: t}
	remove(r, dir)
	want := fmt.Sprintf("copied.exe is used by pid %d copied.exe", pid)
	if len(r.errs) != 1 || !strings.Contains(r.errs[0], want) || len(r.logs) != 0 {
		t.Fatalf("errors %q, logs %q, want %q", r.errs, r.logs, want)
	}
}

// So was a file that the test itself still holds open.
func TestAFileLeftOpenFailsTheTest(t *testing.T) {
	dir, copied := scratch(t)
	name, err := windows.UTF16PtrFromString(copied)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	r := &recorder{TB: t}
	remove(r, dir)
	if len(r.errs) != 1 || !strings.Contains(r.errs[0], "copied.exe is used by the test itself") {
		t.Fatalf("errors %q, logs %q", r.errs, r.logs)
	}
}

// A process whose program lies elsewhere and that maps the file, as a service
// does, is logged with the directory, and the test passes.
func TestAForeignUserIsLogged(t *testing.T) {
	dir, copied := scratch(t)
	pid := hold(t, self(t), copied)
	r := &recorder{TB: t}
	remove(r, dir)
	user := fmt.Sprintf("copied.exe is used by pid %d %s", pid, filepath.Base(self(t)))
	if len(r.errs) != 0 || len(r.logs) != 1 || !strings.Contains(r.logs[0], "left behind: "+dir+": ") ||
		!strings.Contains(r.logs[0], user) || !strings.Contains(r.logs[0], windows.ERROR_ACCESS_DENIED.Error()) {
		t.Fatalf("errors %q, logs %q, want %q", r.errs, r.logs, user)
	}
	if _, err := os.Stat(copied); err != nil {
		t.Fatalf("the file in use is gone: %v", err)
	}
}

// A process that may not be opened is named from the process list, with its
// services, and is never the test's.
func TestAServiceIsNamed(t *testing.T) {
	const system = 4 // the kernel's own process, on every Windows
	if text, own := describe(system, t.TempDir()); own || text != "pid 4 System" {
		t.Errorf("the system's process: %q, %v", text, own)
	}
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseServiceHandle(m)
	name, _ := windows.UTF16PtrFromString("RpcSs") // runs on every Windows
	s, err := windows.OpenService(m, name, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseServiceHandle(s)
	var st windows.SERVICE_STATUS_PROCESS
	var need uint32
	if err := windows.QueryServiceStatusEx(s, windows.SC_STATUS_PROCESS_INFO, (*byte)(unsafe.Pointer(&st)), uint32(unsafe.Sizeof(st)), &need); err != nil {
		t.Fatal(err)
	}
	if text, own := describe(st.ProcessId, t.TempDir()); own || !strings.Contains(text, "svchost.exe (service ") || !strings.Contains(text, "RpcSs") {
		t.Errorf("a service: %q, %v", text, own)
	}
}

// A directory nobody uses is removed and nothing is said; its name begins
// with the prefix.
func TestDirIsRemoved(t *testing.T) {
	r := &recorder{}
	var d string
	t.Run("a test", func(t *testing.T) {
		r.TB = t
		d = Dir(r)
		if err := os.WriteFile(filepath.Join(d, "a.exe"), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.HasPrefix(filepath.Base(d), Prefix) {
		t.Errorf("the directory is %s", d)
	}
	if _, err := os.Stat(d); !os.IsNotExist(err) || len(r.logs)+len(r.errs) != 0 {
		t.Errorf("after the test: %v, logs %q, errors %q", err, r.logs, r.errs)
	}
}
