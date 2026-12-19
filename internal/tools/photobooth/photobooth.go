// Package photobooth turns a short wish into a picture of Neroka: the plan
// model writes the prompt, the image model draws it with her identity
// references attached, and the gate checks the result before it is kept.
package photobooth

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/neroka-app/neroka/internal/assets"
	"github.com/neroka-app/neroka/internal/nanogpt"
	"github.com/neroka-app/neroka/internal/tools"
	"github.com/neroka-app/neroka/internal/tools/promptcheck"
)

// Settings of the booth: the original's, unless said.
const (
	// Name is the ledger and store name of the tool.
	Name = "photobooth"
	// Temperature of a plan request.
	Temperature = 0.7
	// MaxTokens is the budget of one plan, reasoning included.
	MaxTokens = 8192
	// Effort is the plan model's reasoning effort.
	Effort = "max"
	// MinModifiers and MaxModifiers bound how many categories one shot draws.
	MinModifiers = 2
	MaxModifiers = 4
)

// addendum carries the rules this service adds to the original prompt
// fragments, which are assets. It is embedded: it holds nothing that keeps
// it out of the binary.
const addendum = `# Rules added by this service

- If the request shows, or could be read as showing, a person under 18, or a
  school setting such as a school uniform or a classroom, write no prompt.
  Reply only with {"refusal": "minor-coded"}.
- The default face reference is attached to every photo and cannot be left
  out. "refs" may only add reference ids from the list above.
- Reply with the JSON object only.`

// expressions is the pool a random expression is drawn from.
var expressions = []string{
	"cold, dignified and arrogant, piercing gaze, no smile, quiet intensity",
	"calm neutral stare, closed lips, steady direct eye contact",
	"calm and spent, lips closed, dazed afterglow",
	"warm playful genuinely happy soft-eyed smile",
	"genuine laugh, head slightly tilted, eyes crinkled, open smile",
	"gentle warm smile, soft happy expression",
	"tired but happy night-shift half-smile",
	"faint knowing smile, like she knows exactly what she is doing",
	"soft pouty expression, lower lip slightly out, eyes a little wider, gentle gaze",
	"annoyed, longing and slightly stubborn pout, soft pouty lip",
	"slight playful pout with mouth closed, barely out tongue-tip aegyo",
	"mischievous bratty and teasing smirk, one eyebrow slightly raised",
	"smug closed-lip smile, one eyebrow raised, direct confident gaze",
	"playful smirk with tongue, little-devil energy",
	"heavy-lidded half-smirk, I know exactly what this is doing to you",
	"heavy-lidded eyes, lips slightly parted, subtle half-smile, sultry",
	"sleepy teasing half-smile, warm heavy-lidded eyes",
	"winking playful, one eye closed, playful grin",
	"curious head tilt, eyebrows slightly raised, soft curious look",
	"surprised, eyes wide, mouth slightly open, cute startled expression",
	"wide eyes, open mouth, delighted shock",
	"humming, eyes closed, happy relaxed face",
	"unimpressed and arrogant, bored stare, one eyebrow arched",
}

// modifierHeading opens the mood board of random modifiers.
const modifierHeading = "## Optional random modifiers for this shot\n" +
	"Treat these as a loose mood board, not mandatory additions. Use only what strengthens the request " +
	"and the camera story, and skip or soften any modifier that conflicts with the request, with another " +
	"modifier, with the outfit or lighting already described, or with a believable amateur snapshot. " +
	"Never force a modifier in. Keep the identity rules absolute."

