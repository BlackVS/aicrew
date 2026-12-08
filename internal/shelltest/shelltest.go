// Package shelltest parses a printed command back the way a person's shell
// would: the line, as printed, runs in the shell of the platform the test
// runs on (PowerShell on Windows, sh elsewhere), with aicrew-agent being the
// test binary, which records the arguments it was given. Test support only.
package shelltest

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// argvLogEnv names the file the test binary, run as aicrew-agent by a
// shell, appends its arguments to, one JSON line per run.
const argvLogEnv = "AICREW_TEST_ARGV_LOG"

// Main records the arguments and exits when the test binary runs as
// aicrew-agent for ParseBack. Call it first in the package's TestMain.
func Main() {
	log := os.Getenv(argvLogEnv)
	if log == "" {
		return
	}
	b, err := json.Marshal(os.Args[1:])
	if err != nil {
		os.Exit(3)
	}
	f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(3)
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		os.Exit(3)
	}
	if err := f.Close(); err != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

// ParseBack runs each line as printed and returns the arguments each gave
// aicrew-agent: nil for a line that did not run it exactly once. The
// package's TestMain must call Main.
func ParseBack(t *testing.T, lines []string) [][]string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(bin, "aicrew-agent")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	copyFile(t, self, exe)
	in := filepath.Join(dir, "lines.txt")
	if err := os.WriteFile(in, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "argv.log")
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		script := `$i = 0
foreach ($line in [IO.File]::ReadAllLines($env:LINES)) {
  [IO.File]::AppendAllText($env:` + argvLogEnv + `, "LINE $i` + "`n" + `")
  try { Invoke-Expression $line } catch { }
  $i++
}`
		cmd = exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	} else {
		script := `i=0
while IFS= read -r line; do
  printf 'LINE %s\n' "$i" >> "$` + argvLogEnv + `"
  (eval "$line") >/dev/null 2>&1
  i=$((i+1))
done < "$LINES"`
		cmd = exec.Command("sh", "-c", script)
	}
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LINES="+in, argvLogEnv+"="+log,
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the shell: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	got := make([][]string, len(lines))
	runs := make([]int, len(lines))
	cur := -1
	for _, l := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		l = strings.TrimRight(l, "\r")
		if n, ok := strings.CutPrefix(l, "LINE "); ok {
			if _, err := fmt.Sscan(n, &cur); err != nil {
				t.Fatalf("log line %q", l)
			}
			continue
		}
		var args []string
		if cur < 0 || json.Unmarshal([]byte(l), &args) != nil {
			t.Fatalf("log line %q", l)
		}
		got[cur], runs[cur] = args, runs[cur]+1
	}
	for i := range got {
		if runs[i] != 1 {
			got[i] = nil
		}
	}
	return got
}

// Homes are the homes a printed command is tested with: one with a space and
// one with a single quote, as an absolute path of the platform, and on
// Windows one with an 8.3 short name (a ~ inside a word), as a temporary
// directory there can be.
func Homes() []string {
	if runtime.GOOS == "windows" {
		return []string{`C:\Users\a b\member one`, `C:\Users\o'brien\member`, `C:\Users\RUNNER~1\member`}
	}
	return []string{"/srv/member one", "/srv/o'brien/member"}
}

// A Row is one printed message: the command line it must hold, and the
// arguments that line must give aicrew-agent.
type Row struct {
	Name, Msg, Line string
	Args            []string
}

// Check asserts that each message holds its line and that each line, run as
// printed, gives aicrew-agent exactly its arguments.
func Check(t *testing.T, rows []Row) {
	t.Helper()
	lines := make([]string, len(rows))
	for i, r := range rows {
		lines[i] = r.Line
		if !strings.Contains(r.Msg, r.Line) {
			t.Errorf("%s: the message does not hold %q:\n%s", r.Name, r.Line, r.Msg)
		}
	}
	got := ParseBack(t, lines)
	for i, r := range rows {
		if got[i] == nil || strings.Join(got[i], "\x00") != strings.Join(r.Args, "\x00") {
			t.Errorf("%s: %q parsed back as %q, want %q", r.Name, r.Line, got[i], r.Args)
		}
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	src, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
}
