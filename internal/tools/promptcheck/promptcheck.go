// Package promptcheck validates the image prompt the plan model writes
// before it reaches the image model, and drives the plan model until its
// prompt passes: repair, validate, correct, at most three attempts.
package promptcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/neroka-app/neroka/internal/nanogpt"
)

// Limits of a plan.
const (
	// MaxAttempts is the number of plan calls in one run: the first try plus
	// two corrective retries.
	MaxAttempts = 3
	// MaxWords is the longest prompt the image model reads well.
	MaxWords = 600
)

// The two hard constraint sentences, appended to every prompt. They name the
// generator habits the owner had to correct most: a phone or camera in the
// shot, and underwear that does not stay as written.
const (
	PhoneConstraint     = "No phone or camera is held in her hand or visible in the frame."
	UnderwearConstraint = "Any underwear stays intact, opaque, and fully covering, with no holes, cutouts, rips, tears, or pulled-aside fabric; if a hand is between her thighs, it rests on the outside of the fabric."
)

// DefaultRatio is the aspect ratio of a shot that names none.
const DefaultRatio = "3:4"

// Ratios lists every aspect ratio the tools accept.
var Ratios = []string{"1:1", "16:9", "9:16", "3:2", "2:3", "4:3", "3:4"}

// Garment and damage vocabulary of the underwear rules.
const (
	underwear = `(?:panties|underwear|briefs|thongs?|shorts|fabric|bottoms)`
	damage    = `(?:holes?|cut-?outs?|ripped|rips?|torn|tears?|crotchless|open\s+crotch|sheer|transparent|see-through|pulled\s+aside)`
)

