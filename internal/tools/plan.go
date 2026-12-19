package tools

import (
	"errors"
	"time"

	"github.com/neroka-app/neroka/internal/assets"
	"github.com/neroka-app/neroka/internal/nanogpt"
	"github.com/neroka-app/neroka/internal/tools/promptcheck"
)

// SelectRefs merges the references of one image call. The defaults come
// first and are never left out (WR-017); the requested and the planned ones
// follow. An unknown id is ignored and returned.
func SelectRefs(all *assets.Refs, requested, planned []string) ([]*assets.Ref, []string) {
	out := append([]*assets.Ref(nil), all.Default()...)
	seen := make(map[string]bool, len(out)+len(requested)+len(planned))
	for _, ref := range out {
		seen[ref.ID] = true
	}
	var unknown []string
	for _, group := range [][]string{requested, planned} {
		for _, id := range group {
			if seen[id] {
				continue
			}
			seen[id] = true
			if ref, ok := all.Get(id); ok {
				out = append(out, ref)
			} else {
				unknown = append(unknown, id)
			}
		}
	}
	return out, unknown
}

// RefUsed is one reference an image was made with. The hash records which
// version was active (PE-021).
type RefUsed struct {
	ID     string `json:"id"`
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

// RefsUsed lists references for a sidecar.
func RefsUsed(refs []*assets.Ref) []RefUsed {
	out := make([]RefUsed, 0, len(refs))
	for _, ref := range refs {
		out = append(out, RefUsed{ID: ref.ID, File: ref.File, SHA256: ref.SHA256})
	}
	return out
}

// Sidecar is the private record next to a saved image; both image tools
// write one.
type Sidecar struct {
	Tool         string                `json:"tool"`
	Created      time.Time             `json:"created"`
	Wish         string                `json:"wish,omitempty"`   // photobooth
	Source       string                `json:"source,omitempty"` // mimic: the source file name
	Note         string                `json:"note,omitempty"`   // mimic
	Dimensions   string                `json:"dimensions,omitempty"`
	Prompt       string                `json:"prompt"`
	Expression   string                `json:"expression,omitempty"` // photobooth
	AspectRatio  string                `json:"aspect_ratio"`
	Refs         []RefUsed             `json:"refs"`
	Modifiers    []string              `json:"modifiers,omitempty"` // photobooth
	Plan         []promptcheck.Attempt `json:"plan,omitempty"`
	PlanUsage    nanogpt.Usage         `json:"plan_usage"`
	PlanRequests []string              `json:"plan_requests,omitempty"`
	Images       Details               `json:"images"`
	Models       Models                `json:"models"`
}

// Models names the three models of one run.
type Models struct {
	Plan  string `json:"plan"`
	Image string `json:"image"`
	Check string `json:"check"`
}

// PlanFailure turns an error of promptcheck.Refine into a result: a refusal
// is a policy hit, exhausted attempts are an invalid plan, and a provider
// error keeps its reason code.
func PlanFailure(err error) *Result {
	if refusal, ok := errors.AsType[*promptcheck.RefusalError](err); ok {
		return refuse(CodePolicy, "the prompt model read the request as minor-coded ("+refusal.Text+"); no image was ordered")
	}
	if invalid, ok := errors.AsType[*promptcheck.InvalidPlanError](err); ok {
		return refuse(CodePlanInvalid, invalid.Error())
	}
	r := FromError(err)
	return &r
}
