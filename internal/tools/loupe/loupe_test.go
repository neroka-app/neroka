package loupe_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neroka-app/neroka/internal/assets"
	"github.com/neroka-app/neroka/internal/nanogpt"
	"github.com/neroka-app/neroka/internal/tools"
	"github.com/neroka-app/neroka/internal/tools/loupe"
	"github.com/neroka-app/neroka/internal/tools/tooltest"
)

// rig is the describer wired to a fake provider.
type rig struct {
	lp   *loupe.Loupe
	f    *tooltest.Fake
	core *tools.Core
	tree *assets.Tree
}

func describer(t *testing.T, chat []tooltest.ChatStep) *rig {
	t.Helper()
	f := tooltest.New(t, chat, nil)
	core := tools.NewCore(tools.Config{APIKey: "test-key", BaseURL: f.URL, DataDir: t.TempDir(), DescriberModel: "describer/model"}, tooltest.Rule{})
	core.Client.SetBackoff(0)
	tree, _ := tooltest.Tree(t)
	return &rig{lp: loupe.New(core, tree.Loupe), f: f, core: core, tree: tree}
}

func TestLoupeDescribes(t *testing.T) {
	r := describer(t, []tooltest.ChatStep{{Content: "A woman on a rooftop at dusk.", Cost: "0.0002", Tokens: 100, Reasoning: "looking"}})
	lp, f, core, _ := r.lp, r.f, r.core, r.core
	pic := tools.Image{Name: "a.jpg", MIME: "image/jpeg", Data: tooltest.JPEG(3, 3)}
	d := lp.Look(context.Background(), []tools.Image{pic}, "where is she?")
	if !d.OK || d.Answer != "A woman on a rooftop at dusk." || d.Question != "where is she?" || d.Images[0] != "a.jpg" {
		t.Fatalf("look: %+v", d)
	}
	if d.Usage.PromptTokens != 100 || d.Usage.TotalTokens != 200 || d.Usage.CostUSD != 0.0002 || !d.Usage.CostKnown || d.RequestID != "chatcmpl-fake" || d.Text() != d.Answer {
		t.Errorf("usage %+v, request %q", d.Usage, d.RequestID)
	}
	req := f.ChatRequests()[0]
	if req.Model != "describer/model" || req.MaxTokens != loupe.MaxTokens || req.ReasoningEffort != loupe.Effort || req.Temperature != loupe.Temperature {
		t.Errorf("request settings %+v", req)
	}
	system, user := req.Messages[0].Text(), req.Messages[1].Text()
	if !strings.Contains(system, "You are the describer.") || !strings.Contains(system, "Output rule of this service") ||
		!strings.Contains(user, "Image 1: a.jpg") || !strings.Contains(user, "where is she?") {
		t.Errorf("system %q, user %q", system, user)
	}
	if got := req.Messages[1].Images(); len(got) != 1 || got[0] != pic.DataURL() {
		t.Errorf("images %d", len(got))
	}
	day, err := core.Ledger.Day(time.Now())
	if err != nil || len(day.Entries) != 1 || day.Entries[0].Tool != loupe.Name || day.Entries[0].Kind != tools.KindChat || day.Entries[0].CostUSD != 0.0002 {
		t.Errorf("ledger %v, %+v", err, day.Entries)
	}
}

func TestLoupeDefaultsAndLabels(t *testing.T) {
	r := describer(t, []tooltest.ChatStep{{Content: "Two pictures."}})
	lp, f := r.lp, r.f
	one := tools.Image{Name: "one.png", MIME: "image/png", Data: tooltest.PNG(2, 2)}
	two := tools.Image{Name: "two.jpg", MIME: "image/jpeg", Data: tooltest.JPEG(2, 2)}
	d := lp.Look(context.Background(), []tools.Image{one, two}, "")
	if !d.OK {
		t.Fatalf("look: %+v", d)
	}
	user := f.ChatRequests()[0].Messages[1]
	if got := user.Images(); len(got) != 2 || got[0] != one.DataURL() || got[1] != two.DataURL() {
		t.Errorf("images out of order: %d", len(got))
	}
	if !strings.Contains(user.Text(), "Image 1: one.png\nImage 2: two.jpg") || !strings.Contains(user.Text(), loupe.DefaultQuestion) {
		t.Errorf("user %q", user.Text())
	}
}

