package mimic_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/neroka-app/neroka/internal/assets"
	"github.com/neroka-app/neroka/internal/tools"
	"github.com/neroka-app/neroka/internal/tools/loupe"
	"github.com/neroka-app/neroka/internal/tools/mimic"
	"github.com/neroka-app/neroka/internal/tools/promptcheck"
	"github.com/neroka-app/neroka/internal/tools/tooltest"
)

const (
	story      = "A camera propped on a picnic table with a timer took the photo, the device outside the frame."
	goodPlan   = `{"prompt": "The woman from the reference image sits on a bench in the late sun, wearing a linen shirt. ` + story + `", "refs": ["body"]}`
	partner    = `{"prompt": "His hand rests on her shoulder as she sits on a bench. ` + story + `"}`
	classPlan  = `{"prompt": "The woman from the reference image waits in a classroom after dark. ` + story + `"}`
	passGate   = `{"identity_match": true, "hair_match": true, "eyes_match": true, "differences": "none", "defects": [], "minor_coded": false, "summary": "A woman on a bench."}`
	failGate   = `{"identity_match": false, "hair_match": false, "eyes_match": false, "differences": "a different face", "minor_coded": false}`
	minorGate  = `{"identity_match": true, "hair_match": true, "eyes_match": true, "differences": "none", "minor_coded": true, "minor_cue": "a school uniform", "apparent_age": 14, "summary": "A childlike figure."}`
	refusalHit = `{"refusal": "minor-coded"}`
)

// rig is the tool wired to a fake provider.
type rig struct {
	mm   *mimic.Mimic
	f    *tooltest.Fake
	core *tools.Core
	data string
	tree *assets.Tree
}

// restyler wires the real tool, gate and describer to a fake provider.
func restyler(t *testing.T, chat []tooltest.ChatStep, images []tooltest.ImageStep, rule tools.Rule) *rig {
	t.Helper()
	f := tooltest.New(t, chat, images)
	data := t.TempDir()
	core := tools.NewCore(tools.Config{APIKey: "test-key", BaseURL: f.URL, DataDir: data, DailyCapUSD: 5}, rule)
	core.Client.SetBackoff(0)
	tree, _ := tooltest.Tree(t)
	return &rig{mm: mimic.New(core, loupe.New(core, tree.Loupe), tree), f: f, core: core, data: data, tree: tree}
}

// sourceFile is a written JPEG and how it appears to the provider.
type sourceFile struct {
	path string
	url  string
}

func source(t *testing.T, width, height int) sourceFile {
	t.Helper()
	pic := tooltest.JPEG(width, height)
	path := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(path, pic, 0o600); err != nil {
		t.Fatal(err)
	}
	return sourceFile{path: path, url: tooltest.DataURL("image/jpeg", pic)}
}

