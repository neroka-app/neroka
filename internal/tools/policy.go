package tools

// Decision of a Rule.
type Decision struct {
	Allowed bool
	Reason  string // set when denied
}

// Rule is the service's hard content rule, seen by the tools as a check of a
// text. The tools call it before anything reaches a model: on the wish, and
// again on the prompt a model wrote, before the image call.
type Rule interface {
	Check(text string) Decision
}
