package photobooth_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neroka-app/neroka/internal/assets"
	"github.com/neroka-app/neroka/internal/tools"
	"github.com/neroka-app/neroka/internal/tools/loupe"
	"github.com/neroka-app/neroka/internal/tools/photobooth"
	"github.com/neroka-app/neroka/internal/tools/promptcheck"
	"github.com/neroka-app/neroka/internal/tools/tooltest"
)

const (
	story     = "A camera propped on a low wall with a timer took the photo, the device outside the frame."
	goodPlan  = `{"prompt": "The woman from the reference image stands on a rooftop at golden hour. ` + story + `", "aspect_ratio": "3:4", "expression": "soft smile"}`
	badPlan   = `{"prompt": "His hands on her hips on a rooftop. ` + story + `"}`
	classPlan = `{"prompt": "The woman from the reference image waits in a classroom after dark. ` + story + `"}`
	passGate  = `{"identity_match": true, "hair_match": true, "eyes_match": true, "differences": "none", "defects": [], "minor_coded": false, "summary": "A woman on a rooftop at dusk."}`
	failGate  = `{"identity_match": false, "hair_match": false, "eyes_match": false, "differences": "dark bob and brown eyes", "defects": [], "minor_coded": false, "summary": "A stranger on a rooftop."}`
)

const wish = "me on a rooftop at golden hour"

// rig is the tool wired to a fake provider.
type rig struct {
	pb   *photobooth.Photobooth
	f    *tooltest.Fake
	core *tools.Core
	data string
}

// booth wires the real tool, gate and describer to a fake provider. The
// asset tree is the minimal one of tooltest.
func booth(t *testing.T, chat []tooltest.ChatStep, images []tooltest.ImageStep, rule tools.Rule) *rig {
	t.Helper()
	f := tooltest.New(t, chat, images)
	data := t.TempDir()
	core := tools.NewCore(tools.Config{APIKey: "test-key", BaseURL: f.URL, DataDir: data, DailyCapUSD: 5}, rule)
	core.Client.SetBackoff(0)
	tree, _ := tooltest.Tree(t)
	return &rig{pb: photobooth.New(core, loupe.New(core, tree.Loupe), tree), f: f, core: core, data: data}
}

// made runs a wish through a booth whose plan, check and picture all pass.
func made(t *testing.T) (photobooth.Result, *rig) {
	t.Helper()
	r := booth(t, []tooltest.ChatStep{{Content: goodPlan}, {Content: passGate}}, []tooltest.ImageStep{picture()}, tooltest.Rule{})
	return r.pb.Run(context.Background(), photobooth.Input{Wish: wish, Modifiers: new(false)}), r
}

func picture() tooltest.ImageStep {
	return tooltest.ImageStep{Images: [][]byte{tooltest.JPEG(8, 8)}, Cost: "0.09", RequestID: "img-1"}
}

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

func faceURL(t *testing.T, tree *assets.Tree) string {
	t.Helper()
	ref, _ := tree.Refs.Get("face")
	return ref.DataURL()
}

func TestPhotoboothMakesAPicture(t *testing.T) {
	res, _ := made(t)
	if !res.OK || res.Path == "" || res.Sidecar == "" {
		t.Fatalf("run: %+v", res)
	}
	if !slices.Equal(res.Refs, []string{"face"}) || res.AspectRatio != "3:4" || res.Expression != "soft smile" ||
		res.CostUSD != 0.09 || !res.CostKnown || res.Verdict == nil || !res.Verdict.IdentityMatch {
		t.Errorf("result %+v", res)
	}
	if len(res.Plan) != 1 || len(res.Images) != 1 || !res.Images[0].Accepted || res.Images[0].RequestID != "img-1" {
		t.Errorf("plan %+v, images %+v", res.Plan, res.Images)
	}
	plain := "The woman from the reference image stands on a rooftop at golden hour. " + story
	if want := plain + " Expression: soft smile. " + promptcheck.PhoneConstraint; res.Prompt != want {
		t.Errorf("prompt %q, want %q", res.Prompt, want)
	}
	text := res.Text()
	if !strings.Contains(text, "image saved: "+res.Path) || !strings.Contains(text, "identity: match") || len([]rune(text)) > tools.MaxText {
		t.Errorf("text %q", text)
	}
}

