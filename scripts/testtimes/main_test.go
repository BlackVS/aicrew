package main

import (
	"errors"
	"strings"
	"testing"
)

func TestRunListsTheSlowestAndPassesOutputThrough(t *testing.T) {
	in := strings.Join([]string{
		`{"Action":"run","Package":"p","Test":"TestA"}`,
		`{"Action":"output","Package":"p","Test":"TestA","Output":"=== RUN   TestA\n"}`,
		`{"Action":"pass","Package":"p","Test":"TestA","Elapsed":1.5}`,
		`{"Action":"pass","Package":"p","Test":"TestA/sub","Elapsed":1.4}`,
		`{"Action":"fail","Package":"p","Test":"TestB","Elapsed":3}`,
		`{"Action":"skip","Package":"p","Test":"TestC","Elapsed":0}`,
		`# p [build failed]`,
		`{"ImportPath":"q","Action":"build-output","Output":"q.go:1: syntax error\n"}`,
		`{"Action":"fail","Package":"p","Elapsed":4.6}`,
	}, "\n")
	var out strings.Builder
	if err := run(strings.NewReader(in), &out, 2); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"=== RUN   TestA\n",
		"# p [build failed]\n",
		"q.go:1: syntax error\n",
		"testtimes: 3 tests, 4.5s in tests; fail p 4.6s\n",
		"testtimes: the 2 slowest:\n    3.00s fail p TestB\n    1.50s pass p TestA\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "TestA/sub") || strings.Contains(got, "TestC\n") {
		t.Errorf("a subtest or a test past the top was listed:\n%s", got)
	}
}

// failingWriter refuses every write, as a closed stdout does.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write refused") }

// A report that could not be written is an error, so the caller does not
// take the missing summary for a run without one.
func TestRunReturnsTheFirstWriteError(t *testing.T) {
	in := `{"Action":"pass","Package":"p","Test":"TestA","Elapsed":1}` + "\n" + `{"Action":"pass","Package":"p","Elapsed":1}`
	if err := run(strings.NewReader(in), failingWriter{}, 5); err == nil || err.Error() != "write refused" {
		t.Fatalf("run returned %v, want the write error", err)
	}
}
