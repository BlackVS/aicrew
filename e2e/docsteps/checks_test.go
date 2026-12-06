package docsteps

import (
	"bytes"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

// Every "Check:" sentence of the document is marked, and each marker is
// asserted by a scenario or a named test, or exempt with its reason
// (task 01a22d8d-fe1d).
func TestDocumentChecks(t *testing.T) {
	d, err := Load(docPath)
	if err != nil {
		t.Fatal(err)
	}
	c, err := LoadChecks("checks.json")
	if err != nil {
		t.Fatal(err)
	}
	runs, err := SimulationRuns("../..")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"pilot-sim", "pilot-sim-upgrade", "pilot-sim-upgrade-below-minimum"}; !slices.Equal(runs, want) {
		t.Errorf("the simulation verifies %v, want %v", runs, want)
	}
	report(t, c.Covered(d, "../..", runs))
	if len(d.Checks) == 0 {
		t.Fatal("the document has no check markers")
	}
}

// A named test counts only as go test finds it: not inside a comment, not
// a method, not with another parameter.
func TestHasTest(t *testing.T) {
	for _, x := range []struct {
		src  string
		want bool
	}{
		{"package p\nimport \"testing\"\nfunc TestA(t *testing.T) {}\n", true},
		{"package p\nimport \"testing\"\n/*\nfunc TestA(t *testing.T) {}\n*/\n", false},
		{"package p\nimport \"testing\"\n// func TestA(t *testing.T) {}\n", false},
		{"package p\nimport \"testing\"\ntype s struct{}\nfunc (s) TestA(t *testing.T) {}\n", false},
		{"package p\nimport \"testing\"\nfunc TestA(b *testing.B) {}\n", false},
		{"package p\nfunc TestA(t *T) {}\n", false},
		{"package p\nfunc TestA(t *testing.T) {\n", false},
	} {
		if got := hasTest("x_test.go", []byte(x.src), "TestA"); got != x.want {
			t.Errorf("%q: %v, want %v", x.src, got, x.want)
		}
	}
	// go test runs only the tests of *_test.go files.
	src := []byte("package p\nimport \"testing\"\nfunc TestA(t *testing.T) {}\n")
	for _, path := range []string{"x.go", "dir/x_test.go/y.go", "x_test.go.orig"} {
		if hasTest(path, src, "TestA") {
			t.Errorf("%s: the test counts, and go test does not run it", path)
		}
	}
}

