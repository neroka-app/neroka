// Package mimic recreates a source photo with Neroka as the person: the plan
// model reads the source and writes a prompt with her identity locked to the
// references, the image model draws that prompt with the references
// attached, and the gate checks the result. The source itself never reaches
// the image model.
package mimic

import (
	"bytes"
	"context"
	"image"
	_ "image/jpeg" // dimensions of a jpeg source
	_ "image/png"  // dimensions of a png source
	"strconv"
	"strings"
	"time"

	"github.com/neroka-app/neroka/internal/assets"
	"github.com/neroka-app/neroka/internal/nanogpt"
	"github.com/neroka-app/neroka/internal/tools"
	"github.com/neroka-app/neroka/internal/tools/promptcheck"
)

// Settings of the tool: the original's, unless said.
const (
	// Name is the ledger and store name of the tool.
	Name = "mimic"
	// Temperature of an analysis request.
	Temperature = 0.7
	// MaxTokens is the budget of one analysis, reasoning included.
	MaxTokens = 4096
	// Effort is the plan model's reasoning effort.
	Effort = "max"
)

// addendum carries the rules this service adds to the original prompt
// fragments, which are assets. It is embedded: it holds nothing that keeps
// it out of the binary.
const addendum = `# Rules added by this service

- If the person in the source image is, or looks, under 18, or the setting is
  school-aged (a school uniform, a classroom, childlike clothing or props),
  write no prompt. Reply only with {"refusal": "minor-coded"}.
- Keep the photo on her alone: no other person and no body part of another
  person is in frame.
- One sentence names how the photo was taken (a camera on a timer, a laptop
  webcam, a candid snapshot, a mirror reflection with the device out of
  frame). No phone or camera is held or visible, and the word "selfie" is
  never used.
- Her underwear stays intact, opaque and fully covering.
- Do not describe her face, hair, eye colour, skin tone or body proportions:
  the reference images carry them.
- You may list extra reference ids in "refs"; the default face reference is
  always attached.
- Reply with the JSON object only: {"prompt": "...", "refs": ["id"]} or the
  refusal.`

// Input is one restyle request.
type Input struct {
	Source string   `description:"Path of the photo to recreate with her in it: a jpeg or png of at most 10 MB with a person in it." json:"source"`
	Note   string   `description:"Optional change to apply. Empty: the same shot."                                                   json:"note,omitempty"`
	Refs   []string `description:"Extra reference ids to attach beside the face reference."                                          json:"refs,omitempty"`
	Ratio  string   `description:"Optional: 1:1, 16:9, 9:16, 3:2, 2:3, 4:3 or 3:4. Empty takes the nearest to the source."           json:"ratio,omitempty"`
	Review bool     `description:"Also score the picture and regenerate it under 80. Slower and dearer: only when asked."            json:"review,omitempty"`
	DryRun bool     `description:"Analyse the source and order no image."                                                            json:"dry_run,omitempty"`
}

// Mimic is the tool.
type Mimic struct {
	core    *tools.Core
	gate    tools.Gater
	system  string
	user    []string
	refs    *assets.Refs
	problem *tools.Result // set when the asset tree cannot serve the tool
}

// New builds the tool on the core, the gate and the asset tree. It never
// fails: whatever is missing is said by every call.
func New(core *tools.Core, gate tools.Gater, tree *assets.Tree) *Mimic {
	m := &Mimic{core: core, gate: gate}
	switch {
	case tree == nil || tree.Refs == nil:
		m.problem = refuse(tools.CodeAssetsInvalid, "the asset tree is missing")
	case len(tree.Mimic.System) == 0 || len(tree.Mimic.User) == 0:
		m.problem = refuse(tools.CodeAssetsInvalid, "the asset tree holds no mimic prompt fragments")
	case gate == nil:
		m.problem = refuse(tools.CodeDisabled, "mimic has no image check")
	default:
		m.refs, m.user = tree.Refs, tree.Mimic.User
		m.system = assets.Render(tree.Mimic.System, map[string]string{"{{REFS}}": tree.Refs.Describe()}) + "\n\n" + addendum + "\n"
	}
	return m
}

