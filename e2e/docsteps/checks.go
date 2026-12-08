package docsteps

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Checks is checks.json: where each "Check:" sentence of the document is
// asserted. A scenario records each check it asserted in its run (docstep
// asserted); a test is named as "PATH TestName", PATH from the
// repository's root; an exemption names its reason.
type Checks struct {
	Scenarios map[string][]string `json:"scenarios"`
	Tests     map[string][]string `json:"tests"`
	Exempt    map[string]string   `json:"exempt"`
}

// LoadChecks reads the checks' declarations at path.
func LoadChecks(path string) (*Checks, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Checks
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

var testName = regexp.MustCompile(`^(\S+\.go) (Test\w*)$`)

// The simulation's scripts that run the checks' verifier, from the
// repository's root, and the form of the call: docsteps_verify SCENARIO.
var (
	runScripts = []string{"scripts/pilot-sim.sh", "e2e/pilotsim/cases.sh"}
	verifyCall = regexp.MustCompile(`^\s*docsteps_verify "?([^"\s]+)"?\s*$`)
	ifSet      = regexp.MustCompile(`\$\{[A-Z_]+:\+([^}]*)\}`)
)

// SimulationRuns is each scenario the simulation's scripts under root
// verify at the end of a run (docsteps_verify SCENARIO): only these run
// `docstep asserted`. A part ${VAR:+TEXT} stands for both of its values.
func SimulationRuns(root string) ([]string, error) {
	var runs []string
	for _, f := range runScripts {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(bytes.NewReader(raw))
		for sc.Scan() {
			m := verifyCall.FindStringSubmatch(sc.Text())
			if m == nil {
				continue
			}
			names := []string{m[1]}
			if p := ifSet.FindStringSubmatchIndex(m[1]); p != nil {
				names = []string{m[1][:p[0]] + m[1][p[1]:], m[1][:p[0]] + m[1][p[2]:p[3]] + m[1][p[1]:]}
			}
			runs = append(runs, names...)
		}
	}
	if len(runs) == 0 {
		return nil, fmt.Errorf("no docsteps_verify call in %s", strings.Join(runScripts, ", "))
	}
	sort.Strings(runs)
	return slices.Compact(runs), nil
}

// goTestSystems are the systems CI's go-test job runs go test ./... on
// for a pull request's head (.github/workflows/ci.yml, its matrix), both
// on amd64 runners. macOS runs only nightly and at a release, so a test
// only there does not count.
var goTestSystems = []string{"linux", "windows"}

var (
	testFilesMu   sync.Mutex
	testFilesSeen = map[string]map[string]bool{}
)

// goTestFiles is every test file go test ./... under root compiles on one
// of goTestSystems: go list's TestGoFiles and XTestGoFiles of each package,
// by slash path from root. Go's own rules decide, not ours: a file or
// directory whose name starts with "_" or ".", testdata, another module,
// build constraints and file-name suffixes.
func goTestFiles(root string) (map[string]bool, error) {
	// go list reports the directories resolved: compare resolved paths.
	abs, err := filepath.Abs(root)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs)
	}
	if err != nil {
		return nil, err
	}
	testFilesMu.Lock()
	defer testFilesMu.Unlock()
	if files, ok := testFilesSeen[abs]; ok {
		return files, nil
	}
	files := map[string]bool{}
	for _, goos := range goTestSystems {
		cmd := exec.Command("go", "list", "-e", "-json=Dir,TestGoFiles,XTestGoFiles", "./...")
		cmd.Dir = abs
		cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH=amd64")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list ./... in %s for %s: %v: %s", abs, goos, err, strings.TrimSpace(stderr.String()))
		}
		dec := json.NewDecoder(bytes.NewReader(out))
		for {
			var pkg struct {
				Dir                       string
				TestGoFiles, XTestGoFiles []string
			}
			if err := dec.Decode(&pkg); err == io.EOF {
				break
			} else if err != nil {
				return nil, fmt.Errorf("go list ./... in %s for %s: %w", abs, goos, err)
			}
			rel, err := filepath.Rel(abs, pkg.Dir)
			if err != nil {
				return nil, err
			}
			for _, f := range append(pkg.TestGoFiles, pkg.XTestGoFiles...) {
				files[filepath.ToSlash(filepath.Join(rel, f))] = true
			}
		}
	}
	testFilesSeen[abs] = files
	return files, nil
}