// The runs are read from each docsteps_verify call, and ${VAR:+TEXT}
// stands for both of its values.
func TestSimulationRuns(t *testing.T) {
	root := t.TempDir()
	for f, src := range map[string]string{
		"scripts/pilot-sim.sh":  "x\n  docsteps_verify \"up${BELOW:+-below}\"\n# docsteps_verify SCENARIO: a comment\n",
		"e2e/pilotsim/cases.sh": "docsteps_verify main\n",
	} {
		p := root + "/" + f
		if err := os.MkdirAll(p[:strings.LastIndex(p, "/")], 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runs, err := SimulationRuns(root)
	if err != nil || !slices.Equal(runs, []string{"main", "up", "up-below"}) {
		t.Errorf("%v, %v", runs, err)
	}
}

// A deliberately altered document or declaration fails the guard.
func TestDocumentChecksAltered(t *testing.T) {
	raw, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatal(err)
	}
	base, err := LoadChecks("checks.json")
	if err != nil {
		t.Fatal(err)
	}
	runs, err := SimulationRuns("../..")
	if err != nil {
		t.Fatal(err)
	}
	clone := func() *Checks {
		c := &Checks{Scenarios: map[string][]string{}, Tests: map[string][]string{}, Exempt: maps.Clone(base.Exempt)}
		for k, v := range base.Scenarios {
			c.Scenarios[k] = slices.Clone(v)
		}
		for k, v := range base.Tests {
			c.Tests[k] = slices.Clone(v)
		}
		return c
	}
	for _, x := range []struct {
		name     string
		old, new string
		decl     func(*Checks)
		want     string
	}{
		{name: "a new sentence without a marker", old: "## The forge token's rights",
			new: "Check: the forge answers.\n\n## The forge token's rights", want: "has no check marker"},
		{name: "a second sentence on a marked line", old: "<!-- check: status-answers --> `aicrew status` <!-- run: status --> answers.",
			new: "<!-- check: status-answers --> `aicrew status` <!-- run: status --> answers. Check: it is quick.", want: "has no check marker"},
		{name: "a marker removed", old: "Check: <!-- check: invitation-state -->", new: "Check:", want: "has no check marker"},
		{name: "a marker no declaration names", old: "<!-- check: invitation-state -->", new: "<!-- check: invitation-shown -->",
			want: "check invitation-shown is asserted by no scenario"},
		{name: "a declaration whose marker is gone", old: "<!-- check: invitation-state -->", new: "<!-- check: invitation-shown -->",
			want: "check invitation-state is declared, and the document has no such marker"},
		{name: "an exemption without its reason", decl: func(c *Checks) { c.Exempt["service-running"] = " " },
			want: "check service-running: an exemption without its reason"},
		{name: "a test that does not exist", decl: func(c *Checks) {
			c.Tests["preflight-exit"] = []string{"cmd/aicrew-agent/preflight_test.go TestNoSuchPreflight"}
		}, want: "no test TestNoSuchPreflight"},
		{name: "a test in a file that does not exist", decl: func(c *Checks) {
			c.Tests["preflight-exit"] = []string{"cmd/aicrew-agent/nosuch_test.go TestPreflightCommand"}
		}, want: "no test TestPreflightCommand"},
		{name: "a test named without its file", decl: func(c *Checks) { c.Tests["preflight-exit"] = []string{"TestPreflightCommand"} },
			want: "is not \"PATH TestName\""},
		{name: "an exempt check asserted too", decl: func(c *Checks) { c.Exempt["status-answers"] = "a reason" },
			want: "check status-answers: exempt, and asserted too"},
		{name: "the exemption's marker left undeclared", decl: func(c *Checks) { delete(c.Exempt, "service-running") },
			want: "check service-running is asserted by no scenario"},
		{name: "a new marker declared under a scenario no run verifies",
			old: "Check: <!-- check: invitation-state -->", new: "Check: <!-- check: invitation-state --> Check: <!-- check: invitation-new -->",
			decl: func(c *Checks) { c.Scenarios["pilot-sim-upgrad"] = []string{"invitation-new"} },
			want: "scenario pilot-sim-upgrad is not one the simulation verifies"},
		{name: "the same marker is then asserted by nothing",
			old: "Check: <!-- check: invitation-state -->", new: "Check: <!-- check: invitation-state --> Check: <!-- check: invitation-new -->",
			decl: func(c *Checks) { c.Scenarios["pilot-sim-upgrad"] = []string{"invitation-new"} },
			want: "check invitation-new is asserted by no scenario"},
		{name: "a run that declares no checks", decl: func(c *Checks) { delete(c.Scenarios, "pilot-sim-upgrade") },
			want: "the simulation verifies scenario pilot-sim-upgrade, and it declares no checks"},
	} {
		t.Run(x.name, func(t *testing.T) {
			doc := raw
			if x.old != "" {
				if !bytes.Contains(raw, []byte(x.old)) {
					t.Fatalf("the document has no %q", x.old)
				}
				doc = bytes.Replace(raw, []byte(x.old), []byte(x.new), 1)
			}
			d, err := Parse(doc)
			if err != nil {
				t.Fatal(err)
			}
			c := clone()
			if x.decl != nil {
				x.decl(c)
			}
			errs := c.Covered(d, "../..", runs)
			for _, e := range errs {
				if strings.Contains(e.Error(), x.want) {
					return
				}
			}
			t.Errorf("no failure names %q: %v", x.want, errs)
		})
	}
	if _, err := Parse(bytes.Replace(raw, []byte("<!-- check: invitation-state -->"), []byte("<!-- check: status-answers -->"), 1)); err == nil ||
		!strings.Contains(err.Error(), "check status-answers is already marked") {
		t.Errorf("a marker used twice: %v", err)
	}
}

// Missing names each check a scenario declares and its run did not record.
func TestChecksMissing(t *testing.T) {
	c := &Checks{Scenarios: map[string][]string{"s": {"a", "b", "c"}}}
	got, err := c.Missing("s", "b\nx\n")
	if err != nil || !slices.Equal(got, []string{"a", "c"}) {
		t.Errorf("%v, %v", got, err)
	}
	if got, err := c.Missing("s", "c\nb\na"); err != nil || len(got) != 0 {
		t.Errorf("all recorded: %v, %v", got, err)
	}
	if _, err := c.Missing("t", ""); err == nil {
		t.Error("an undeclared scenario: no error")
	}
}