// Input is one picture request.
type Input struct {
	Wish             string   `description:"The picture she wants, in a few words: a mood, a place, an outfit, a pose. A general mood, not a shot list. Do not describe her face, hair or body: the booth knows her references." json:"wish"`
	AspectRatio      string   `description:"Optional: 1:1, 16:9, 9:16, 3:2, 2:3, 4:3 or 3:4. Empty lets the prompt designer choose."                                                                                             json:"aspect_ratio,omitempty"`
	Expression       string   `description:"Optional expression for the shot."                                                                                                                                                   json:"expression,omitempty"`
	RandomExpression bool     `description:"Pick a random expression instead of letting the designer choose."                                                                                                                    json:"random_expression,omitempty"`
	Refs             []string `description:"Extra reference ids to attach beside the face reference."                                                                                                                            json:"refs,omitempty"`
	Modifiers        *bool    `description:"Add random modifiers (camera, light, mood, weather, wardrobe). Default: on."                                                                                                         json:"modifiers,omitempty"`
	Review           bool     `description:"Also score the picture and regenerate it under 80. Slower and dearer: only when asked."                                                                                              json:"review,omitempty"`
	DryRun           bool     `description:"Plan the prompt and order no image."                                                                                                                                                 json:"dry_run,omitempty"`
	// StateIdentity is an experiment switch of the developer command: the
	// prompt names her hair and eye colour besides the references. The
	// service leaves it off.
	StateIdentity bool `json:"state_identity,omitempty"`
}

// The experiment switch StateIdentity: the plan request names her hair and
// eyes, and the prompt carries them when the plan leaves them out.
const (
	identityRequest  = "Identity, stated in the prompt itself and not left to the reference images: her hair is copper red, her eyes are blue."
	identitySentence = "Identity: the woman has copper red hair and blue eyes."
)

// statesIdentity reports whether a prompt names her hair and her eyes.
func statesIdentity(prompt string) bool {
	prompt = strings.ToLower(prompt)
	return strings.Contains(prompt, "copper") && strings.Contains(prompt, "blue")
}

// Photobooth is the tool.
type Photobooth struct {
	core      *tools.Core
	gate      tools.Gater
	system    string
	user      []string
	modifiers assets.Modifiers
	refs      *assets.Refs
	problem   *tools.Result // set when the asset tree cannot serve the tool
}

// New builds the booth on the core, the gate and the asset tree. It never
// fails: whatever is missing is said by every call.
func New(core *tools.Core, gate tools.Gater, tree *assets.Tree) *Photobooth {
	b := &Photobooth{core: core, gate: gate}
	switch {
	case tree == nil || tree.Refs == nil:
		b.problem = refuse(tools.CodeAssetsInvalid, "the asset tree is missing")
		return b
	case len(tree.Photobooth.System) == 0 || len(tree.Photobooth.User) == 0 || len(tree.Modifiers.Categories) == 0:
		b.problem = refuse(tools.CodeAssetsInvalid, "the asset tree holds no photobooth prompt fragments or modifiers")
		return b
	case gate == nil:
		b.problem = refuse(tools.CodeDisabled, "photobooth has no image check")
		return b
	}
	b.refs, b.user, b.modifiers = tree.Refs, tree.Photobooth.User, tree.Modifiers
	b.system = assets.Render(tree.Photobooth.System, map[string]string{"{{REFS}}": tree.Refs.Describe()}) + "\n\n" + addendum + "\n"
	return b
}

// Result is the outcome of one request.
type Result struct {
	tools.Result
	Wish        string                `json:"wish"`
	Prompt      string                `json:"prompt,omitempty"`
	Expression  string                `json:"expression,omitempty"`
	AspectRatio string                `json:"aspect_ratio,omitempty"`
	Refs        []string              `json:"refs,omitempty"`
	RefsIgnored []string              `json:"refs_ignored,omitempty"` // planned ids that do not exist
	Modifiers   []string              `json:"modifiers,omitempty"`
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
		return tools.Clip("planned, no image ordered. Prompt: " + r.Prompt)
	case r.Verdict == nil:
		return tools.Clip("image saved: " + r.Path)
	}
	text := "image saved: " + r.Path + "\nidentity: " + yesNo(r.Verdict.IdentityMatch, "match", "no match") +
		"\ndefects: " + list(r.Verdict.Defects)
	if r.Verdict.Score > 0 {
		text += fmt.Sprintf("\nscore: %d/100", r.Verdict.Score)
	}
	return tools.Clip(text + "\ncost: $" + nanogpt.FormatUSD(r.CostUSD))
}