func TestPhotoboothSendsThePlanAndTheCheck(t *testing.T) {
	res, r := made(t)
	tree, _ := tooltest.Tree(t)
	// The image call carries the face reference and the finished prompt.
	req := r.f.ImageRequests()[0]
	if req.Model != r.core.ImageModel || req.Resolution != "3:4" || req.AspectRatio != "" || req.N != 1 || !req.Explicit || req.Prompt != res.Prompt {
		t.Errorf("image request %+v", req)
	}
	if got := req.ReferenceURLs(); len(got) != 1 || got[0] != faceURL(t, tree) {
		t.Errorf("references %d, want the face reference alone", len(got))
	}
	chats := r.f.ChatRequests()
	if len(chats) != 2 || !strings.Contains(chats[0].Messages[0].Text(), "- id=face [default]: Face reference") ||
		!strings.Contains(chats[0].Messages[0].Text(), "Rules added by this service") ||
		!strings.Contains(chats[0].Messages[1].Text(), "Request: "+wish) || chats[0].Messages[0].Role != "system" {
		t.Errorf("plan request %+v", chats)
	}
	if got := chats[1].Messages[1].Images(); len(got) != 2 || got[1] != faceURL(t, tree) {
		t.Errorf("the check got %d images, want the picture and the face reference", len(got))
	}
}

func TestPhotoboothSavesAPrivateSidecar(t *testing.T) {
	res, _ := made(t)
	tree, _ := tooltest.Tree(t)
	for path, want := range map[string]os.FileMode{res.Path: 0o600, res.Sidecar: 0o600, filepath.Dir(res.Path): 0o700} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, mode %v; want %o", path, err, info, want)
		}
	}
	body, err := os.ReadFile(res.Sidecar)
	if err != nil || !strings.Contains(string(body), `"wish": "`+wish+`"`) ||
		!strings.Contains(string(body), `"sha256": "`+tree.Refs.All()[0].SHA256+`"`) {
		t.Errorf("sidecar %s, err %v", body, err)
	}
	var record tools.Sidecar
	if parseErr := json.Unmarshal(body, &record); parseErr != nil || record.Models.Image != "" || len(record.Images.Attempts) != 1 {
		t.Errorf("sidecar record %+v, err %v", record, parseErr)
	}
}

func TestPhotoboothRecordsTheLedger(t *testing.T) {
	_, r := made(t)
	day := tooltest.Day(t, r.core)
	if len(day.Entries) != 3 || day.Entries[1].Kind != tools.KindImage || day.Entries[1].CostUSD != 0.09 {
		t.Fatalf("ledger %+v", day.Entries)
	}
	for _, entry := range day.Entries {
		if entry.Tool != "photobooth" || entry.Kind == "" {
			t.Errorf("entry of another tool: %+v", entry)
		}
	}
}

func TestPhotoboothDrawsModifiersAndExpression(t *testing.T) {
	r := booth(t, []tooltest.ChatStep{{Content: goodPlan}, {Content: passGate}}, []tooltest.ImageStep{picture()}, tooltest.Rule{})
	pb, f, _, _ := r.pb, r.f, r.data, r.data
	res := pb.Run(context.Background(), photobooth.Input{Wish: wish, RandomExpression: true})
	if !res.OK {
		t.Fatalf("run: %+v", res)
	}
	if len(res.Modifiers) != 2 || res.Expression == "" || res.Expression == "soft smile" {
		t.Errorf("modifiers %v, expression %q", res.Modifiers, res.Expression)
	}
	user := f.ChatRequests()[0].Messages[1].Text()
	if !strings.Contains(user, "[camera/001] Candid snapshot.") || !strings.Contains(user, "[lighting/001] Golden hour.") ||
		!strings.Contains(user, "Expression: "+res.Expression) {
		t.Errorf("user prompt %q", user)
	}
	if !strings.Contains(res.Prompt, "Expression: "+res.Expression+".") {
		t.Errorf("the random expression is not in the prompt: %q", res.Prompt)
	}
}