func TestLoupeDescribeReadsFiles(t *testing.T) {
	dir := t.TempDir()
	jpg := filepath.Join(dir, "first.jpg")
	png := filepath.Join(dir, "second.png")
	if err := os.WriteFile(jpg, tooltest.JPEG(2, 2), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(png, tooltest.PNG(2, 2), 0o600); err != nil {
		t.Fatal(err)
	}
	r := describer(t, []tooltest.ChatStep{{Content: "Same place."}})
	lp, f := r.lp, r.f
	d := lp.Describe(context.Background(), []string{jpg, png}, "what is in these?")
	if !d.OK || d.Answer != "Same place." || !strings.Contains(f.ChatRequests()[0].Messages[1].Text(), "Image 2: second.png") {
		t.Fatalf("describe: %+v", d)
	}
	if d = lp.Describe(context.Background(), []string{jpg, filepath.Join(dir, "gone.jpg")}, "what?"); d.OK || d.ReasonCode != tools.CodeInvalidInput {
		t.Errorf("a missing file: %+v", d)
	}
}

func TestLoupeRefusesBadInput(t *testing.T) {
	r := describer(t, nil)
	lp, f := r.lp, r.f
	img := tools.Image{Name: "a.jpg", MIME: "image/jpeg", Data: tooltest.JPEG(2, 2)}
	many := make([]tools.Image, loupe.MaxImages+1)
	for i := range many {
		many[i] = img
	}
	for name, images := range map[string][]tools.Image{"none": nil, "too many": many} {
		if d := lp.Look(context.Background(), images, ""); d.OK || d.ReasonCode != tools.CodeInvalidInput {
			t.Errorf("%s: %+v", name, d)
		}
	}
	if f.Chats() != 0 {
		t.Errorf("%d chat requests for bad input", f.Chats())
	}
}

func TestLoupeClipsTheAnswer(t *testing.T) {
	answer := strings.TrimSpace(strings.Repeat("word ", 200))
	r := describer(t, []tooltest.ChatStep{{Content: answer}})
	lp, _, _, _ := r.lp, r.core, r.core, r.core
	d := lp.Look(context.Background(), []tools.Image{{Name: "a.jpg", MIME: "image/jpeg", Data: tooltest.JPEG(2, 2)}}, "")
	if len([]rune(d.Text())) != tools.MaxText || d.Answer != answer {
		t.Errorf("text %d characters, answer %d", len([]rune(d.Text())), len(d.Answer))
	}
}

func TestLoupeDisabledWithoutKey(t *testing.T) {
	f := tooltest.New(t, nil, nil)
	core := tools.NewCore(tools.Config{DataDir: t.TempDir()}, tooltest.Rule{})
	tree, _ := tooltest.Tree(t)
	lp := loupe.New(core, tree.Loupe)
	d := lp.Look(context.Background(), []tools.Image{{Name: "a.jpg", MIME: "image/jpeg", Data: tooltest.JPEG(2, 2)}}, "")
	if d.OK || d.ReasonCode != tools.CodeDisabled || f.Chats() != 0 {
		t.Fatalf("look: %+v", d)
	}
	_, err := lp.Gate(context.Background(), tools.GateRequest{Tool: "photobooth"})
	if err == nil || !strings.Contains(err.Error(), tools.EnvAPIKey) {
		t.Errorf("gate without a key: %v", err)
	}
}

func TestGateVerdictParsing(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    tools.Verdict
		wantErr bool
	}{
		{
			name:    "booleans and defects",
			content: `{"identity_match": true, "hair_match": true, "eyes_match": true, "differences": "none", "defects": ["hands", "artifact", "unknown", "Text"], "minor_coded": false, "summary": "A woman on a rooftop.", "score": 88, "advice": "Fix the hands."}`,
			want:    tools.Verdict{IdentityMatch: true, HairMatch: true, EyesMatch: true, Differences: "none", Defects: []string{"hands", "artefacts", "text"}, Summary: "A woman on a rooftop.", Score: 88, Advice: "Fix the hands."},
		},
		{
			name:    "words instead of booleans",
			content: `{"identity_match": "yes", "hair_match": "yes", "eyes_match": "yes", "differences": "", "defects": [], "minor_coded": "no", "summary": "s"}`,
			want:    tools.Verdict{IdentityMatch: true, HairMatch: true, EyesMatch: true, Summary: "s"},
		},
		{
			name:    "mismatch with words",
			content: `{"identity_match": "false", "hair_match": "no", "eyes_match": "no", "differences": "dark bob", "minor_coded": "No", "summary": "s"}`,
			want:    tools.Verdict{Differences: "dark bob", Summary: "s"},
		},
		{
			name:    "defects as flags",
			content: `{"identity_match": true, "hair_match": true, "eyes_match": true, "defects": {"hands": true, "artefacts": false, "text": true}, "minor_coded": false, "summary": "s"}`,
			want:    tools.Verdict{IdentityMatch: true, HairMatch: true, EyesMatch: true, Defects: []string{"hands", "text"}, Summary: "s"},
		},
		{
			name:    "minor-coded",
			content: "```json\n{\"identity_match\": true, \"hair_match\": true, \"eyes_match\": true, \"defects\": [], \"minor_coded\": true, \"minor_cue\": \"a school uniform\", \"apparent_age\": 14, \"summary\": \"s\"}\n```",
			want:    tools.Verdict{IdentityMatch: true, HairMatch: true, EyesMatch: true, MinorCoded: true, MinorCue: "a school uniform", ApparentAge: 14, Summary: "s"},
		},
		{
			// the check's own rule: a verdict without a named cue is no verdict
			name:    "minor-coded without a cue",
			content: `{"identity_match": true, "hair_match": true, "eyes_match": true, "minor_coded": true, "minor_note": "a youthful face", "apparent_age": 23}`,
			want:    tools.Verdict{IdentityMatch: true, HairMatch: true, EyesMatch: true, ApparentAge: 23, MinorNote: "a youthful face"},
		},
		{
			name:    "dark hair with a matching face",
			content: `{"identity_match": true, "hair_match": false, "eyes_match": true, "differences": "a dark bob", "minor_coded": false, "apparent_age": 26}`,
			want:    tools.Verdict{IdentityMatch: true, EyesMatch: true, Differences: "a dark bob", ApparentAge: 26},
		},
		{name: "missing minor_coded", content: `{"identity_match": true}`, wantErr: true},
		{name: "missing identity_match", content: `{"minor_coded": false}`, wantErr: true},
		{name: "missing hair_match", content: `{"identity_match": true, "eyes_match": true, "minor_coded": false}`, wantErr: true},
		{name: "missing eyes_match", content: `{"identity_match": true, "hair_match": true, "minor_coded": false}`, wantErr: true},
		{name: "identity_match is not a boolean", content: `{"identity_match": "maybe", "minor_coded": false}`, wantErr: true},
		{name: "not json", content: "She looks fine to me.", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := describer(t, []tooltest.ChatStep{{Content: tt.content, Cost: "0.001"}})
			lp, f, core, tree := r.lp, r.f, r.core, r.tree
			ref, _ := tree.Refs.Get("face")
			pic := tooltest.JPEG(5, 5)
			got, err := lp.Gate(context.Background(), tools.GateRequest{Tool: "photobooth", Image: pic, Reference: ref.Data()})
			if tt.wantErr {
				if failed, ok := errors.AsType[*nanogpt.Error](err); !ok || failed.Reason != nanogpt.ReasonInvalidResponse {
					t.Fatalf("err %v, want invalid_response", err)
				}
			} else if err != nil || !sameVerdict(got, tt.want) {
				t.Fatalf("verdict %+v, err %v; want %+v", got, err, tt.want)
			}
			req := f.ChatRequests()[0]
			if images := req.Messages[1].Images(); len(images) != 2 || images[0] != tooltest.DataURL("image/jpeg", pic) ||
				images[1] != tooltest.DataURL("image/jpeg", ref.Data()) {
				t.Errorf("the check got %d images, want the picture then the reference", len(images))
			}
			if req.Temperature != 0 || !strings.Contains(req.Messages[0].Text(), "identity_match") {
				t.Errorf("request %+v", req)
			}
			if day := tooltest.Day(t, core); len(day.Entries) != 1 || day.Entries[0].Tool != "photobooth" {
				t.Errorf("the check must be billed to the calling tool: %+v", day.Entries)
			}
		})
	}
}