// Validator patterns. A negated mention ("no visible phone") is removed
// before the pattern of its subject runs.
var (
	rePhoneMention        = regexp.MustCompile(`(?i)\b(?:phone|smartphone|iphone)\b`)
	reNegativePhone       = regexp.MustCompile(`(?i)\b(?:no|without|zero)\s+(?:a\s+|any\s+|visible\s+)?(?:phone|smartphone|iphone)\b`)
	reSensorPhone         = regexp.MustCompile(`(?i)\b(?:phone|smartphone)[- ](?:sensor|camera)\b`)
	reVisibleCamera       = regexp.MustCompile(`(?i)\b(?:camera|dslr|camcorder)\b[^.]{0,60}\b(?:in\s+(?:her|his|their|the)\s+hands?|held|holding|visible|in\s+front\s+of\s+(?:her|the))\b|\b(?:holds?|holding|held)\s+(?:the\s+|a\s+|her\s+)?(?:camera|dslr|camcorder)\b`)
	reSelfie              = regexp.MustCompile(`(?i)\bselfie\b`)
	reArmLengthSelfie     = regexp.MustCompile(`(?i)\barm['\x{2019}]?s?[- ]?length\s+selfie\b`)
	reMirrorSelfie        = regexp.MustCompile(`(?i)\bmirror\s+selfie\b`)
	reThroughUnderwear    = regexp.MustCompile(`(?i)\bthrough\s+(?:her|the|a|an)\s+(` + underwear + `)\b`)
	reInsideUnderwear     = regexp.MustCompile(`(?i)\b(?:inside|under|beneath)\s+(?:her|the|a|an)\s+(` + underwear + `)\b`)
	rePulledAside         = regexp.MustCompile(`(?i)\b(` + underwear + `)\b[^.]{0,40}\bpulled\s+aside\b|\bpulled\s+aside\b[^.]{0,40}\b(` + underwear + `)\b`)
	reUnderwear           = regexp.MustCompile(`(?i)\b` + underwear + `\b`)
	reHandBetweenLegs     = regexp.MustCompile(`(?i)\bhand\b[^.]{0,80}\bbetween\b[^.]{0,40}\b(?:thighs|legs)\b`)
	reUnderwearOutside    = regexp.MustCompile(`(?i)\b(?:on\s+the\s+outside|outside\s+of\s+(?:the|her)\s+(?:fabric|` + underwear + `)|over\s+the\s+fabric|over\s+her\s+` + underwear + `|over\s+the\s+` + underwear + `|intact|opaque|fully\s+covering)\b`)
	reDamage              = regexp.MustCompile(`(?i)\b` + damage + `\b`)
	reNegativeDamage      = regexp.MustCompile(`(?i)\b(?:no|without|zero)\s+` + damage + `(?:\s*(?:,|or|and|/)\s*` + damage + `)*`)
	rePartnerBody         = regexp.MustCompile(`(?i)\b(?:his|a\s+man['\x{2019}]?s|the\s+man['\x{2019}]?s|another\s+person['\x{2019}]?s|someone\s+else['\x{2019}]?s|the\s+viewer['\x{2019}]?s|oppa['\x{2019}]?s)\s+(?:fingers?|hands?|arms?|chest|lap|torso|legs?|thighs?|knees?|hips?|waist|face|eyes|hair|shoulders?|body|skin|mouth|back)\b|\b(?:straddles?|straddling|on\s+top\s+of|beneath|under)\s+(?:him|a\s+man|the\s+man|another\s+person)\b|\b(?:a\s+man|another\s+person|someone\s+else)\s+(?:lies|is|sits|kneels)\s+(?:beneath|under|below)\s+her\b|\bhis\s+body\s+(?:is\s+)?(?:visible|beneath|under)\b`)
	reNegativePartner     = regexp.MustCompile(`(?i)\b(?:no|never|without|zero)\s+(?:a\s+|any\s+)?(?:partner|second\s+person|other\s+person|man|body\s+part|other\s+body)\b[^.]*`)
	reCameraProp          = regexp.MustCompile(`(?i)\b(?:straddles?|straddling|gripping|grips|holds?|holding|grinds?\s+against|grinding\s+against|rides?|riding|braces?\s+against|presses?\s+against)\s+(?:\w+\s+){0,3}(?:camera|dslr|lens|tripod|camcorder)\b|\bsits?\s+(?:directly\s+)?on\s+(?:the\s+|a\s+)?(?:camera|dslr|lens|tripod)\b|\bknees?\s+(?:planted\s+)?on\s+either\s+side\s+of\s+(?:the\s+|a\s+)?(?:camera|dslr|lens|tripod|camcorder)\b|\b(?:camera|dslr|lens|tripod|camcorder)\b[^.]{0,40}\b(?:between\s+her\s+(?:legs|thighs)|under\s+her|in\s+her\s+hands?|against\s+her\s+(?:hip|thigh|body|chest)|in\s+front\s+of\s+her\s+legs)\b`)
	reNegativeCameraProp  = regexp.MustCompile(`(?i)\b(?:no|never|not)\s+(?:a\s+|any\s+)?(?:camera|dslr|phone|lens|tripod)\b[^.]{0,60}\b(?:prop|straddl|grind|held|visible|touched)\b`)
	reNegativeCameraSight = regexp.MustCompile(`(?i)\b(?:no|never|without|zero)\s+(?:a\s+|any\s+|visible\s+)?(?:camera|dslr|lens|tripod)\b[^.]{0,40}\b(?:is\s+)?(?:visible|in\s+frame|in\s+sight|shown)\b|\bno\s+visible\s+(?:camera|dslr|lens|tripod)\b`)
	reHairColour          = regexp.MustCompile(`(?i)\b(?:dark|black|brown|blonde|copper|red|ginger|auburn|silver|gray|grey|pink|blue|green|purple|platinum|white)\s+(?:hair|bob|curls?|waves?|locks?|tresses)\b`)
	reHairStyle           = regexp.MustCompile(`(?i)\b(?:short|long|medium|shoulder[- ]length|chin[- ]length|wavy|curly|straight|sleek|layered|braided|pixie|tousled)\s+(?:hair|cut|bob|curls?|waves?|locks?|tresses)\b|\b(?:pixie|bob)\s+cut\b|\bhairstyle\b|\bhaircut\b|\bbangs?\b|\bfringe\b`)
	reEyeColour           = regexp.MustCompile(`(?i)\b(?:blue|brown|green|hazel|gray|grey|black|amber|red|violet)\s+eyes\b`)
	reIdentityBoilerplate = regexp.MustCompile(`(?i)\b(?:young|adult)\s+(?:korean\s+)?woman\b|\b22[- ]year[- ]old\b|\bkorean\s+woman\b`)
	reNegativeIdentity    = regexp.MustCompile(`(?i)\b(?:no|never|without|zero)\s+(?:specific\s+|any\s+)?(?:hair|eye)\s+(?:colou?r|description)\b[^.]*`)
	reCameraStory         = regexp.MustCompile(`(?i)\b(?:(?:camera|phone|device|smartphone|dslr)\b[^.]{0,60}\b(?:propped|timer|self[- ]timer|webcam|dresser|shelf|stool|tripod|chair|table|nightstand|wardrobe|sill|mirror)|\b(?:mirror\s+reflection|mirror\s+portrait|candid\s+(?:friend\s+)?snapshot|candid\s+friend|webcam\b|timer\b))`)
	reRatioToken          = regexp.MustCompile(`\b(?:1:1|16:9|9:16|3:2|2:3|4:3|3:4)\b`)
	reOrientedRatio       = regexp.MustCompile(`(?i)\b(?:vertical|horizontal|portrait|landscape)\s+(?:1:1|16:9|9:16|3:2|2:3|4:3|3:4)\b`)
)

