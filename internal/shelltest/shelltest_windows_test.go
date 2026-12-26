//go:build windows

package shelltest

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/exetemp"
)

func TestMain(m *testing.M) {
	Main()
	os.Exit(m.Run())
}

// A test that parses lines back passes also when another process, as a
// service of Windows does, still uses the stand-in when the test ends: its
// directory is exetemp's, not t.TempDir's.
func TestParseBackPassesWithItsProgramInUse(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "program.txt")
	t.Setenv("SEEN", seen)
	var exe string
	passed := t.Run("a test", func(sub *testing.T) {
		got := ParseBack(sub, []string{"aicrew-agent one 'two three'",
			"Set-Content -LiteralPath $env:SEEN -Encoding UTF8 -Value (Get-Command aicrew-agent).Source"})
		if !slices.Equal(got[0], []string{"one", "two three"}) {
			sub.Fatalf("parsed back as %q", got[0])
		}
		raw, err := os.ReadFile(seen)
		if err != nil {
			sub.Fatal(err)
		}
		exe = strings.TrimSpace(strings.TrimPrefix(string(raw), "\ufeff"))
		// Until the end of the outer test, after the sub-test's clean-up.
		if err := holdOpen(t, exe); err != nil {
			sub.Fatal(err)
		}
	})
	if !passed || exe == "" { // failed, or left out by -skip
		return
	}
	dir := filepath.Dir(exe)
	if !strings.HasPrefix(filepath.Base(dir), exetemp.Prefix) {
		t.Errorf("the stand-in ran from %s", dir)
	}
	if _, err := os.Stat(exe); err != nil {
		t.Errorf("the stand-in was not in use at the clean-up, so the test shows nothing: %v", err)
	}
}

// holdOpen has another process hold path open, so that it cannot be deleted,
// until t ends; then it removes path's directory.
func holdOpen(t *testing.T, path string) error {
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"$f = [IO.File]::Open($env:HELD, 'Open', 'Read', 'Read'); 'holding'; [void][Console]::In.ReadLine(); $f.Close()")
	cmd.Env = append(os.Environ(), "HELD="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	t.Cleanup(func() {
		stdin.Close()
		_ = cmd.Wait()
		_ = os.RemoveAll(filepath.Dir(path))
	})
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || strings.TrimSpace(line) != "holding" {
		return fmt.Errorf("the holder said %q, %v", line, err)
	}
	return nil
}
