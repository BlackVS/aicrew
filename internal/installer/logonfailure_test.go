package installer

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// aTest stands in for a test that has failed or passed.
type aTest struct {
	testing.TB
	failed bool
	ends   []func()
	log    string
}

func (a *aTest) Helper()                    {}
func (a *aTest) Failed() bool               { return a.failed }
func (a *aTest) Cleanup(f func())           { a.ends = append(a.ends, f) }
func (a *aTest) Logf(f string, args ...any) { a.log += fmt.Sprintf(f, args...) }

// A failed test shows what the aicrewd it started wrote, also when that is
// nothing; a passed test, and one that started none, show nothing.
func TestLogOnFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "serve.log")
	run := func(failed bool) string {
		a := &aTest{failed: failed}
		logOnFailure(a, path)
		for _, f := range a.ends {
			f()
		}
		return a.log
	}
	if got := run(true); got != "" {
		t.Errorf("no aicrewd was started, and the failure shows %q", got)
	}
	for _, out := range []string{"", "bind: address already in use\n"} {
		if err := os.WriteFile(path, []byte(out), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := run(true); !strings.HasSuffix(got, fmt.Sprintf("(%d bytes):\n%s", len(out), out)) {
			t.Errorf("a failure after the output %q shows %q", out, got)
		}
		if got := run(false); got != "" {
			t.Errorf("a passed test shows %q", got)
		}
	}
}