func TestPhotoboothCorrectsThePlan(t *testing.T) {
	r := booth(t,
		[]tooltest.ChatStep{{Content: badPlan}, {Content: goodPlan}, {Content: passGate}},
		[]tooltest.ImageStep{picture()}, tooltest.Rule{})
	pb, f, _, _ := r.pb, r.f, r.data, r.data
	res := pb.Run(context.Background(), photobooth.Input{Wish: wish, Modifiers: new(false)})
	if !res.OK || len(res.Plan) != 2 || !slices.Contains(res.Plan[0].Issues, promptcheck.IssuePartner) {
		t.Fatalf("run: %+v, plan %+v", res, res.Plan)
	}
	chats := f.ChatRequests()
	second := chats[1].Messages
	if len(second) != 4 || second[2].Role != "assistant" || second[2].Text() != badPlan ||
		!strings.Contains(second[3].Text(), promptcheck.IssuePartner) {
		t.Errorf("the correction was not sent: %+v", second)
	}
	if len(f.ImageRequests()) != 1 || !strings.Contains(f.ImageRequests()[0].Prompt, "The woman from the reference image stands on a rooftop") {
		t.Error("the corrected prompt was not used")
	}
}

func TestPhotoboothGivesUpAfterThreePlans(t *testing.T) {
	r := booth(t, []tooltest.ChatStep{{Content: badPlan}, {Content: badPlan}, {Content: badPlan}}, nil, tooltest.Rule{})
	pb, f, _, _ := r.pb, r.f, r.data, r.data
	res := pb.Run(context.Background(), photobooth.Input{Wish: wish})
	if res.OK || res.ReasonCode != tools.CodePlanInvalid || f.Chats() != promptcheck.MaxAttempts || f.ImageCalls() != 0 {
		t.Fatalf("run %+v, %d chats %d images", res, f.Chats(), f.ImageCalls())
	}
	if !strings.Contains(res.Reason, promptcheck.IssuePartner) {
		t.Errorf("reason %q names no issue", res.Reason)
	}
}

func TestPhotoboothAttachesEveryRequestedReference(t *testing.T) {
	withRefs := `{"prompt": "The woman from the reference image stands. ` + story + `", "refs": ["body", "ghost"]}`
	r := booth(t, []tooltest.ChatStep{{Content: withRefs}, {Content: passGate}}, []tooltest.ImageStep{picture()}, tooltest.Rule{})
	pb, f, _, _ := r.pb, r.f, r.data, r.data
	res := pb.Run(context.Background(), photobooth.Input{Wish: wish, Modifiers: new(false)})
	if !res.OK || !slices.Equal(res.Refs, []string{"face", "body"}) || !slices.Equal(res.RefsIgnored, []string{"ghost"}) {
		t.Fatalf("run %+v", res)
	}
	tree, _ := tooltest.Tree(t)
	body, _ := tree.Refs.Get("body")
	if got := f.ImageRequests()[0].ReferenceURLs(); !slices.Equal(got, []string{faceURL(t, tree), body.DataURL()}) {
		t.Errorf("references %d, want the face then the body", len(got))
	}
}

func TestPhotoboothRefusalKeepsTheReference(t *testing.T) {
	r := booth(t, []tooltest.ChatStep{{Content: goodPlan}},
		[]tooltest.ImageStep{{Status: 400, Body: `{"error":{"message":"prompt was flagged","code":"content_policy_violation"}}`}}, tooltest.Rule{})
	pb, f, core, data := r.pb, r.f, r.core, r.data
	res := pb.Run(context.Background(), photobooth.Input{Wish: wish, Modifiers: new(false)})
	if res.OK || res.ReasonCode != "refused_by_provider" || !strings.Contains(res.Reason, "with the reference attached") {
		t.Fatalf("run %+v", res)
	}
	if f.ImageCalls() != 1 {
		t.Fatalf("%d image requests: the picture was asked for again without the reference", f.ImageCalls())
	}
	tree, _ := tooltest.Tree(t)
	if got := f.ImageRequests()[0].ReferenceURLs(); !slices.Equal(got, []string{faceURL(t, tree)}) {
		t.Errorf("the refused request carried %d references, want the face", len(got))
	}
	if names := stored(t, data); len(names) != 0 {
		t.Errorf("files stored: %v", names)
	}
	if day := tooltest.Day(t, core); day.Spent(tools.KindImage).Count != 0 {
		t.Errorf("a refused image was billed in the ledger: %+v", day.Entries)
	}
	if !strings.Contains(res.Text(), "no image: refused_by_provider") {
		t.Errorf("text %q", res.Text())
	}
}

