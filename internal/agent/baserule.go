package agent

import (
	"context"
	"fmt"

	"github.com/BlackVS/aicrew/internal/forge"
)

// BaseRuleAPI is what `forge base-rule` asks of a forge; forge.Client is
// the real one.
type BaseRuleAPI interface {
	ReadBaseRule(ctx context.Context, host string, k forge.Kind, token, path string, o forge.BaseRuleOptions) (forge.BaseRuleReport, error)
}

// BaseRule reads the base branch's rule of the repository with this home's
// own forge credential, the member's identity, and answers whether a head
// can reach the branch without the hub's decision and whether the member's
// identity can change the rule (docs/DESIGN-HOST-BOUNDARY.md, section
// 12.2). It only reads: it never sets a rule.
func (f *ForgePR) BaseRule(ctx context.Context, api BaseRuleAPI, o forge.BaseRuleOptions) (forge.BaseRuleReport, error) {
	t, err := f.target(ctx)
	if err != nil {
		return forge.BaseRuleReport{}, err
	}
	if t.holds(o.Branch, o.Check) {
		return forge.BaseRuleReport{}, errHoldsToken
	}
	r, err := api.ReadBaseRule(ctx, t.host, t.kind(), t.token, t.path, o)
	if err != nil {
		return forge.BaseRuleReport{}, fmt.Errorf("read the base branch rule of %s on %s: %w", t.path, t.host, err)
	}
	return r, nil
}