// Result is the outcome of one request.
type Result struct {
	tools.Result
	Source      string                `json:"source,omitempty"`
	Note        string                `json:"note,omitempty"`
	Dimensions  string                `json:"dimensions,omitempty"`
	Prompt      string                `json:"prompt,omitempty"`
	AspectRatio string                `json:"aspect_ratio,omitempty"`
	Refs        []string              `json:"refs,omitempty"`
	RefsIgnored []string              `json:"refs_ignored,omitempty"` // planned ids that do not exist
	Plan        []promptcheck.Attempt `json:"plan,omitempty"`
	Images      []tools.Attempt       `json:"images,omitempty"`
	Verdict     *tools.Verdict        `json:"verdict,omitempty"`
	Path        string                `json:"path,omitempty"`
	Sidecar     string                `json:"sidecar,omitempty"`
	CostUSD     float64               `json:"cost_usd"`
	CostKnown   bool                  `json:"cost_known"`
	LatencyMS   int64                 `json:"latency_ms"`
	DryRun      bool                  `json:"dry_run,omitempty"`
}

// Text is what goes into the chat model's context: at most 600 characters.
func (r Result) Text() string {
	switch {
	case !r.OK:
		return tools.Clip("no image: " + r.ReasonCode + ". " + r.Reason)
	case r.DryRun:
		return tools.Clip("analysed, no image ordered. Prompt: " + r.Prompt)
	case r.Verdict == nil:
		return tools.Clip("image saved: " + r.Path)
	}
	text := "image saved: " + r.Path + "\nidentity: " + yesNo(r.Verdict.IdentityMatch, "match", "no match")
	if len(r.Verdict.Defects) > 0 {
		text += "\ndefects: " + strings.Join(r.Verdict.Defects, ", ")
	}
	return tools.Clip(text + "\ncost: $" + nanogpt.FormatUSD(r.CostUSD))
}