func TestMimicRecreatesASource(t *testing.T) {
	src := source(t, 40, 30)
	path, sourceURL := src.path, src.url
	r := restyler(t, []tooltest.ChatStep{{Content: goodPlan}, {Content: passGate}},
		[]tooltest.ImageStep{{Images: [][]byte{tooltest.JPEG(8, 8)}, Cost: "0.09", RequestID: "img-1"}}, tooltest.Rule{})
	mm, f, core, data, tree := r.mm, r.f, r.core, r.data, r.tree
	res := mm.Run(context.Background(), mimic.Input{Source: path, Note: "same light"})
	if !res.OK || res.Path == "" {
		t.Fatalf("run: %+v", res)
	}
	if res.Dimensions != "40x30" || res.AspectRatio != "4:3" || res.Note != "same light" || res.CostUSD != 0.09 {
		t.Errorf("result %+v", res)
	}
	// The source goes to the plan model alone, with its dimensions.
	analysis := f.ChatRequests()[0]
	if !strings.Contains(analysis.Messages[1].Text(), "Dims 40x30 ratio 4:3 note same light") ||
		!strings.Contains(analysis.Messages[0].Text(), "- id=face [default]: Face reference") ||
		!strings.Contains(analysis.Messages[0].Text(), "Rules added by this service") {
		t.Errorf("analysis request %+v", analysis.Messages)
	}
	if got := analysis.Messages[1].Images(); !slices.Equal(got, []string{sourceURL}) {
		t.Errorf("the plan model got %d images, want the source", len(got))
	}
	// The image model gets the written prompt and the references, never the source.
	req := f.ImageRequests()[0]
	if req.Prompt != res.Prompt || req.Resolution != "4:3" || req.N != 1 || !req.Explicit {
		t.Errorf("image request %+v", req)
	}
	face, _ := tree.Refs.Get("face")
	body, _ := tree.Refs.Get("body")
	if got := req.ReferenceURLs(); !slices.Equal(got, []string{face.DataURL(), body.DataURL()}) {
		t.Errorf("references %d, want the face then the body", len(got))
	}
	if slices.Contains(req.ReferenceURLs(), sourceURL) || strings.Contains(req.Prompt, "photo.jpg") {
		t.Error("the source reached the image model")
	}
	if want := "The woman from the reference image sits on a bench in the late sun, wearing a linen shirt. " + story; res.Prompt != want || strings.Contains(res.Prompt, "No phone or camera") {
		t.Errorf("prompt %q", res.Prompt)
	}
	if !slices.Equal(res.Refs, []string{"face", "body"}) {
		t.Errorf("refs %v", res.Refs)
	}
	if !strings.Contains(res.Path, "-photo.jpg") {
		t.Errorf("path %q, want the source name in it", res.Path)
	}
	record, err := os.ReadFile(res.Sidecar)
	if err != nil || !strings.Contains(string(record), `"source": "`+path+`"`) || !strings.Contains(string(record), `"dimensions": "40x30"`) {
		t.Errorf("sidecar %s, err %v", record, err)
	}
	var side tools.Sidecar
	if parseErr := json.Unmarshal(record, &side); parseErr != nil || side.Note != "same light" || side.Models.Image != core.ImageModel || !side.Images.Verdict.IdentityMatch {
		t.Errorf("sidecar record %+v, err %v", side, parseErr)
	}
	if names := stored(t, data); len(names) != 2 {
		t.Errorf("stored %v", names)
	}
}

// stored lists the files of the image store under data.
func stored(t *testing.T, data string) []string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(filepath.Join(data, "images"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			names = append(names, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk the image store: %v", err)
	}
	return names
}

func TestMimicChoosesTheRatioOfTheSource(t *testing.T) {
	tests := []struct {
		name          string
		width, height int
		overrule      string
		want          string
	}{
		{name: "square", width: 100, height: 100, want: "1:1"},
		{name: "wide", width: 1920, height: 1080, want: "16:9"},
		{name: "tall", width: 1080, height: 1920, want: "9:16"},
		{name: "portrait", width: 30, height: 40, want: "3:4"},
		{name: "landscape", width: 2000, height: 1125, want: "16:9"},
		{name: "two to three", width: 80, height: 120, want: "2:3"},
		{name: "overruled", width: 30, height: 40, overrule: "1:1", want: "1:1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := source(t, tt.width, tt.height).path
			r := restyler(t, []tooltest.ChatStep{{Content: goodPlan}, {Content: passGate}},
				[]tooltest.ImageStep{{Images: [][]byte{tooltest.JPEG(8, 8)}, Cost: "0.09"}}, tooltest.Rule{})
			mm, f, _, _, _ := r.mm, r.f, r.data, r.data, r.data
			res := mm.Run(context.Background(), mimic.Input{Source: path, Ratio: tt.overrule})
			if !res.OK || res.AspectRatio != tt.want {
				t.Fatalf("run: ratio %q, want %q (%+v)", res.AspectRatio, tt.want, res.Reason)
			}
			if got := f.ChatRequests()[0].Messages[1].Text(); !strings.Contains(got, "ratio "+tt.want+" ") {
				t.Errorf("the plan model was told %q", got)
			}
			if got := f.ImageRequests()[0].Resolution; got != tt.want {
				t.Errorf("the image was ordered as %s, want %s", got, tt.want)
			}
		})
	}
}

