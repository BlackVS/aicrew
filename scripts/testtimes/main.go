// Command testtimes reads `go test -json` on stdin, passes each event's
// output through to stdout as `go test -v` would print it, and then prints
// the slowest top-level tests with their times. CI's Windows leg runs
// internal/agent through it (docs/DEVELOPMENT.md, "Checks"), so the job's
// log says which tests take the package's time. It reads the stream once
// and never runs the tests itself; the exit status of `go test` stays the
// pipeline's (bash's pipefail).
//
//	go test -count=1 -json ./internal/agent/ | go run ./scripts/testtimes -top 40
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
)

type event struct {
	Action  string
	Package string
	Test    string
	Elapsed float64
	Output  string
}

type result struct {
	name    string
	action  string
	elapsed float64
}

func main() {
	top := flag.Int("top", 40, "how many of the slowest tests to print")
	flag.Parse()
	if *top < 0 {
		fmt.Fprintf(os.Stderr, "testtimes: -top must not be negative, got %d\n", *top)
		os.Exit(2)
	}
	if err := run(os.Stdin, os.Stdout, *top); err != nil {
		fmt.Fprintln(os.Stderr, "testtimes:", err)
		os.Exit(1)
	}
}

func run(in io.Reader, out io.Writer, top int) error {
	// Unbuffered, so the job's log shows each line as the tests run; the
	// first write error is returned at the end, after the whole input was
	// read.
	var werr error
	printf := func(format string, a ...any) {
		if _, err := fmt.Fprintf(out, format, a...); err != nil && werr == nil {
			werr = err
		}
	}
	var tests []result
	packages := map[string]result{}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		line := sc.Bytes()
		var e event
		if json.Unmarshal(line, &e) != nil || e.Action == "" {
			// Not an event: a build error or the toolchain's own line.
			printf("%s\n", line)
			continue
		}
		if e.Output != "" {
			// "output", and "build-output" for a package that did not build.
			printf("%s", e.Output)
			continue
		}
		if e.Action != "pass" && e.Action != "fail" && e.Action != "skip" {
			continue
		}
		switch {
		case e.Test == "":
			packages[e.Package] = result{e.Package, e.Action, e.Elapsed}
		case !strings.Contains(e.Test, "/"):
			tests = append(tests, result{path.Base(e.Package) + " " + e.Test, e.Action, e.Elapsed})
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	sort.SliceStable(tests, func(i, j int) bool { return tests[i].elapsed > tests[j].elapsed })
	total := 0.0
	for _, t := range tests {
		total += t.elapsed
	}
	printf("\ntesttimes: %d tests, %.1fs in tests", len(tests), total)
	names := make([]string, 0, len(packages))
	for n := range packages {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := packages[n]
		printf("; %s %s %.1fs", p.action, p.name, p.elapsed)
	}
	printf("\ntesttimes: the %d slowest:\n", min(top, len(tests)))
	for _, t := range tests[:min(top, len(tests))] {
		printf("%8.2fs %-4s %s\n", t.elapsed, t.action, t.name)
	}
	return werr
}