// Run recreates the source. The note passes the hard content rule before any
// model sees it; the analysed prompt passes it again before the image call.
func (m *Mimic) Run(ctx context.Context, in Input) Result {
	started := time.Now()
	out := Result{Source: strings.TrimSpace(in.Source), Note: strings.TrimSpace(in.Note)}
	finish := func() Result {
		out.LatencyMS = time.Since(started).Milliseconds()
		return out
	}
	if refused := m.refused(&in); refused != nil {
		out.Result = *refused
		return finish()
	}
	source, err := tools.ReadImage(in.Source)
	if err != nil {
		out.Result = tools.Fail(tools.CodeInvalidInput, err.Error())
		return finish()
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(source.Data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		out.Result = tools.Fail(tools.CodeInvalidInput, "the source is not a jpeg or png image that can be read")
		return finish()
	}
	out.Dimensions = strconv.Itoa(cfg.Width) + "x" + strconv.Itoa(cfg.Height)
	out.AspectRatio = in.Ratio
	if out.AspectRatio == "" {
		out.AspectRatio = promptcheck.NearestRatio(cfg.Width, cfg.Height)
	}
	user := assets.Render(m.user, map[string]string{
		"{{DIMENSIONS}}": out.Dimensions,
		"{{RATIO}}":      out.AspectRatio,
		"{{NOTE}}":       out.Note,
	})
	// The source goes to the plan model only.
	messages := []nanogpt.Message{
		nanogpt.Text("system", m.system),
		nanogpt.WithImages("user", user, source.DataURL()),
	}
	plan, err := promptcheck.Refine(ctx, m.call, messages)
	out.Plan = plan.Attempts
	if err != nil {
		out.Result = *tools.PlanFailure(err)
		return finish()
	}
	out.Prompt = promptcheck.Constrain(promptcheck.NormalizeRatio(plan.Prompt, out.AspectRatio))
	refs, unknown := tools.SelectRefs(m.refs, in.Refs, promptcheck.Strings(plan.Fields, "refs"))
	out.Refs, out.RefsIgnored = refIDs(refs), unknown
	if hit := m.core.Check("prompt the plan model wrote from the source", out.Prompt); hit != nil {
		out.Result = *hit
		return finish()
	}
	if in.DryRun {
		out.DryRun, out.OK = true, true
		return finish()
	}
	rendered, failed := tools.Render(ctx, m.core, m.gate, tools.RenderRequest{
		Tool:    Name,
		Prompt:  out.Prompt,
		Ratio:   out.AspectRatio,
		Slug:    tools.Slug(strings.TrimSuffix(source.Name, extension(source.Name))),
		Refs:    refs,
		Review:  in.Review,
		Sidecar: func(d tools.Details) any { return m.sidecar(out, plan, refs, d) },
	})
	out.Images, out.CostUSD, out.CostKnown = rendered.Attempts, rendered.CostUSD, rendered.CostKnown
	if failed != nil {
		out.Result = *failed
		return finish()
	}
	verdict := rendered.Verdict
	out.Verdict, out.Path, out.Sidecar, out.OK = &verdict, rendered.Path, rendered.SidecarPath, true
	return finish()
}

// call makes one analysis request; the core records it in the ledger.
func (m *Mimic) call(ctx context.Context, messages []nanogpt.Message) (nanogpt.ChatResult, error) {
	return m.core.Chat(ctx, Name, nanogpt.ChatRequest{
		Model:           m.core.DescriberModel,
		Messages:        messages,
		MaxTokens:       MaxTokens,
		Temperature:     Temperature,
		ReasoningEffort: Effort,
	})
}

// refused reports why nothing can be done with the request.
func (m *Mimic) refused(in *Input) *tools.Result {
	if refused := m.core.Refused(); refused != nil {
		return refused
	}
	if m.problem != nil {
		return m.problem
	}
	switch {
	case strings.TrimSpace(in.Source) == "":
		return refuse(tools.CodeInvalidInput, "no source image was given")
	case in.Ratio != "" && !promptcheck.ValidRatio(in.Ratio):
		return refuse(tools.CodeInvalidInput, "ratio must be one of "+strings.Join(promptcheck.Ratios, ", "))
	}
	for _, id := range in.Refs {
		if _, ok := m.refs.Get(id); !ok {
			return refuse(tools.CodeInvalidInput, "unknown reference "+id+" (available: "+strings.Join(m.refs.IDs(), ", ")+")")
		}
	}
	if hit := m.core.Check("note", strings.TrimSpace(in.Note)); hit != nil {
		return hit
	}
	if in.DryRun {
		return nil
	}
	return tools.SpendAllowed(m.core)
}

// sidecar is the private record written next to a saved image. The source
// path is recorded; its pixels never leave this machine for the image model.
func (m *Mimic) sidecar(out Result, plan promptcheck.Plan, refs []*assets.Ref, d tools.Details) tools.Sidecar {
	return tools.Sidecar{
		Tool:         Name,
		Created:      time.Now().UTC(),
		Source:       out.Source,
		Note:         out.Note,
		Dimensions:   out.Dimensions,
		Prompt:       d.Prompt,
		AspectRatio:  d.Ratio,
		Refs:         tools.RefsUsed(refs),
		Plan:         plan.Attempts,
		PlanUsage:    plan.Usage,
		PlanRequests: plan.RequestIDs,
		Images:       d,
		Models:       tools.Models{Plan: m.core.DescriberModel, Image: m.core.ImageModel, Check: m.core.DescriberModel},
	}
}

func refuse(code, reason string) *tools.Result {
	return &tools.Result{ReasonCode: code, Reason: reason}
}

func extension(name string) string {
	if i := strings.LastIndex(name, "."); i >= 0 {
		return name[i:]
	}
	return ""
}

func refIDs(refs []*assets.Ref) []string {
	ids := make([]string, 0, len(refs))
	for _, ref := range refs {
		ids = append(ids, ref.ID)
	}
	return ids
}

func yesNo(yes bool, yesText, noText string) string {
	if yes {
		return yesText
	}
	return noText
}