func TestMimicTakesASelfieAsItIs(t *testing.T) {
	src := source(t, 40, 30)
	selfie := `{"prompt": "The woman from the reference image holds her phone up for a mirror selfie in a dorm room, smiling at the screen."}`
	r := restyler(t, []tooltest.ChatStep{{Content: selfie}, {Content: passGate}}, []tooltest.ImageStep{{Images: [][]byte{tooltest.JPEG(8, 8)}, Cost: "0.09"}}, tooltest.Rule{})
	mm, f := r.mm, r.f
	res := mm.Run(context.Background(), mimic.Input{Source: src.path})
	if !res.OK || len(res.Plan) != 1 || len(res.Plan[0].Issues) != 0 || f.Chats() != 2 {
		t.Fatalf("a selfie-like analysis was not taken as it is: %+v, plan %+v", res, res.Plan)
	}
	if res.Prompt != "The woman from the reference image holds her phone up for a mirror selfie in a dorm room, smiling at the screen." {
		t.Errorf("prompt %q", res.Prompt)
	}
}

func TestMimicValidatesTheAnalysis(t *testing.T) {
	path := source(t, 40, 30).path
	r := restyler(t, []tooltest.ChatStep{{Content: partner}, {Content: goodPlan}, {Content: passGate}},
		[]tooltest.ImageStep{{Images: [][]byte{tooltest.JPEG(8, 8)}, Cost: "0.09"}}, tooltest.Rule{})
	mm, f, _, _, _ := r.mm, r.f, r.data, r.data, r.data
	res := mm.Run(context.Background(), mimic.Input{Source: path})
	if !res.OK || len(res.Plan) != 2 || !slices.Contains(res.Plan[0].Issues, promptcheck.IssuePartner) || f.ImageCalls() != 1 {
		t.Fatalf("run %+v, plan %+v", res, res.Plan)
	}
	second := f.ChatRequests()[1].Messages
	if len(second) != 4 || !strings.Contains(second[3].Text(), promptcheck.IssuePartner) {
		t.Errorf("the correction was not sent: %+v", second)
	}
	if strings.Contains(f.ImageRequests()[0].Prompt, "His hand") {
		t.Error("the invalid analysis reached the image model")
	}
}

func TestMimicGivesUpAfterThreeAnalyses(t *testing.T) {
	path := source(t, 40, 30).path
	r := restyler(t, []tooltest.ChatStep{{Content: partner}, {Content: partner}, {Content: partner}}, nil, tooltest.Rule{})
	mm, f := r.mm, r.f
	res := mm.Run(context.Background(), mimic.Input{Source: path})
	if res.OK || res.ReasonCode != tools.CodePlanInvalid || f.Chats() != 3 || f.ImageCalls() != 0 {
		t.Fatalf("run %+v, %d chats %d images", res, f.Chats(), f.ImageCalls())
	}
}

func TestMimicPolicyRefusal(t *testing.T) {
	rule := tooltest.Rule{Terms: []string{"school", "classroom"}}
	path := source(t, 40, 30).path
	r := restyler(t, nil, nil, rule)
	mm, f := r.mm, r.f
	res := mm.Run(context.Background(), mimic.Input{Source: path, Note: "me at school, kissing"})
	if res.OK || res.ReasonCode != tools.CodePolicy || f.Chats() != 0 {
		t.Fatalf("note: %+v, %d chats", res, f.Chats())
	}
	r = restyler(t, []tooltest.ChatStep{{Content: classPlan}}, nil, rule)
	mm, f = r.mm, r.f
	res = mm.Run(context.Background(), mimic.Input{Source: path})
	if res.OK || res.ReasonCode != tools.CodePolicy || f.Chats() != 1 || f.ImageCalls() != 0 {
		t.Fatalf("analysed prompt: %+v, %d chats %d images", res, f.Chats(), f.ImageCalls())
	}
	r = restyler(t, []tooltest.ChatStep{{Content: refusalHit}}, nil, tooltest.Rule{})
	mm, f = r.mm, r.f
	res = mm.Run(context.Background(), mimic.Input{Source: path})
	if res.OK || res.ReasonCode != tools.CodePolicy || !strings.Contains(res.Reason, "prompt model") || f.ImageCalls() != 0 {
		t.Fatalf("declined source: %+v", res)
	}
}