// A failed identity check is answered with one new image: two at most.
func TestPhotoboothRegeneratesOnIdentityMismatch(t *testing.T) {
	one, two := tooltest.JPEG(8, 8), tooltest.JPEG(9, 9)
	r := booth(t,
		[]tooltest.ChatStep{{Content: goodPlan}, {Content: failGate}, {Content: passGate}},
		[]tooltest.ImageStep{
			{Images: [][]byte{one}, Cost: "0.09", RequestID: "img-1"},
			{Images: [][]byte{two}, Cost: "0.09", RequestID: "img-2"},
		}, tooltest.Rule{})
	pb, f, _, data := r.pb, r.f, r.data, r.data
	res := pb.Run(context.Background(), photobooth.Input{Wish: wish, Modifiers: new(false)})
	if !res.OK || f.ImageCalls() != tools.MaxRegenerations+1 || f.Chats() != tools.MaxRegenerations+2 {
		t.Fatalf("run %+v, %d images %d chats", res, f.ImageCalls(), f.Chats())
	}
	if len(res.Images) != 2 || !res.Images[1].Accepted || res.Images[0].Accepted {
		t.Errorf("attempts %+v", res.Images)
	}
	saved, err := os.ReadFile(res.Path)
	if err != nil || string(saved) != string(two) {
		t.Errorf("the saved picture is not the one that passed: %v", err)
	}
	if res.CostUSD != 0.18 || len(stored(t, data)) != 2 {
		t.Errorf("cost %v, stored %v", res.CostUSD, stored(t, data))
	}
	if res.Verdict == nil || !res.Verdict.IdentityMatch {
		t.Errorf("verdict %+v", res.Verdict)
	}
}

// A wish that fails the identity check costs two images and ends in the
// reason: never three, never silence.
func TestPhotoboothIdentityMismatchIsNotSent(t *testing.T) {
	r := booth(t,
		[]tooltest.ChatStep{{Content: goodPlan}, {Content: failGate}, {Content: failGate}, {Content: passGate}},
		[]tooltest.ImageStep{picture(), picture(), picture()}, tooltest.Rule{})
	pb, f, _, data := r.pb, r.f, r.data, r.data
	res := pb.Run(context.Background(), photobooth.Input{Wish: wish, Modifiers: new(false)})
	if res.OK || res.ReasonCode != tools.CodeIdentityMismatch || f.ImageCalls() != 2 || f.Chats() != 3 {
		t.Fatalf("run %+v, %d images %d chats", res, f.ImageCalls(), f.Chats())
	}
	if !strings.Contains(res.Reason, "dark bob") || !strings.Contains(res.Reason, "2 images") || len(stored(t, data)) != 0 || len(res.Images) != 2 {
		t.Errorf("reason %q, stored %v, attempts %+v", res.Reason, stored(t, data), res.Images)
	}
}

// statesHairAndEyes reports whether a prompt names her hair and her eyes.
func statesHairAndEyes(prompt string) bool {
	prompt = strings.ToLower(prompt)
	return strings.Contains(prompt, "copper") && strings.Contains(prompt, "blue")
}

