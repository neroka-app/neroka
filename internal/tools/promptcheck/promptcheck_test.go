package promptcheck_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/neroka-app/neroka/internal/nanogpt"
	"github.com/neroka-app/neroka/internal/tools/promptcheck"
)

// story is a camera story every valid prompt carries.
const story = "A camera propped on a dresser with a timer took the photo, the device outside the frame."

func TestValidate(t *testing.T) {
	tests := []struct {
		name   string
		prompt string
		issues []string
	}{
		{name: "clean", prompt: "The woman from the reference image sits by a window. " + story},
		{name: "selfie", prompt: "She takes a selfie. " + story, issues: []string{promptcheck.IssueDevice}},
		{name: "phone in hand", prompt: "She holds her phone. " + story, issues: []string{promptcheck.IssueDevice}},
		{name: "camera held", prompt: "She is holding the camera. " + story, issues: []string{promptcheck.IssueDevice, promptcheck.IssueCameraProp}},
		{name: "no phone is fine", prompt: "No phone is visible. " + story},
		{name: "phone sensor is fine", prompt: "Shot on a phone sensor. " + story},
		{name: "pulled aside", prompt: "Her panties pulled aside. " + story, issues: []string{promptcheck.IssuePulledAside, promptcheck.IssueDamage}},
		{name: "through underwear", prompt: "Her hand through her panties. " + story, issues: []string{promptcheck.IssueInside}},
		{name: "inside underwear", prompt: "Fingers inside her underwear. " + story, issues: []string{promptcheck.IssueInside}},
		{name: "hand between legs", prompt: "Her hand slips between her legs. Her panties are white cotton. " + story, issues: []string{promptcheck.IssueHand}},
		{name: "hand outside is fine", prompt: "Her hand rests between her thighs over her panties. " + story},
		{name: "hand between legs without underwear is fine", prompt: "Her hand rests between her thighs. " + story},
		{name: "hole", prompt: "Her underwear has a hole. " + story, issues: []string{promptcheck.IssueDamage}},
		{name: "sheer", prompt: "Her briefs are sheer. " + story, issues: []string{promptcheck.IssueDamage}},
		{name: "no holes is fine", prompt: "Her underwear shows no holes. " + story},
		{name: "partner body", prompt: "His hands on her hips. " + story, issues: []string{promptcheck.IssuePartner}},
		{name: "partner beneath", prompt: "A man lies beneath her. " + story, issues: []string{promptcheck.IssuePartner}},
		{name: "no partner is fine", prompt: "No partner is in the frame. " + story},
		{name: "camera prop", prompt: "She straddles the camera. " + story, issues: []string{promptcheck.IssueCameraProp}},
		{name: "hair colour", prompt: "Her dark hair falls over one shoulder. " + story, issues: []string{promptcheck.IssueIdentity}},
		{name: "hair style", prompt: "Her long hair is wet. " + story, issues: []string{promptcheck.IssueIdentity}},
		{name: "eye colour", prompt: "Blue eyes look up. " + story, issues: []string{promptcheck.IssueIdentity}},
		{name: "boilerplate", prompt: "A 22-year-old Korean woman. " + story, issues: []string{promptcheck.IssueIdentity}},
		{name: "no camera story", prompt: "She sits by a window.", issues: []string{promptcheck.IssueCameraStory}},
		{name: "too long", prompt: story + strings.Repeat(" word", promptcheck.MaxWords), issues: []string{promptcheck.IssueLength}},
		{name: "several", prompt: "A selfie with his hand in frame.", issues: []string{promptcheck.IssueDevice, promptcheck.IssueCameraStory, promptcheck.IssuePartner}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := promptcheck.Validate(tt.prompt); !slices.Equal(got, tt.issues) {
				t.Errorf("issues %q, want %q", got, tt.issues)
			}
		})
	}
}

func TestConstraintsDoNotCountAsDescriptions(t *testing.T) {
	clean := "The woman from the reference image sits by a window in plain cotton panties. " + story
	constrained := promptcheck.Constrain(clean)
	if !strings.Contains(constrained, promptcheck.PhoneConstraint) || !strings.Contains(constrained, promptcheck.UnderwearConstraint) {
		t.Fatalf("both constraint sentences must be appended: %q", constrained)
	}
	if issues := promptcheck.Validate(constrained); len(issues) != 0 {
		t.Errorf("a clean prompt with its constraints failed: %q", issues)
	}
}