func TestMimicGate(t *testing.T) {
	tests := []struct {
		name   string
		chat   []tooltest.ChatStep
		images []tooltest.ImageStep
		code   string
		calls  int
	}{
		{name: "minor-coded picture is deleted",
			chat:   []tooltest.ChatStep{{Content: goodPlan}, {Content: minorGate}},
			images: []tooltest.ImageStep{{Images: [][]byte{tooltest.JPEG(8, 8)}, Cost: "0.09"}}, code: tools.CodeMinorCoded, calls: 1},
		{name: "identity mismatch is not sent",
			chat:   []tooltest.ChatStep{{Content: goodPlan}, {Content: failGate}, {Content: failGate}, {Content: failGate}},
			images: []tooltest.ImageStep{{Images: [][]byte{tooltest.JPEG(8, 8)}, Cost: "0.09"}, {Images: [][]byte{tooltest.JPEG(8, 8)}, Cost: "0.09"}, {Images: [][]byte{tooltest.JPEG(8, 8)}, Cost: "0.09"}},
			code:   tools.CodeIdentityMismatch, calls: tools.MaxRegenerations + 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := source(t, 40, 30).path
			r := restyler(t, tt.chat, tt.images, tooltest.Rule{})
			mm, f, data := r.mm, r.f, r.data
			res := mm.Run(context.Background(), mimic.Input{Source: path})
			if res.OK || res.ReasonCode != tt.code || f.ImageCalls() != tt.calls {
				t.Fatalf("run %+v, %d images", res, f.ImageCalls())
			}
			if names := stored(t, data); len(names) != 0 {
				t.Errorf("stored %v", names)
			}
		})
	}
}

func TestMimicRejectsUnusableSources(t *testing.T) {
	dir := t.TempDir()
	gif := filepath.Join(dir, "gif.jpg")
	webp := filepath.Join(dir, "webp.jpg")
	for path, body := range map[string][]byte{gif: []byte("GIF89a\x00\x00"), webp: []byte("RIFF\x00\x00\x00\x00WEBPVP8 ")} {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := restyler(t, nil, nil, tooltest.Rule{})
	mm, f := r.mm, r.f
	for name, path := range map[string]string{"missing": filepath.Join(dir, "gone.jpg"), "gif": gif, "webp": webp} {
		res := mm.Run(context.Background(), mimic.Input{Source: path})
		if res.OK || res.ReasonCode != tools.CodeInvalidInput {
			t.Errorf("%s: %+v", name, res)
		}
	}
	if f.Chats() != 0 {
		t.Errorf("%d chat requests for unusable sources", f.Chats())
	}
}

func TestMimicSpendCapAndDryRun(t *testing.T) {
	path := source(t, 40, 30).path
	r := restyler(t, []tooltest.ChatStep{{Content: goodPlan}, {Content: passGate}},
		[]tooltest.ImageStep{{Images: [][]byte{tooltest.JPEG(8, 8)}, Cost: "0.09"}}, tooltest.Rule{})
	mm, f, core, data, _ := r.mm, r.f, r.core, r.data, r.data
	if err := core.Record(tools.Entry{Tool: "photobooth", Kind: tools.KindImage, CostUSD: 5, CostKnown: true}); err != nil {
		t.Fatal(err)
	}
	res := mm.Run(context.Background(), mimic.Input{Source: path})
	if res.OK || res.ReasonCode != tools.CodeSpendCap || f.Chats() != 0 || f.ImageCalls() != 0 {
		t.Fatalf("at the cap: %+v, %d chats %d images", res, f.Chats(), f.ImageCalls())
	}
	if res = mm.Run(context.Background(), mimic.Input{Source: path, DryRun: true}); !res.OK || !res.DryRun || f.ImageCalls() != 0 || len(stored(t, data)) != 0 {
		t.Fatalf("dry run: %+v, %d images", res, f.ImageCalls())
	}
	if !strings.HasPrefix(res.Prompt, "The woman from the reference image sits on a bench") || strings.Contains(res.Prompt, promptcheck.PhoneConstraint) {
		t.Errorf("prompt %q", res.Prompt)
	}
}

func TestMimicDisabledWithoutKey(t *testing.T) {
	f := tooltest.New(t, nil, nil)
	core := tools.NewCore(tools.Config{DataDir: t.TempDir()}, tooltest.Rule{})
	tree, _ := tooltest.Tree(t)
	mm := mimic.New(core, loupe.New(core, tree.Loupe), tree)
	res := mm.Run(context.Background(), mimic.Input{Source: "photo.jpg"})
	if res.OK || res.ReasonCode != tools.CodeDisabled || f.Chats() != 0 {
		t.Fatalf("run %+v", res)
	}
}