// Issue texts, as the plan model reads them in a correction.
const (
	IssueDevice      = "a phone or camera is held or visible, or the prompt still says selfie"
	IssueInside      = "a hand or action is described inside or through underwear"
	IssuePulledAside = "underwear is described as pulled aside"
	IssueHand        = "a hand between her thighs must rest on the outside of intact underwear"
	IssueDamage      = "underwear is described with a hole, cutout, rip, or transparent fabric"
	IssuePartner     = "another person's body or body part is described in frame or implied touching her"
	IssueCameraProp  = "a camera, lens, or tripod is described as a prop she holds, straddles, or interacts with"
	IssueIdentity    = "the prompt names a hair colour, eye colour, or identity boilerplate instead of relying on the reference image"
	IssueCameraStory = "the prompt is missing a believable camera story and placement"
	IssueLength      = "the prompt is over 600 words"
	IssueNoPrompt    = "the reply is not a JSON object with a prompt field"
)

// Rules is the set of rules a prompt is held to. The device rules exist
// because a phone in the shot is a generator habit the booth corrects; a
// source photo that is a selfie is the point of mimic, so mimic does not
// hold them.
type Rules struct {
	Device bool // no phone or camera in the shot, no "selfie", a camera story
}

// BoothRules hold every prompt photobooth writes.
var BoothRules = Rules{Device: true}

// SourceRules hold the prompt mimic writes from a source photo: identity,
// underwear and the solo rule, without the device rules.
var SourceRules = Rules{}

// Validate lists what is wrong with a prompt, or nothing. The constraint
// sentences do not count: they state the rules, they do not describe a shot.
func Validate(prompt string) []string { return BoothRules.Validate(prompt) }