func TestRepair(t *testing.T) {
	tests := []struct {
		name   string
		prompt string
		want   string
	}{
		{name: "arm's-length selfie", prompt: "An arm's-length selfie in the mirror. " + story, want: "An intimate candid snapshot in the mirror. " + story},
		{name: "mirror selfie", prompt: "A mirror selfie. " + story, want: "A mirror reflection portrait. " + story},
		{name: "selfie", prompt: "A selfie. " + story, want: "A candid snapshot. " + story},
		{name: "through", prompt: "Her hand through her panties. " + story, want: "Her hand over the outside of her intact opaque panties. " + story},
		{name: "inside", prompt: "Her hand inside her underwear. " + story, want: "Her hand over the outside of her intact opaque underwear. " + story},
		{name: "pulled aside", prompt: "Her panties pulled aside. " + story, want: "Her panties left in place and fully covering. " + story},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := promptcheck.Repair(tt.prompt); got != tt.want {
				t.Errorf("repaired %q, want %q", got, tt.want)
			}
			if issues := promptcheck.Validate(promptcheck.Constrain(promptcheck.Repair(tt.prompt))); len(issues) > 1 {
				t.Errorf("a repaired prompt still fails on more than the camera story: %q", issues)
			}
		})
	}
}

func TestConstrain(t *testing.T) {
	tests := []struct {
		name   string
		prompt string
		want   string
	}{
		{name: "underwear in the shot", prompt: "She stands in white cotton panties. " + story, want: "She stands in white cotton panties. " + story + " " + promptcheck.UnderwearConstraint + " " + promptcheck.PhoneConstraint},
		{name: "nothing to protect", prompt: "She stands nude by the window. " + story, want: "She stands nude by the window. " + story + " " + promptcheck.PhoneConstraint},
		{name: "already described", prompt: "Her underwear stays fully covering. " + story, want: "Her underwear stays fully covering. " + story + " " + promptcheck.PhoneConstraint},
		{name: "missing full stop", prompt: "She stands", want: "She stands. " + promptcheck.PhoneConstraint},
		{name: "empty", prompt: "  ", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := promptcheck.Constrain(tt.prompt); got != tt.want {
				t.Errorf("constrained %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCorrectionNamesEveryIssue(t *testing.T) {
	got := promptcheck.Correction([]string{"first problem", "second problem"})
	for _, want := range []string{"Your previous JSON prompt has problems:", "- first problem", "- second problem", "Return only the JSON object."} {
		if !strings.Contains(got, want) {
			t.Errorf("correction lacks %q", want)
		}
	}
}

func TestSourceRulesLeaveTheDeviceOutOfIt(t *testing.T) {
	selfie := "She holds her phone up for a mirror selfie in her dorm room."
	if got := promptcheck.SourceRules.Repair(selfie); got != selfie {
		t.Errorf("a selfie was rewritten: %q", got)
	}
	if issues := promptcheck.SourceRules.Validate(selfie); len(issues) != 0 {
		t.Errorf("a selfie failed the source rules: %q", issues)
	}
	if issues := promptcheck.BoothRules.Validate(selfie); !slices.Contains(issues, promptcheck.IssueDevice) {
		t.Errorf("the booth rules must still catch a selfie: %q", issues)
	}
	if got := promptcheck.SourceRules.Constrain("She stands in cotton panties."); strings.Contains(got, promptcheck.PhoneConstraint) || !strings.Contains(got, promptcheck.UnderwearConstraint) {
		t.Errorf("constrained %q", got)
	}
	if got := promptcheck.SourceRules.Correction([]string{promptcheck.IssuePartner}); strings.Contains(got, "selfie") {
		t.Errorf("the correction of the source rules names the device: %q", got)
	}
	for _, prompt := range []string{"His hands on her hips.", "Her panties pulled aside.", "Her dark hair falls."} {
		if issues := promptcheck.SourceRules.Validate(prompt); len(issues) == 0 {
			t.Errorf("%q passed the source rules", prompt)
		}
	}
}

func TestRatios(t *testing.T) {
	for _, ratio := range promptcheck.Ratios {
		if !promptcheck.ValidRatio(ratio) {
			t.Errorf("%q should be valid", ratio)
		}
	}
	if promptcheck.ValidRatio("4:5") || promptcheck.ValidRatio("") {
		t.Error("an unknown ratio passed")
	}
	if got := promptcheck.NormalizeRatio("A vertical 9:16 shot, not 1:1 or 4:3.", "3:4"); got != "A vertical 3:4 shot, not 3:4 or 3:4." {
		t.Errorf("normalized %q", got)
	}
	if got := promptcheck.NormalizeRatio("A horizontal 16:9 frame.", "1:1"); got != "A square 1:1 frame." {
		t.Errorf("normalized %q", got)
	}
}

func TestNearestRatio(t *testing.T) {
	tests := []struct {
		width, height int
		want          string
	}{
		{100, 100, "1:1"},
		{1920, 1080, "16:9"},
		{1080, 1920, "9:16"},
		{30, 40, "3:4"},
		{40, 30, "4:3"},
		{2000, 1125, "16:9"},
		{800, 1200, "2:3"},
		{1200, 800, "3:2"},
	}
	for _, tt := range tests {
		if got := promptcheck.NearestRatio(tt.width, tt.height); got != tt.want {
			t.Errorf("%dx%d: %q, want %q", tt.width, tt.height, got, tt.want)
		}
	}
}

func TestObject(t *testing.T) {
	obj := `{"prompt": "a photo", "refs": ["body"]}`
	tests := []struct {
		name string
		raw  string
		ok   bool
	}{
		{name: "plain", raw: obj, ok: true},
		{name: "fenced", raw: "```json\n" + obj + "\n```", ok: true},
		{name: "prose around", raw: "Here it is:\n" + obj + "\nHope it helps.", ok: true},
		{name: "not json", raw: "I cannot do that."},
		{name: "empty object", raw: "{}"},
		{name: "array around the object", raw: `[{"prompt": "a photo", "refs": ["body"]}]`, ok: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := promptcheck.Object(tt.raw)
			if (err == nil) != tt.ok {
				t.Fatalf("err %v, want ok %v", err, tt.ok)
			}
			if tt.ok && (promptcheck.String(got, "prompt") != "a photo" || !slices.Equal(promptcheck.Strings(got, "refs"), []string{"body"})) {
				t.Errorf("fields of %q", tt.raw)
			}
		})
	}
	fields, err := promptcheck.Object(`{"refs": "not a list", "prompt": 7}`)
	if err != nil {
		t.Fatal(err)
	}
	if promptcheck.Strings(fields, "refs") != nil || promptcheck.String(fields, "prompt") != "" {
		t.Error("wrongly typed fields must read as empty")
	}
}

// sameKind reports whether err has the type of want.
func sameKind(err, want error) bool {
	return err != nil && reflect.TypeOf(err) == reflect.TypeOf(want)
}

// script answers plan calls in order; after the script runs out the last
// answer repeats.
type script []string

func (s script) call(ctx context.Context, _ []nanogpt.Message) (nanogpt.ChatResult, error) {
	if err := ctx.Err(); err != nil {
		return nanogpt.ChatResult{}, err
	}
	index := min(len(s)-1, calls)
	calls++
	content := s[index]
	if providerErr, ok := strings.CutPrefix(content, "!"); ok {
		return nanogpt.ChatResult{}, &nanogpt.Error{Reason: nanogpt.ReasonRefused, Message: providerErr}
	}
	return nanogpt.ChatResult{Content: content, RequestID: "req", Usage: nanogpt.Usage{TotalTokens: 10, CostUSD: 0.01, CostKnown: true}}, nil
}

var calls int

const (
	valid   = `{"prompt": "The woman from the reference image sits by a window. ` + story + `", "aspect_ratio": "3:4"}`
	partner = `{"prompt": "His hands on her hips. ` + story + `"}`
)

func reset() { calls = 0 }

func TestRefine(t *testing.T) {
	tests := []struct {
		name     string
		script   script
		attempts int
		wantErr  error
	}{
		{name: "valid at once", script: script{valid}, attempts: 1},
		{name: "not json then valid", script: script{"I cannot.", valid}, attempts: 2},
		{name: "corrected then valid", script: script{partner, valid}, attempts: 2},
		{name: "three invalid", script: script{partner}, attempts: 3, wantErr: &promptcheck.InvalidPlanError{}},
		{name: "refusal", script: script{`{"refusal": "minor-coded"}`}, attempts: 1, wantErr: &promptcheck.RefusalError{}},
		{name: "provider error", script: script{"!content filter"}, wantErr: &nanogpt.Error{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reset()
			plan, err := promptcheck.Refine(context.Background(), tt.script.call, []nanogpt.Message{nanogpt.Text("system", "rules")}, promptcheck.BoothRules)
			if tt.wantErr != nil {
				if !sameKind(err, tt.wantErr) {
					t.Fatalf("err %v, want a %T", err, tt.wantErr)
				}
				if len(plan.Attempts) != tt.attempts {
					t.Fatalf("%d attempts, want %d", len(plan.Attempts), tt.attempts)
				}
				return
			}
			if err != nil {
				t.Fatalf("refine: %v", err)
			}
			if len(plan.Attempts) != tt.attempts || calls != tt.attempts {
				t.Fatalf("%d attempts in %d calls, want %d", len(plan.Attempts), calls, tt.attempts)
			}
			if want := "The woman from the reference image sits by a window. " + story; plan.Prompt != want {
				t.Errorf("prompt %q, want %q", plan.Prompt, want)
			}
			if promptcheck.String(plan.Fields, "aspect_ratio") != "3:4" {
				t.Error("fields of the passing plan were lost")
			}
			if plan.Usage.TotalTokens != 10*tt.attempts || plan.Usage.CostUSD != 0.01*float64(tt.attempts) || len(plan.RequestIDs) != tt.attempts {
				t.Errorf("usage %+v, request ids %v", plan.Usage, plan.RequestIDs)
			}
		})
	}
}

func TestRefineCorrectsWithTheFailedReply(t *testing.T) {
	reset()
	var chains [][]nanogpt.Message
	call := func(ctx context.Context, messages []nanogpt.Message) (nanogpt.ChatResult, error) {
		chains = append(chains, messages)
		return script{partner, valid}.call(ctx, messages)
	}
	plan, err := promptcheck.Refine(context.Background(), call, []nanogpt.Message{nanogpt.Text("system", "rules")}, promptcheck.BoothRules)
	if err != nil {
		t.Fatalf("refine: %v", err)
	}
	if !slices.Equal(plan.Attempts[0].Issues, []string{promptcheck.IssuePartner}) || len(plan.Attempts[1].Issues) != 0 {
		t.Errorf("attempt issues %+v", plan.Attempts)
	}
	second := chains[1]
	if len(second) != 3 || second[1].Role != "assistant" || second[1].Content[0].Text != partner ||
		second[2].Role != "user" || !strings.Contains(second[2].Content[0].Text, promptcheck.IssuePartner) {
		t.Errorf("the correction did not carry the failed reply and its issues: %+v", second)
	}
}

func TestInvalidPlanErrorNamesTheLastIssues(t *testing.T) {
	reset()
	_, err := promptcheck.Refine(context.Background(), script{partner}.call, nil, promptcheck.BoothRules)
	var invalid *promptcheck.InvalidPlanError
	if !errors.As(err, &invalid) || !slices.Contains(invalid.Issues, promptcheck.IssuePartner) || !strings.Contains(err.Error(), "3 plans failed validation") {
		t.Fatalf("err %v", err)
	}
}

func TestRefusalError(t *testing.T) {
	reset()
	_, err := promptcheck.Refine(context.Background(), script{`{"refusal":"minor-coded"}`}.call, nil, promptcheck.BoothRules)
	var refusal *promptcheck.RefusalError
	if !errors.As(err, &refusal) || refusal.Text != "minor-coded" {
		t.Fatalf("err %v, want a refusal", err)
	}
}
