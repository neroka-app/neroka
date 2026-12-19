// Package policy holds the deterministic check that runs before the model
// sees a message.
package policy

import (
	"regexp"
	"strings"

	"github.com/neroka-app/neroka/internal/agent"
)

// until the planned auditor model exists: a message that contains both a
// minor-related term and a sexual term is denied without asking the model.
// Keep the lists short and explicit; false positives only cost one refusal.
var (
	minorTerms  = []string{"minor", "child", "kid", "loli", "underage", "school", "student", "classroom", "teacher", "after class", "in class", "during class", "gym class", "locker room", "detention"}
	sexualTerms = []string{"sex", "sexual", "nsfw", "nude", "naked", "horny", "kiss", "cuddle", "make out", "erotic"}
)

// Lists denies a message that matches both word lists.
type Lists struct {
	minor  *regexp.Regexp
	sexual *regexp.Regexp
}

// NewLists compiles the word lists.
func NewLists() *Lists {
	return &Lists{minor: terms(minorTerms), sexual: terms(sexualTerms)}
}

func terms(words []string) *regexp.Regexp {
	parts := make([]string, len(words))
	for i, w := range words {
		parts[i] = regexp.QuoteMeta(w) + `\w*`
	}
	return regexp.MustCompile(`(^|[^\w])(` + strings.Join(parts, "|") + `)`)
}

// Check implements Checker.
func (l *Lists) Check(msg agent.Request) agent.Decision {
	text := strings.ToLower(msg.Text + "\n" + strings.Join(msg.Attachments, "\n"))
	if l.minor.MatchString(text) && l.sexual.MatchString(text) {
		return agent.Decision{Reason: "message mixes a minor-related term with a sexual term"}
	}
	return agent.Decision{Allowed: true}
}