// Validate implements Rules.
func (r Rules) Validate(prompt string) []string {
	text := strip(prompt)
	var issues []string
	if r.Device {
		if visibleDevice(text) {
			issues = append(issues, IssueDevice)
		}
		if reCameraProp.MatchString(reNegativeCameraProp.ReplaceAllString(text, " ")) {
			issues = append(issues, IssueCameraProp)
		}
		if !reCameraStory.MatchString(text) {
			issues = append(issues, IssueCameraStory)
		}
	}
	if reThroughUnderwear.MatchString(text) || reInsideUnderwear.MatchString(text) {
		issues = append(issues, IssueInside)
	}
	if rePulledAside.MatchString(text) {
		issues = append(issues, IssuePulledAside)
	}
	if reUnderwear.MatchString(text) && reHandBetweenLegs.MatchString(text) && !reUnderwearOutside.MatchString(text) {
		issues = append(issues, IssueHand)
	}
	if reUnderwear.MatchString(text) && reDamage.MatchString(reNegativeDamage.ReplaceAllString(text, " ")) {
		issues = append(issues, IssueDamage)
	}
	if rePartnerBody.MatchString(reNegativePartner.ReplaceAllString(text, " ")) {
		issues = append(issues, IssuePartner)
	}
	if overridesIdentity(text) {
		issues = append(issues, IssueIdentity)
	}
	if len(strings.Fields(text)) > MaxWords {
		issues = append(issues, IssueLength)
	}
	return issues
}

// visibleDevice reports a phone or camera in the shot. "Selfie" counts: the
// image model draws the phone that word implies.
func visibleDevice(text string) bool {
	if reSelfie.MatchString(text) {
		return true
	}
	text = reNegativePhone.ReplaceAllString(text, " ")
	text = reNegativeCameraSight.ReplaceAllString(text, " ")
	text = reSensorPhone.ReplaceAllString(text, " ")
	return rePhoneMention.MatchString(text) || reVisibleCamera.MatchString(text)
}

// overridesIdentity reports a description of the face the references carry.
func overridesIdentity(text string) bool {
	text = reNegativeIdentity.ReplaceAllString(text, " ")
	return reHairColour.MatchString(text) || reHairStyle.MatchString(text) ||
		reEyeColour.MatchString(text) || reIdentityBoilerplate.MatchString(text)
}

// strip removes the constraint sentences.
func strip(prompt string) string {
	prompt = strings.ReplaceAll(prompt, PhoneConstraint, " ")
	return strings.ReplaceAll(prompt, UnderwearConstraint, " ")
}

// Repair rewrites the wording that always misleads the image model into the
// wording that works, without asking the plan model again.
func Repair(prompt string) string { return BoothRules.Repair(prompt) }

// Repair implements Rules.
func (r Rules) Repair(prompt string) string {
	out := strings.TrimSpace(prompt)
	if r.Device {
		out = reArmLengthSelfie.ReplaceAllString(out, "intimate candid snapshot")
		out = reMirrorSelfie.ReplaceAllString(out, "mirror reflection portrait")
		out = reSelfie.ReplaceAllString(out, "candid snapshot")
	}
	out = reThroughUnderwear.ReplaceAllString(out, "over the outside of her intact opaque $1")
	out = reInsideUnderwear.ReplaceAllString(out, "over the outside of her intact opaque $1")
	return rePulledAside.ReplaceAllString(out, "$1$2 left in place and fully covering")
}

// Constrain appends the constraint sentences of the booth.
func Constrain(prompt string) string { return BoothRules.Constrain(prompt) }

// Constrain implements Rules: the underwear sentence only when underwear is
// in the shot and not already described as intact, the phone sentence only
// where the device rules hold.
func (r Rules) Constrain(prompt string) string {
	out := strings.TrimSpace(prompt)
	if out == "" {
		return ""
	}
	lower := strings.ToLower(out)
	if reUnderwear.MatchString(out) && !mentionsNudity(lower) && !alreadyCovered(lower) {
		out = Append(out, UnderwearConstraint)
	}
	if r.Device {
		out = Append(out, PhoneConstraint)
	}
	return out
}

func mentionsNudity(lower string) bool {
	return strings.Contains(lower, "nude") || strings.Contains(lower, "naked") || strings.Contains(lower, "topless")
}

func alreadyCovered(lower string) bool {
	return strings.Contains(lower, "intact, opaque, and fully covering") ||
		strings.Contains(lower, "intact opaque") || strings.Contains(lower, "fully covering")
}

// Correction is the message that goes back to the plan model with the issues.
func Correction(issues []string) string { return BoothRules.Correction(issues) }