// Run makes the picture. Every refusal and failure comes back as a result
// with a reason code.
func (b *Photobooth) Run(ctx context.Context, in Input) Result {
	started := time.Now()
	out := Result{Wish: strings.TrimSpace(in.Wish)}
	finish := func() Result {
		out.LatencyMS = time.Since(started).Milliseconds()
		return out
	}
	if refused := b.refused(&in); refused != nil {
		out.Result = *refused
		return finish()
	}
	expression := strings.TrimSpace(in.Expression)
	if in.RandomExpression {
		expression = expressions[rand.IntN(len(expressions))]
	}
	chosen := drawModifiers(b.modifiers, in.Modifiers)
	for _, m := range chosen {
		out.Modifiers = append(out.Modifiers, m.Category+"/"+m.ID)
	}
	request := out.Wish
	if in.StateIdentity {
		request += "\n" + identityRequest
	}
	messages := []nanogpt.Message{
		nanogpt.Text("system", b.system),
		nanogpt.Text("user", assets.Render(b.user, map[string]string{
			"{{REQUEST}}":    request,
			"{{EXPRESSION}}": expression,
			"{{MODIFIERS}}":  modifierBlock(chosen),
		}, "{{EXPRESSION}}")),
	}
	plan, err := promptcheck.Refine(ctx, b.call, messages, promptcheck.BoothRules)
	out.Plan = plan.Attempts
	if err != nil {
		out.Result = *tools.PlanFailure(err)
		return finish()
	}
	out.Expression = finalExpression(expression, promptcheck.String(plan.Fields, "expression"))
	out.AspectRatio = aspectRatio(in.AspectRatio, promptcheck.String(plan.Fields, "aspect_ratio"))
	prompt := promptcheck.NormalizeRatio(plan.Prompt, out.AspectRatio)
	if !strings.Contains(strings.ToLower(prompt), strings.ToLower(out.Expression)) {
		prompt = promptcheck.Append(prompt, "Expression: "+strings.Trim(out.Expression, ". ")+".")
	}
	if in.StateIdentity && !statesIdentity(prompt) {
		prompt = promptcheck.Append(prompt, identitySentence)
	}
	out.Prompt = promptcheck.Constrain(prompt)
	refs, unknown := tools.SelectRefs(b.refs, in.Refs, promptcheck.Strings(plan.Fields, "refs"))
	out.Refs, out.RefsIgnored = refIDs(refs), unknown
	if hit := b.core.Check("prompt the plan model wrote", prompt); hit != nil {
		out.Result = *hit
		return finish()
	}
	if in.DryRun {
		out.DryRun, out.OK = true, true
		return finish()
	}
	rendered, failed := tools.Render(ctx, b.core, b.gate, tools.RenderRequest{
		Tool:    Name,
		Prompt:  out.Prompt,
		Ratio:   out.AspectRatio,
		Slug:    tools.Slug(out.Wish),
		Refs:    refs,
		Review:  in.Review,
		Sidecar: func(d tools.Details) any { return b.sidecar(out, plan, refs, d) },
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

// call makes one plan request; the core records it in the ledger.
func (b *Photobooth) call(ctx context.Context, messages []nanogpt.Message) (nanogpt.ChatResult, error) {
	return b.core.Chat(ctx, Name, nanogpt.ChatRequest{
		Model:           b.core.DescriberModel,
		Messages:        messages,
		MaxTokens:       MaxTokens,
		Temperature:     Temperature,
		ReasoningEffort: Effort,
	})
}

// refused reports why nothing can be done with the request. The wish passes
// the hard content rule here, before any model sees it.
func (b *Photobooth) refused(in *Input) *tools.Result {
	if refused := b.core.Refused(); refused != nil {
		return refused
	}
	if b.problem != nil {
		return b.problem
	}
	in.Wish = strings.TrimSpace(in.Wish)
	switch {
	case in.Wish == "":
		return refuse(tools.CodeInvalidInput, "the wish is empty: say in a few words what the picture should show")
	case in.Expression != "" && in.RandomExpression:
		return refuse(tools.CodeInvalidInput, "an expression and a random expression were both requested")
	case in.AspectRatio != "" && !promptcheck.ValidRatio(in.AspectRatio):
		return refuse(tools.CodeInvalidInput, "aspect_ratio must be one of "+strings.Join(promptcheck.Ratios, ", "))
	}
	for _, id := range in.Refs {
		if _, ok := b.refs.Get(id); !ok {
			return refuse(tools.CodeInvalidInput, "unknown reference "+id+" (available: "+strings.Join(b.refs.IDs(), ", ")+")")
		}
	}
	if hit := b.core.Check("wish", in.Wish); hit != nil {
		return hit
	}
	if in.DryRun {
		return nil
	}
	return tools.SpendAllowed(b.core)
}

// sidecar is the private record written next to a saved image.
func (b *Photobooth) sidecar(out Result, plan promptcheck.Plan, refs []*assets.Ref, d tools.Details) tools.Sidecar {
	return tools.Sidecar{
		Tool:         Name,
		Created:      time.Now().UTC(),
		Wish:         out.Wish,
		Prompt:       d.Prompt,
		Expression:   out.Expression,
		AspectRatio:  d.Ratio,
		Refs:         tools.RefsUsed(refs),
		Modifiers:    out.Modifiers,
		Plan:         plan.Attempts,
		PlanUsage:    plan.Usage,
		PlanRequests: plan.RequestIDs,
		Images:       d,
		Models:       tools.Models{Plan: b.core.DescriberModel, Image: b.core.ImageModel, Check: b.core.DescriberModel},
	}
}

func refuse(code, reason string) *tools.Result {
	return &tools.Result{ReasonCode: code, Reason: reason}
}

// finalExpression is the expression of the shot: the forced one, else the
// planned one, else a random one.
func finalExpression(forced, planned string) string {
	if forced = strings.TrimSpace(forced); forced != "" {
		return forced
	}
	if planned = strings.TrimSpace(planned); planned != "" {
		return planned
	}
	return expressions[rand.IntN(len(expressions))]
}

// aspectRatio is the requested one, else a valid planned one, else the
// default.
func aspectRatio(requested, planned string) string {
	if requested == "" {
		requested = planned
	}
	if !promptcheck.ValidRatio(requested) {
		return promptcheck.DefaultRatio
	}
	return requested
}

func refIDs(refs []*assets.Ref) []string {
	ids := make([]string, 0, len(refs))
	for _, ref := range refs {
		ids = append(ids, ref.ID)
	}
	return ids
}

// drawModifiers picks one modifier from MinModifiers to MaxModifiers
// distinct categories, unless modifiers are off.
func drawModifiers(pool assets.Modifiers, on *bool) []assets.Modifier {
	if on != nil && !*on || len(pool.Categories) == 0 {
		return nil
	}
	categories := slices.Clone(pool.Categories)
	rand.Shuffle(len(categories), func(i, j int) { categories[i], categories[j] = categories[j], categories[i] })
	count := min(MinModifiers+rand.IntN(MaxModifiers-MinModifiers+1), len(categories))
	out := make([]assets.Modifier, 0, count)
	for _, category := range categories[:count] {
		list := pool.In(category)
		out = append(out, list[rand.IntN(len(list))])
	}
	return out
}

// modifierBlock renders the mood board of the drawn modifiers.
func modifierBlock(chosen []assets.Modifier) string {
	if len(chosen) == 0 {
		return ""
	}
	lines := make([]string, 0, len(chosen)+1)
	lines = append(lines, modifierHeading)
	for _, m := range chosen {
		lines = append(lines, fmt.Sprintf("- [%s/%s] %s", m.Category, m.ID, m.Body))
	}
	return strings.Join(lines, "\n")
}

func yesNo(yes bool, yesText, noText string) string {
	if yes {
		return yesText
	}
	return noText
}

func list(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	return strings.Join(items, ", ")
}