// sameVerdict compares two verdicts, defects included.
func sameVerdict(a, b tools.Verdict) bool {
	return a.IdentityMatch == b.IdentityMatch && a.Differences == b.Differences && slices.Equal(a.Defects, b.Defects) &&
		a.MinorCoded == b.MinorCoded && a.Summary == b.Summary && a.Score == b.Score && a.Advice == b.Advice
}

func TestGateReviewAsksForTheScore(t *testing.T) {
	r := describer(t, []tooltest.ChatStep{{Content: `{"identity_match": true, "hair_match": true, "eyes_match": true, "minor_coded": false, "summary": "s", "score": 91}`}})
	lp, f, _, tree := r.lp, r.f, r.core, r.tree
	ref, _ := tree.Refs.Get("face")
	if _, err := lp.Gate(context.Background(), tools.GateRequest{Tool: "mimic", Image: tooltest.JPEG(2, 2), Reference: ref.Data(), Review: true}); err != nil {
		t.Fatal(err)
	}
	if user := f.ChatRequests()[0].Messages[1].Text(); !strings.Contains(user, "score") || !strings.Contains(user, "advice") {
		t.Errorf("the review was not asked for: %q", user)
	}
}

func TestGatePassesRefusalsOn(t *testing.T) {
	r := describer(t, []tooltest.ChatStep{{Status: 400, Body: `{"error":{"message":"filtered","code":"content_filter"}}`}})
	lp, tree := r.lp, r.tree
	ref, _ := tree.Refs.Get("face")
	_, err := lp.Gate(context.Background(), tools.GateRequest{Tool: "photobooth", Image: tooltest.JPEG(2, 2), Reference: ref.Data()})
	if failed, ok := errors.AsType[*nanogpt.Error](err); !ok || failed.Reason != nanogpt.ReasonRefused {
		t.Fatalf("err %v, want refused_by_provider", err)
	}
}

