// Package loupe is Neroka's eyes: the describer model looks at images and
// answers a question, and it gives the structured verdict that gates every
// generated image before the image is kept or sent.
package loupe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neroka-app/neroka/internal/assets"
	"github.com/neroka-app/neroka/internal/nanogpt"
	"github.com/neroka-app/neroka/internal/tools"
	"github.com/neroka-app/neroka/internal/tools/promptcheck"
)

// Settings of a describer call: the original's, unless said.
const (
	// Name is the ledger name of a description.
	Name = "loupe"
	// Effort is the describer's reasoning effort.
	Effort = "max"
	// Temperature of a description. A check runs at zero.
	Temperature = 0.7
	// MaxTokens is the budget of one answer, reasoning included. The
	// original's 2048 cut answers off at effort max, where the reasoning
	// alone takes some two thousand tokens (seen live).
	MaxTokens = 8192
	// MaxImages is how many images one look takes.
	MaxImages = 8
	// DefaultQuestion is asked when none is given.
	DefaultQuestion = "No specific question: give a full description."
	// ReviewRequest asks for the scored review on top of the check (RE-041).
	ReviewRequest = "Return the JSON object. Also review Image 1 as a photo: give score " +
		"(0 to 100; 100 is a believable, well-composed photo with correct anatomy and a clear likeness) " +
		"and advice (one sentence on what would improve it)."
)

// Input is one look, as the model or the command line gives it.
type Input struct {
	Images   []string `description:"Paths of the images to look at, in order; jpeg, png, webp or gif." json:"images"`
	Question string   `description:"What to answer about them. Empty: a full description."             json:"question,omitempty"`
}

// Loupe is the describer, with the check built on it.
type Loupe struct {
	core    *tools.Core
	prompts assets.Prompts
}

// New builds the describer on the core, with its prompt fragments.
func New(core *tools.Core, prompts assets.Prompts) *Loupe {
	return &Loupe{core: core, prompts: prompts}
}

// Description is the answer to one look.
type Description struct {
	tools.Result
	Answer    string        `json:"answer"` // the whole answer
	Question  string        `json:"question,omitempty"`
	Images    []string      `json:"images"`
	Usage     nanogpt.Usage `json:"usage"`
	RequestID string        `json:"request_id,omitempty"`
	LatencyMS int64         `json:"latency_ms"`
}

// Text is what goes into the chat model's context: at most 600 characters.
func (d Description) Text() string { return tools.Clip(d.Answer) }

// Look sends images to the describer and returns its answer. The images are
// labelled Image 1, Image 2, ... in order, by name.
func (l *Loupe) Look(ctx context.Context, images []tools.Image, question string) Description {
	started := time.Now()
	d := Description{Question: strings.TrimSpace(question), Images: names(images)}
	if refused := l.refused(len(images)); refused != nil {
		d.Result = *refused
		return d
	}
	asked := d.Question
	if asked == "" {
		asked = DefaultQuestion
	}
	labels := make([]string, 0, len(images))
	urls := make([]string, 0, len(images))
	for i, img := range images {
		labels = append(labels, fmt.Sprintf("Image %d: %s", i+1, img.Name))
		urls = append(urls, img.DataURL())
	}
	system := assets.Render(l.prompts.System, nil) + "\n\n" + addendum + "\n"
	user := assets.Render(l.prompts.User, map[string]string{
		"{{IMAGES}}":   strings.Join(labels, "\n"),
		"{{QUESTION}}": asked,
	})
	res, err := l.core.Chat(ctx, Name, nanogpt.ChatRequest{
		Model:           l.core.DescriberModel,
		Messages:        []nanogpt.Message{nanogpt.Text("system", system), nanogpt.WithImages("user", user, urls...)},
		MaxTokens:       MaxTokens,
		Temperature:     Temperature,
		ReasoningEffort: Effort,
	})
	d.LatencyMS = time.Since(started).Milliseconds()
	if err != nil {
		d.Result = tools.FromError(err)
		return d
	}
	d.OK = true
	if res.Truncated {
		d.Result = tools.Fail("truncated", "the answer was cut off at "+strconv.Itoa(MaxTokens)+" tokens; what came back is kept")
	}
	d.Answer, d.Usage, d.RequestID = res.Content, res.Usage, res.RequestID
	return d
}

// Describe reads image files and looks at them.
func (l *Loupe) Describe(ctx context.Context, paths []string, question string) Description {
	images := make([]tools.Image, 0, len(paths))
	for _, path := range paths {
		img, err := tools.ReadImage(path)
		if err != nil {
			return Description{
				Result:   tools.Fail(tools.CodeInvalidInput, err.Error()),
				Question: strings.TrimSpace(question),
				Images:   paths,
			}
		}
		images = append(images, img)
	}
	return l.Look(ctx, images, question)
}