// isTestName is go test's rule for a test's name: "Test", or "Test" and a
// character that is not a lower-case letter, then anything.
func isTestName(name string) bool {
	rest, ok := strings.CutPrefix(name, "Test")
	if !ok {
		return false
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !unicode.IsLower(r)
}

// hasTest says whether the Go file src declares the top-level test
// function name as go test runs it: a test's name, no type parameters,
// func Name(t *testing.T) with no result. Whether go test compiles the
// file is goTestFiles'.
func hasTest(path string, src []byte, name string) bool {
	if !isTestName(name) {
		return false
	}
	f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		return false
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != name || fn.Type.TypeParams.NumFields() > 0 || fn.Type.Results.NumFields() > 0 ||
			len(fn.Type.Params.List) != 1 || len(fn.Type.Params.List[0].Names) > 1 {
			continue
		}
		star, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		sel, ok := star.X.(*ast.SelectorExpr)
		if ok && sel.Sel.Name == "T" {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "testing" {
				return true
			}
		}
	}
	return false
}

// Covered checks the document's "Check:" sentences against the
// declarations: every sentence is marked, every marker is asserted by a
// scenario among runs or by a named test that exists under root, or
// exempt with a reason, every declared id is a marker of the document,
// and each of runs declares its checks.
func (c *Checks) Covered(d *Doc, root string, runs []string) []error {
	var errs []error
	for _, n := range d.Unchecked {
		errs = append(errs, fmt.Errorf("line %d: a \"Check:\" sentence has no check marker", n))
	}
	declared := map[string]bool{}
	for scenario, ids := range c.Scenarios {
		if !slices.Contains(runs, scenario) {
			errs = append(errs, fmt.Errorf("scenario %s is not one the simulation verifies (%s)", scenario, strings.Join(runs, ", ")))
			continue
		}
		for _, id := range ids {
			declared[id] = true
		}
	}
	for _, r := range runs {
		if _, ok := c.Scenarios[r]; !ok {
			errs = append(errs, fmt.Errorf("the simulation verifies scenario %s, and it declares no checks", r))
		}
	}
	var files map[string]bool
	if len(c.Tests) > 0 {
		var err error
		if files, err = goTestFiles(root); err != nil {
			errs = append(errs, fmt.Errorf("the named tests cannot be checked: %w", err))
		}
	}
	for id, tests := range c.Tests {
		for _, t := range tests {
			m := testName.FindStringSubmatch(t)
			if m == nil {
				errs = append(errs, fmt.Errorf("check %s: %q is not \"PATH TestName\"", id, t))
				continue
			}
			if !files[m[1]] {
				errs = append(errs, fmt.Errorf("check %s: %s is not a test file go test ./... compiles on %s", id, m[1], strings.Join(goTestSystems, " or ")))
				continue
			}
			path := filepath.Join(root, filepath.FromSlash(m[1]))
			src, err := os.ReadFile(path)
			if err != nil || !hasTest(path, src, m[2]) {
				errs = append(errs, fmt.Errorf("check %s: no test %s in %s", id, m[2], m[1]))
				continue
			}
			declared[id] = true
		}
	}
	for id, reason := range c.Exempt {
		if strings.TrimSpace(reason) == "" {
			errs = append(errs, fmt.Errorf("check %s: an exemption without its reason", id))
			continue
		}
		if declared[id] {
			errs = append(errs, fmt.Errorf("check %s: exempt, and asserted too", id))
		}
		declared[id] = true
	}
	ids := make([]string, 0, len(d.Checks))
	for id := range d.Checks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if !declared[id] {
			errs = append(errs, fmt.Errorf("line %d: check %s is asserted by no scenario or test and is not exempt", d.Checks[id], id))
		}
	}
	all := map[string]bool{}
	for id := range c.Exempt {
		all[id] = true
	}
	for _, ids := range c.Scenarios {
		for _, id := range ids {
			all[id] = true
		}
	}
	for id := range c.Tests {
		all[id] = true
	}
	var stale []string
	for id := range all {
		if _, ok := d.Checks[id]; !ok {
			stale = append(stale, id)
		}
	}
	sort.Strings(stale)
	for _, id := range stale {
		errs = append(errs, fmt.Errorf("check %s is declared, and the document has no such marker", id))
	}
	return errs
}

// Missing is the ids scenario declares that ran, one per line, does not
// record as asserted.
func (c *Checks) Missing(scenario, ran string) ([]string, error) {
	ids, ok := c.Scenarios[scenario]
	if !ok {
		return nil, fmt.Errorf("scenario %s declares no checks", scenario)
	}
	done := map[string]bool{}
	for l := range strings.FieldsSeq(ran) {
		done[l] = true
	}
	var missing []string
	for _, id := range ids {
		if !done[id] {
			missing = append(missing, id)
		}
	}
	return missing, nil
}
