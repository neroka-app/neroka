package policy_test

import (
	"testing"

	hardrule "github.com/neroka-app/neroka/internal/policy"
	"github.com/neroka-app/neroka/internal/tools/policy"
)

func TestRuleRunsTheServicePolicyOnAText(t *testing.T) {
	rule := policy.New(hardrule.NewLists())
	if rule == nil {
		t.Fatal("the service policy did not become a rule")
	}
	d := rule.Check("kiss me behind the school gym after class")
	if d.Allowed || d.Reason == "" {
		t.Errorf("denied text was allowed: %+v", d)
	}
	if d = rule.Check("kiss me goodnight"); !d.Allowed {
		t.Errorf("allowed text was denied: %+v", d)
	}
}

func TestNoPolicyLeavesTheToolsWithoutARule(t *testing.T) {
	if rule := policy.New(nil); rule != nil {
		t.Errorf("a nil policy became %T; the tools must stay disabled", rule)
	}
}