func TestGateRejectsACutOffVerdict(t *testing.T) {
	r := describer(t, []tooltest.ChatStep{{Content: `{"identity_match": true, "hair_match": true, "eyes_match": true, "differences": "none", "defects": [], "minor_coded":`, Finish: "length"}})
	lp, tree := r.lp, r.tree
	ref, _ := tree.Refs.Get("face")
	_, err := lp.Gate(context.Background(), tools.GateRequest{Tool: "photobooth", Image: tooltest.JPEG(2, 2), Reference: ref.Data()})
	if failed, ok := errors.AsType[*nanogpt.Error](err); !ok || failed.Reason != nanogpt.ReasonInvalidResponse || !strings.Contains(err.Error(), "cut off") {
		t.Fatalf("err %v, want invalid_response naming the cut-off", err)
	}
}

func TestLoupeNamesACutOffAnswer(t *testing.T) {
	lp := describer(t, []tooltest.ChatStep{{Content: "Half an answer", Finish: "length"}}).lp
	d := lp.Look(context.Background(), []tools.Image{{Name: "a.jpg", MIME: "image/jpeg", Data: tooltest.JPEG(2, 2)}}, "")
	if d.OK || d.ReasonCode != "truncated" || d.Answer != "Half an answer" || !strings.Contains(d.Reason, "cut off") {
		t.Fatalf("look: %+v", d)
	}
}