// Gate checks one generated image against the identity reference. It is the
// quality gate of photobooth and mimic (WR-028): the identity verdict, the
// visible defects, and whether the person reads as minor-coded.
func (l *Loupe) Gate(ctx context.Context, req tools.GateRequest) (tools.Verdict, error) {
	if refused := l.core.Refused(); refused != nil {
		return tools.Verdict{}, errors.New(refused.Reason)
	}
	request := "Return the JSON object."
	if req.Review {
		request = ReviewRequest
	}
	user := assets.Render([]string{gateUser}, map[string]string{"{{REQUEST}}": request})
	res, err := l.core.Chat(ctx, req.Tool, nanogpt.ChatRequest{
		Model: l.core.DescriberModel,
		Messages: []nanogpt.Message{
			nanogpt.Text("system", gateSystem),
			nanogpt.WithImages("user", user, dataURL(req.Image), dataURL(req.Reference)),
		},
		MaxTokens:       MaxTokens,
		Temperature:     0,
		ReasoningEffort: Effort,
	})
	if err != nil {
		return tools.Verdict{}, err
	}
	if res.Truncated {
		return tools.Verdict{}, invalid("the check's answer was cut off by max_tokens")
	}
	return parseVerdict(res.Content)
}

// refused reports why a look cannot be made.
func (l *Loupe) refused(count int) *tools.Result {
	switch {
	case count == 0:
		return refuse(tools.CodeInvalidInput, "no image was given")
	case count > MaxImages:
		return refuse(tools.CodeInvalidInput, fmt.Sprintf("%d images were given; one look takes %d", count, MaxImages))
	}
	return l.core.Refused()
}

func refuse(code, reason string) *tools.Result {
	return &tools.Result{ReasonCode: code, Reason: reason}
}

func names(images []tools.Image) []string {
	out := make([]string, 0, len(images))
	for _, img := range images {
		out = append(out, img.Name)
	}
	return out
}

// dataURL prepares image bytes for the provider; a type that cannot be
// sniffed is sent as png and left for the provider to judge.
func dataURL(data []byte) string {
	img := tools.Image{Data: data, MIME: "image/png"}
	if mime, ok := assets.SniffMIME(data); ok {
		img.MIME = mime
	}
	return img.DataURL()
}

// parseVerdict reads the check's JSON answer. A verdict without an explicit
// identity_match, hair_match, eyes_match or minor_coded is invalid: the gate
// never passes on a guess. A minor-coded verdict names its cue; one without
// a cue is not one.
func parseVerdict(content string) (tools.Verdict, error) {
	obj, err := promptcheck.Object(content)
	if err != nil {
		return tools.Verdict{}, invalid("the check answered without a JSON object")
	}
	match, err := truth(obj["identity_match"])
	if err != nil {
		return tools.Verdict{}, invalid("the check answered without a usable identity_match")
	}
	hair, err := truth(obj["hair_match"])
	if err != nil {
		return tools.Verdict{}, invalid("the check answered without a usable hair_match")
	}
	eyes, err := truth(obj["eyes_match"])
	if err != nil {
		return tools.Verdict{}, invalid("the check answered without a usable eyes_match")
	}
	minor, err := truth(obj["minor_coded"])
	if err != nil {
		return tools.Verdict{}, invalid("the check answered without a usable minor_coded")
	}
	cue := promptcheck.String(obj, "minor_cue")
	minor = minor && cue != ""
	var score float64
	if json.Unmarshal(obj["score"], &score) != nil {
		score = 0
	}
	var age int
	if json.Unmarshal(obj["apparent_age"], &age) != nil || age < 0 {
		age = 0
	}
	return tools.Verdict{
		IdentityMatch: match,
		HairMatch:     hair,
		EyesMatch:     eyes,
		Differences:   promptcheck.String(obj, "differences"),
		Defects:       defects(obj["defects"]),
		MinorCoded:    minor,
		MinorCue:      cue,
		ApparentAge:   age,
		MinorNote:     promptcheck.String(obj, "minor_note"),
		Summary:       promptcheck.String(obj, "summary"),
		Score:         int(score),
		Advice:        promptcheck.String(obj, "advice"),
	}, nil
}

func invalid(message string) error {
	return &nanogpt.Error{Reason: nanogpt.ReasonInvalidResponse, Message: message}
}

// truth reads a boolean, or one of the words a model writes for it.
func truth(raw json.RawMessage) (bool, error) {
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b, nil
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return false, errNotBoolean
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "yes", "1":
		return true, nil
	case "false", "no", "0":
		return false, nil
	}
	return false, errNotBoolean
}

// errNotBoolean is a field that should hold a boolean and does not.
var errNotBoolean = errors.New("not a boolean")

// defects reads a list of names, or an object of flags, and keeps the known
// ones.
func defects(raw json.RawMessage) []string {
	var names []string
	if json.Unmarshal(raw, &names) == nil {
		return known(names)
	}
	var flags map[string]bool
	if json.Unmarshal(raw, &flags) != nil {
		return nil
	}
	for name, on := range flags {
		if on {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return known(names)
}

func known(names []string) []string {
	var out []string
	for _, name := range names {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case tools.DefectHands:
			out = append(out, tools.DefectHands)
		case tools.DefectArtefact, "artifact", "artifacts":
			out = append(out, tools.DefectArtefact)
		case tools.DefectText:
			out = append(out, tools.DefectText)
		default:
			// a defect the gate was not asked about is not recorded
		}
	}
	return out
}