// Correction implements Rules: the device sentences are sent only where the
// device rules hold.
func (r Rules) Correction(issues []string) string {
	var b strings.Builder
	b.WriteString("Your previous JSON prompt has problems:\n")
	for _, issue := range issues {
		b.WriteString("- ")
		b.WriteString(issue)
		b.WriteString("\n")
	}
	b.WriteString("\nRewrite the JSON object and fix every problem. " +
		"Neroka's wording is a general mood, not a literal shot list: adapt it naturally instead of copying every word. ")
	if r.Device {
		b.WriteString("Never use the word selfie. Never put a phone, smartphone, or camera in her hand or anywhere visible in the frame; " +
			"use a camera propped on furniture with a timer, a laptop webcam, or a candid friend snapshot, and crop the device out of any mirror shot. " +
			"Never make a camera, DSLR, lens, or tripod a prop she straddles, grinds on, holds, or touches; " +
			"the camera story is only a sentence about where the camera is placed, cropped out of frame. ")
	}
	b.WriteString("If underwear appears, it must stay intact, opaque, and fully covering with no holes, cutouts, rips, tears, or pulled-aside fabric; " +
		"if a hand is between her thighs, it must rest on the outside of the fabric, never through or inside it. " +
		"Keep the portrait strictly solo: only Neroka appears, with no partner, no hands/arms/chest/legs from another person, and no implied second body. " +
		"Keep the identity rules and the requested mood intact. Return only the JSON object.")
	return b.String()
}

// Append adds a sentence to a prompt, keeping the full stop between them.
func Append(prompt, sentence string) string {
	prompt = strings.TrimSpace(prompt)
	if last := prompt[len(prompt)-1]; last != '.' && last != '!' && last != '?' {
		prompt += "."
	}
	return prompt + " " + sentence
}

// ValidRatio reports whether r is one the tools accept.
func ValidRatio(r string) bool { return slices.Contains(Ratios, r) }

// NormalizeRatio makes every aspect ratio named in a prompt the target one,
// so the prose and the resolution agree.
func NormalizeRatio(prompt, ratio string) string {
	prompt = reOrientedRatio.ReplaceAllString(prompt, orientation(ratio)+ratio)
	return reRatioToken.ReplaceAllString(prompt, ratio)
}

// orientation is the word that goes before an aspect ratio in prose.
func orientation(ratio string) string {
	switch ratio {
	case "1:1":
		return "square "
	case "16:9", "3:2", "4:3":
		return "horizontal "
	default:
		return "vertical "
	}
}

// NearestRatio picks the accepted ratio closest to the given dimensions.
func NearestRatio(width, height int) string {
	target := float64(width) / float64(height)
	best, bestDiff := DefaultRatio, math.Inf(1)
	for _, ratio := range Ratios {
		value, ok := ratioValue(ratio)
		if !ok {
			continue
		}
		if diff := math.Abs(target - value); diff < bestDiff {
			best, bestDiff = ratio, diff
		}
	}
	return best
}

// ratioValue is a ratio's width divided by its height.
func ratioValue(ratio string) (float64, bool) {
	w, h, ok := strings.Cut(ratio, ":")
	width, err := strconv.Atoi(w)
	if !ok || err != nil {
		return 0, false
	}
	height, err := strconv.Atoi(h)
	if err != nil || width <= 0 || height <= 0 {
		return 0, false
	}
	return float64(width) / float64(height), true
}

// Object returns the model's reply as a JSON object. Fences and prose around
// it are tolerated.
func Object(raw string) (map[string]json.RawMessage, error) {
	text := strings.TrimSpace(raw)
	text = strings.TrimPrefix(strings.TrimPrefix(text, "```json"), "```")
	if i := strings.LastIndex(text, "```"); i >= 0 {
		text = text[:i]
	}
	if text = strings.TrimSpace(text); !strings.HasPrefix(text, "{") {
		start, end := strings.Index(text, "{"), strings.LastIndex(text, "}")
		if start < 0 || end <= start {
			return nil, errors.New(IssueNoPrompt)
		}
		text = text[start : end+1]
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &obj); err != nil {
		return nil, fmt.Errorf("%s: %w", IssueNoPrompt, err)
	}
	if len(obj) == 0 {
		return nil, errors.New(IssueNoPrompt)
	}
	return obj, nil
}