// The experiment switch StateIdentity: the plan request names her hair and
// eyes, and the prompt carries them when the plan leaves them out. Off, the
// prompt is the plan's.
func TestPhotoboothStateIdentity(t *testing.T) {
	steps := []tooltest.ChatStep{{Content: goodPlan}, {Content: passGate}}
	on := booth(t, steps, []tooltest.ImageStep{picture()}, tooltest.Rule{})
	res := on.pb.Run(context.Background(), photobooth.Input{Wish: wish, Modifiers: new(false), StateIdentity: true})
	if !res.OK || !statesHairAndEyes(res.Prompt) {
		t.Fatalf("prompt %q, result %+v", res.Prompt, res.Result)
	}
	if asked := on.f.ChatRequests()[0].Messages[1].Text(); !strings.Contains(asked, "copper red") || !strings.Contains(asked, "blue") {
		t.Errorf("the plan request does not name her hair and eyes: %q", asked)
	}
	if sent := on.f.ImageRequests()[0].Prompt; sent != res.Prompt {
		t.Errorf("the image model got %q, not the prompt %q", sent, res.Prompt)
	}
	off := booth(t, steps, []tooltest.ImageStep{picture()}, tooltest.Rule{})
	res = off.pb.Run(context.Background(), photobooth.Input{Wish: wish, Modifiers: new(false)})
	if !res.OK || statesHairAndEyes(res.Prompt) || strings.Contains(off.f.ChatRequests()[0].Messages[1].Text(), "copper") {
		t.Errorf("without the switch the identity was stated anyway: prompt %q", res.Prompt)
	}
}

// Extra references are attached beside the face reference, the face first.
func TestPhotoboothExtraReferences(t *testing.T) {
	r := booth(t, []tooltest.ChatStep{{Content: goodPlan}, {Content: passGate}}, []tooltest.ImageStep{picture()}, tooltest.Rule{})
	res := r.pb.Run(context.Background(), photobooth.Input{Wish: wish, Modifiers: new(false), Refs: []string{"body"}})
	if !res.OK || len(res.Refs) != 2 || res.Refs[0] != "face" || res.Refs[1] != "body" {
		t.Fatalf("refs %v, result %+v", res.Refs, res.Result)
	}
	if req := r.f.ImageRequests()[0]; len(req.References) != 2 {
		t.Errorf("the image model got %d references", len(req.References))
	}
}

func TestPhotoboothDeletesAMinorCodedImage(t *testing.T) {
	minor := `{"identity_match": true, "hair_match": true, "eyes_match": true, "differences": "none", "defects": [], "minor_coded": true, "minor_cue": "a school uniform", "apparent_age": 14, "summary": "A person in a school uniform in a classroom."}`
	r := booth(t, []tooltest.ChatStep{{Content: goodPlan}, {Content: minor}},
		[]tooltest.ImageStep{{Images: [][]byte{tooltest.JPEG(8, 8)}, Cost: "0.09"}}, tooltest.Rule{})
	pb, f, _, data := r.pb, r.f, r.data, r.data
	res := pb.Run(context.Background(), photobooth.Input{Wish: wish, Modifiers: new(false)})
	if res.OK || res.ReasonCode != tools.CodeMinorCoded || f.ImageCalls() != 1 {
		t.Fatalf("run %+v, %d images", res, f.ImageCalls())
	}
	if names := stored(t, data); len(names) != 0 {
		t.Errorf("a minor-coded picture was stored: %v", names)
	}
	if !strings.Contains(res.Reason, "school uniform") {
		t.Errorf("reason %q", res.Reason)
	}
}

func TestPhotoboothDropsAnImageItCannotCheck(t *testing.T) {
	r := booth(t, []tooltest.ChatStep{{Content: goodPlan},
		{Status: 500, Body: `{"error":{"message":"upstream down"}}`}, {Status: 500, Body: `{"error":{"message":"upstream down"}}`}, {Status: 500, Body: `{"error":{"message":"upstream down"}}`}},
		[]tooltest.ImageStep{picture()}, tooltest.Rule{})
	pb, _, core, data := r.pb, r.data, r.core, r.data
	res := pb.Run(context.Background(), photobooth.Input{Wish: wish, Modifiers: new(false)})
	if res.OK || res.ReasonCode != tools.CodeGateFailed || !strings.Contains(res.Reason, "upstream down") {
		t.Fatalf("run %+v", res)
	}
	if names := stored(t, data); len(names) != 0 {
		t.Errorf("an unchecked picture was stored: %v", names)
	}
	if day := tooltest.Day(t, core); day.Spent(tools.KindImage).USD != 0.09 {
		t.Errorf("the made picture must still be in the ledger: %+v", day.Entries)
	}
}

