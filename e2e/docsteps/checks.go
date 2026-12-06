package docsteps

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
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

// Covered checks the document's "Check:" sentences against the
// declarations: every sentence is marked, every marker is asserted by a
// scenario or a named test that exists under root, or exempt with a
// reason, and every declared id is a marker of the document.
func (c *Checks) Covered(d *Doc, root string) []error {
	var errs []error
	for _, n := range d.Unchecked {
		errs = append(errs, fmt.Errorf("line %d: a \"Check:\" sentence has no check marker", n))
	}
	declared := map[string]bool{}
	for _, ids := range c.Scenarios {
		for _, id := range ids {
			declared[id] = true
		}
	}
	for id, tests := range c.Tests {
		for _, t := range tests {
			m := testName.FindStringSubmatch(t)
			if m == nil {
				errs = append(errs, fmt.Errorf("check %s: %q is not \"PATH TestName\"", id, t))
				continue
			}
			src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(m[1])))
			if err != nil || !regexp.MustCompile(`(?m)^func `+m[2]+`\(t \*testing\.T\)`).Match(src) {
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