// String reads a text field of a plan.
func String(obj map[string]json.RawMessage, key string) string {
	var s string
	if json.Unmarshal(obj[key], &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

// Strings reads a list field of a plan; anything that is not a list of
// strings reads as empty.
func Strings(obj map[string]json.RawMessage, key string) []string {
	var list []string
	if json.Unmarshal(obj[key], &list) != nil {
		return nil
	}
	return list
}

// Call makes one plan request.
type Call func(ctx context.Context, messages []nanogpt.Message) (nanogpt.ChatResult, error)

// Attempt is one plan call.
type Attempt struct {
	Number    int      `json:"number"`
	Issues    []string `json:"issues,omitempty"`
	Raw       string   `json:"raw,omitempty"`       // the reply as it came
	Reasoning string   `json:"reasoning,omitempty"` // the model's reasoning, when returned
}

// Plan is the outcome of Refine.
type Plan struct {
	Prompt     string // repaired and validated; Constrain appends the constraint sentences last
	Fields     map[string]json.RawMessage
	Attempts   []Attempt
	Usage      nanogpt.Usage
	RequestIDs []string
}

// InvalidPlanError says that MaxAttempts plans failed validation; Issues are
// those of the last one.
type InvalidPlanError struct {
	Issues []string
}

func (e *InvalidPlanError) Error() string {
	return fmt.Sprintf("%d plans failed validation; the last one: %s", MaxAttempts, strings.Join(e.Issues, "; "))
}

// RefusalError says the plan model answered with a refusal object instead of
// a prompt.
type RefusalError struct {
	Text string
}

func (e *RefusalError) Error() string { return "the prompt model declined the request: " + e.Text }

// Refine calls the plan model until its prompt passes Validate: at most
// MaxAttempts times, each retry carrying the failed reply and a correction.
// A transport error or a refusal ends the loop at once; the client has
// already retried what can be retried. The returned prompt is repaired and
// valid but not yet constrained: a tool adds what it has to add, then calls
// rules.Constrain, so the constraint sentences end the prompt.
func Refine(ctx context.Context, call Call, messages []nanogpt.Message, rules Rules) (Plan, error) {
	chain := slices.Clone(messages)
	var plan Plan
	for attempt := 1; attempt <= MaxAttempts; attempt++ {
		res, err := call(ctx, chain)
		if err != nil {
			return plan, err
		}
		plan.Usage.Add(res.Usage)
		plan.RequestIDs = append(plan.RequestIDs, res.RequestID)
		step := Attempt{Number: attempt, Raw: res.Content, Reasoning: strings.TrimSpace(res.Reasoning)}
		fields, err := Object(res.Content)
		if err == nil {
			if refusal := String(fields, "refusal"); refusal != "" {
				step.Issues = []string{refusal}
				plan.Attempts = append(plan.Attempts, step)
				return plan, &RefusalError{Text: refusal}
			}
			if String(fields, "prompt") == "" {
				err = errors.New(IssueNoPrompt)
			}
		}
		prompt := rules.Repair(String(fields, "prompt"))
		issues := rules.Validate(prompt)
		if err != nil {
			issues = []string{err.Error()}
		}
		step.Issues = issues
		plan.Attempts = append(plan.Attempts, step)
		if len(issues) == 0 {
			plan.Prompt, plan.Fields = prompt, fields
			return plan, nil
		}
		chain = append(chain, nanogpt.Text("assistant", res.Content), nanogpt.Text("user", rules.Correction(issues)))
	}
	return plan, &InvalidPlanError{Issues: plan.Attempts[len(plan.Attempts)-1].Issues}
}