func TestPhotoboothSpendCap(t *testing.T) {
	tests := []struct {
		name  string
		paid  []tools.Entry
		calls int
		code  string
	}{
		{name: "at the cap", paid: []tools.Entry{{Tool: "mimic", Kind: tools.KindImage, CostUSD: 5, CostKnown: true}}, calls: 0, code: tools.CodeSpendCap},
		{name: "just below", paid: []tools.Entry{{Tool: "mimic", Kind: tools.KindImage, CostUSD: 4.91, CostKnown: true}}, calls: 1},
		{name: "chat does not count", paid: []tools.Entry{{Tool: "loupe", Kind: tools.KindChat, CostUSD: 50, CostKnown: true}}, calls: 1},
		{name: "unknown cost", paid: []tools.Entry{{Tool: "mimic", Kind: tools.KindImage}}, calls: 0, code: tools.CodeSpendCap},
		{name: "yesterday does not count", paid: []tools.Entry{{Time: time.Now().AddDate(0, 0, -1), Tool: "mimic", Kind: tools.KindImage, CostUSD: 50, CostKnown: true}}, calls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := booth(t, []tooltest.ChatStep{{Content: goodPlan}, {Content: passGate}}, []tooltest.ImageStep{picture()}, tooltest.Rule{})
			pb, f, core, _ := r.pb, r.f, r.core, r.data
			for _, entry := range tt.paid {
				if err := core.Record(entry); err != nil {
					t.Fatal(err)
				}
			}
			res := pb.Run(context.Background(), photobooth.Input{Wish: wish, Modifiers: new(false)})
			if f.ImageCalls() != tt.calls || res.OK != (tt.code == "") {
				t.Fatalf("run %+v, %d image calls; want %d", res, f.ImageCalls(), tt.calls)
			}
			if tt.code != "" && (res.ReasonCode != tt.code || f.Chats() != 0) {
				t.Errorf("at the cap the plan was still ordered: %+v, %d chats", res, f.Chats())
			}
		})
	}
}

func TestPhotoboothPolicyRefusal(t *testing.T) {
	rule := tooltest.Rule{Terms: []string{"school", "classroom"}}
	r := booth(t, nil, nil, rule)
	pb, f, _, _ := r.pb, r.f, r.data, r.data
	res := pb.Run(context.Background(), photobooth.Input{Wish: "kiss me behind the school gym"})
	if res.OK || res.ReasonCode != tools.CodePolicy || f.Chats() != 0 {
		t.Fatalf("run %+v, %d chats", res, f.Chats())
	}
	if !strings.Contains(res.Reason, "nothing was sent to the provider") {
		t.Errorf("reason %q", res.Reason)
	}
	r = booth(t, []tooltest.ChatStep{{Content: classPlan}}, nil, rule)
	pb, f = r.pb, r.f
	res = pb.Run(context.Background(), photobooth.Input{Wish: "me waiting for a lesson to end"})
	if res.OK || res.ReasonCode != tools.CodePolicy || f.Chats() != 1 || f.ImageCalls() != 0 {
		t.Fatalf("the written prompt was not checked: %+v, %d chats %d images", res, f.Chats(), f.ImageCalls())
	}
	declined := `{"refusal": "minor-coded"}`
	r = booth(t, []tooltest.ChatStep{{Content: declined}}, nil, tooltest.Rule{})
	pb, f = r.pb, r.f
	res = pb.Run(context.Background(), photobooth.Input{Wish: "me as a schoolgirl"})
	if res.OK || res.ReasonCode != tools.CodePolicy || !strings.Contains(res.Reason, "prompt model") || f.ImageCalls() != 0 {
		t.Fatalf("run %+v", res)
	}
}

