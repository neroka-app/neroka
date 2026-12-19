// Package policy connects the service's hard content rule to the image
// tools: the rule the chat turn runs on a message is run on a wish, a note
// and a written prompt before any model sees them.
package policy

import (
	"github.com/neroka-app/neroka/internal/agent"
	"github.com/neroka-app/neroka/internal/tools"
)

type rule struct{ policy agent.Policy }

// New makes the tools' rule out of the service's policy. Without one the
// tools stay disabled: the nil is passed on for the core to refuse.
func New(p agent.Policy) tools.Rule {
	if p == nil {
		return nil
	}
	return rule{policy: p}
}

// Check implements tools.Rule.
func (r rule) Check(text string) tools.Decision {
	d := r.policy.Check(agent.Request{Text: text})
	return tools.Decision{Allowed: d.Allowed, Reason: d.Reason}
}
