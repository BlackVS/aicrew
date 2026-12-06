package docsteps

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A member records a document step only after its line ran: a missing or
// empty line file, or a line that fails, stops the run with nothing
// recorded for that step (e2e/pilotsim/member/doclines.sh). A line's
// standard output is kept in its ID.out, and printed.
func TestMemberDocLines(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on PATH")
	}
	script, err := filepath.Abs("../pilotsim/member/doclines.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		lines   map[string]string // id -> its line file's content; absent: no file
		wantErr bool
		ran     string
		out     string
	}{
		{"both lines", map[string]string{"a": "echo a >> out", "b": "echo b >> out"}, false, "a\nb\n", "a\nb\n"},
		{"a missing line file", map[string]string{"b": "echo b >> out"}, true, "", ""},
		{"an empty line file", map[string]string{"a": "", "b": "echo b >> out"}, true, "", ""},
		{"a failing line", map[string]string{"a": "exit 3", "b": "echo b >> out"}, true, "", ""},
		{"the second one missing", map[string]string{"a": "echo a >> out"}, true, "a\n", "a\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for id, l := range c.lines {
				if err := os.WriteFile(filepath.Join(dir, id+".line"), []byte(l), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(sh, filepath.ToSlash(script), ".", "ran", "a", "b")
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			if (err != nil) != c.wantErr {
				t.Fatalf("doclines.sh: %v, want error %v\n%s", err, c.wantErr, out)
			}
			for file, want := range map[string]string{"ran": c.ran, "out": c.out} {
				got, _ := os.ReadFile(filepath.Join(dir, file))
				if string(got) != want {
					t.Errorf("%s: %q, want %q", file, got, want)
				}
			}
		})
	}
	// A line's standard output is kept in its ID.out, and printed.
	dir := t.TempDir()
	for id, l := range map[string]string{"a": "echo one", "b": "echo two; echo three"} {
		if err := os.WriteFile(filepath.Join(dir, id+".line"), []byte(l), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(sh, filepath.ToSlash(script), ".", "ran", "a", "b")
	cmd.Dir = dir
	if out, err := cmd.Output(); err != nil || string(out) != "one\ntwo\nthree\n" {
		t.Fatalf("doclines.sh: %v, printed %q", err, out)
	}
	for id, want := range map[string]string{"a": "one\n", "b": "two\nthree\n"} {
		if got, _ := os.ReadFile(filepath.Join(dir, id+".out")); string(got) != want {
			t.Errorf("%s.out: %q, want %q", id, got, want)
		}
	}
	// A failing line's output is printed too, and its exit code kept.
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.line"), []byte("echo why; exit 3"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command(sh, filepath.ToSlash(script), ".", "ran", "a")
	cmd.Dir = dir
	out, err := cmd.Output()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 3 || string(out) != "why\n" {
		t.Fatalf("doclines.sh on a failing line: %v, printed %q", err, out)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "ran")); len(got) != 0 {
		t.Errorf("ran: %q, want nothing", got)
	}
}