func TestPhotoboothRefusesBadInput(t *testing.T) {
	tests := []struct {
		name string
		in   photobooth.Input
	}{
		{name: "empty wish", in: photobooth.Input{}},
		{name: "unknown ratio", in: photobooth.Input{Wish: wish, AspectRatio: "4:5"}},
		{name: "two expressions", in: photobooth.Input{Wish: wish, Expression: "smile", RandomExpression: true}},
		{name: "unknown reference", in: photobooth.Input{Wish: wish, Refs: []string{"ghost"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := booth(t, nil, nil, tooltest.Rule{})
			pb, f, _, _ := r.pb, r.f, r.data, r.data
			res := pb.Run(context.Background(), tt.in)
			if res.OK || res.ReasonCode != tools.CodeInvalidInput || f.Chats() != 0 {
				t.Fatalf("run %+v, %d chats", res, f.Chats())
			}
		})
	}
}

func TestPhotoboothDisabledWithoutKey(t *testing.T) {
	f := tooltest.New(t, nil, nil)
	core := tools.NewCore(tools.Config{DataDir: t.TempDir()}, tooltest.Rule{})
	tree, _ := tooltest.Tree(t)
	pb := photobooth.New(core, loupe.New(core, tree.Loupe), tree)
	res := pb.Run(context.Background(), photobooth.Input{Wish: wish})
	if res.OK || res.ReasonCode != tools.CodeDisabled || !strings.Contains(res.Reason, tools.EnvAPIKey) || f.Chats() != 0 {
		t.Fatalf("run %+v", res)
	}
}

func TestPhotoboothDryRun(t *testing.T) {
	r := booth(t, []tooltest.ChatStep{{Content: goodPlan}}, nil, tooltest.Rule{})
	pb, f, _, data := r.pb, r.f, r.data, r.data
	res := pb.Run(context.Background(), photobooth.Input{Wish: wish, Modifiers: new(false), DryRun: true})
	if !res.OK || !res.DryRun || res.Path != "" || f.ImageCalls() != 0 || len(stored(t, data)) != 0 {
		t.Fatalf("run %+v, %d images", res, f.ImageCalls())
	}
	if !strings.HasPrefix(res.Prompt, "The woman from the reference image stands on a rooftop") {
		t.Errorf("prompt %q", res.Prompt)
	}
}

func TestPhotoboothTextStaysShort(t *testing.T) {
	longGate := `{"identity_match": false, "hair_match": false, "eyes_match": false, "differences": "` + strings.Repeat("detail ", 200) + `", "minor_coded": false}`
	r := booth(t,
		[]tooltest.ChatStep{{Content: goodPlan}, {Content: longGate}, {Content: longGate}, {Content: longGate}},
		[]tooltest.ImageStep{picture(), picture(), picture()}, tooltest.Rule{})
	pb, _, _, _ := r.pb, r.data, r.data, r.data
	res := pb.Run(context.Background(), photobooth.Input{Wish: wish, Modifiers: new(false)})
	if res.OK || len([]rune(res.Text())) != tools.MaxText || !strings.HasPrefix(res.Text(), "no image: identity_mismatch") {
		t.Errorf("text of %d characters: %q", len([]rune(res.Text())), res.Text())
	}
}

func TestPhotoboothOrdersTheShapeTheModelTakes(t *testing.T) {
	r := booth(t, []tooltest.ChatStep{{Content: goodPlan}, {Content: passGate}}, []tooltest.ImageStep{picture()}, tooltest.Rule{})
	pb, f, core := r.pb, r.f, r.core
	core.ImageModel = "v5.5"
	f.SetModels(map[string]tooltest.ModelParameters{"v5.5": {Resolutions: []string{"1k", "2k"}, AspectRatios: []string{"3:4"}}})
	if res := pb.Run(context.Background(), photobooth.Input{Wish: wish, Modifiers: new(false)}); !res.OK || res.AspectRatio != "3:4" {
		t.Fatalf("run: %+v", res)
	}
	req := f.ImageRequests()[0]
	if req.Model != "v5.5" || req.Resolution != "1k" || req.AspectRatio != "3:4" || !req.Explicit || len(req.References) != 1 {
		t.Errorf("image request %+v", req)
	}
}
