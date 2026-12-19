package tools_test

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
	"github.com/neroka-app/neroka/internal/config"
	"github.com/neroka-app/neroka/internal/nanogpt"
	"github.com/neroka-app/neroka/internal/tools"
	"github.com/neroka-app/neroka/internal/tools/promptcheck"
	"github.com/neroka-app/neroka/internal/tools/tooltest"
)

func TestLedgerCountsPerDayAndKind(t *testing.T) {
	dir := t.TempDir()
	l := tools.NewLedger(filepath.Join(dir, "ledger"))
	if spend, err := l.Spent(time.Now(), tools.KindImage); err != nil || spend.USD != 0 || spend.Count != 0 || spend.Unknown != 0 {
		t.Fatalf("a new ledger: %v, %+v", err, spend)
	}
	now := time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	for _, entry := range []tools.Entry{
		{Time: now, Tool: "photobooth", Kind: tools.KindImage, CostUSD: 0.09, CostKnown: true, RequestID: "a"},
		{Time: now, Tool: "photobooth", Kind: tools.KindImage, CostUSD: 0.09, CostKnown: true, RequestID: "b"},
		{Time: now, Tool: "loupe", Kind: tools.KindChat, CostUSD: 0.001, CostKnown: true},
		{Time: now, Tool: "mimic", Kind: tools.KindImage},
		{Time: now.AddDate(0, 0, 1), Tool: "mimic", Kind: tools.KindImage, CostUSD: 1, CostKnown: true},
	} {
		if err := l.Record(entry); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	spend, err := l.Spent(now, tools.KindImage)
	if err != nil || spend.USD != 0.18 || spend.Count != 3 || spend.Unknown != 1 {
		t.Errorf("image spend %v, %+v; want 0.18 over 3 images, 1 without a cost", err, spend)
	}
	if spend, err = l.Spent(now.AddDate(0, 0, 1), tools.KindImage); err != nil || spend.USD != 1 || spend.Count != 1 {
		t.Errorf("next day %v, %+v; want one image at 1.00", err, spend)
	}
	day, err := l.Day(now)
	if err != nil || len(day.Entries) != 4 || day.Date != "2026-12-19" {
		t.Fatalf("day %v, %+v", err, day)
	}
	if totals := day.ByTool(); totals["photobooth"] != 0.18 || totals["loupe"] != 0.001 {
		t.Errorf("totals per tool %v", totals)
	}
	info, err := os.Stat(filepath.Join(dir, "ledger", "2026-12-19.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("ledger file mode %v, err %v; want 0600", info, err)
	}
	if info, err = os.Stat(filepath.Join(dir, "ledger")); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("ledger dir mode %v, err %v; want 0700", info, err)
	}
}

func TestLedgerRefusesACorruptFile(t *testing.T) {
	dir := t.TempDir()
	l := tools.NewLedger(dir)
	if err := os.WriteFile(filepath.Join(dir, time.Now().UTC().Format(time.DateOnly)+".json"), []byte("["), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Spent(time.Now(), tools.KindImage); err == nil || !strings.Contains(err.Error(), "parse ledger") {
		t.Fatalf("spend of a corrupt ledger: %v, want a parse error", err)
	}
}

func TestStoreSavesPrivately(t *testing.T) {
	root := t.TempDir()
	s := tools.NewStore(root)
	saved, err := s.Save("photobooth", "rooftop", tooltest.JPEG(2, 2), map[string]string{"prompt": "x"})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if filepath.Ext(saved.Image) != ".jpg" || filepath.Ext(saved.Sidecar) != ".json" ||
		strings.TrimSuffix(saved.Image, ".jpg") != strings.TrimSuffix(saved.Sidecar, ".json") {
		t.Errorf("saved %+v, want one base name for both files", saved)
	}
	for path, want := range map[string]os.FileMode{saved.Image: 0o600, saved.Sidecar: 0o600, filepath.Dir(saved.Image): 0o700} {
		info, statErr := os.Stat(path)
		if statErr != nil || info.Mode().Perm() != want {
			t.Errorf("%s mode %v, err %v; want %o", path, info, statErr, want)
		}
	}
	again, err := s.Save("photobooth", "rooftop", tooltest.PNG(2, 2), map[string]string{"prompt": "y"})
	if err != nil || again.Image == saved.Image || filepath.Ext(again.Image) != ".png" {
		t.Errorf("second save %+v, err %v: a new name and a .png", again, err)
	}
	body, err := os.ReadFile(saved.Sidecar)
	if err != nil || !strings.Contains(string(body), `"prompt": "x"`) {
		t.Errorf("sidecar %q, err %v", body, err)
	}
}

func TestSlug(t *testing.T) {
	tests := []struct {
		text string
		want string
	}{
		{text: "Me on a rooftop at golden hour!", want: "me-on-a-rooftop-at-golden-hour"},
		{text: "  --selfie,, in a mirror--  ", want: "selfie-in-a-mirror"},
		{text: "!!!", want: "shot"},
		{text: "", want: "shot"},
		{text: strings.Repeat("word ", 20), want: "word-word-word-word-word-word-wo"},
		{text: "\ud55c\uad6d\uc5b4 \uc0ac\uc9c4", want: "shot"},
		{text: "\u00e9t\u00e9", want: "t"},
	}
	for _, tt := range tests {
		if got := tools.Slug(tt.text); got != tt.want {
			t.Errorf("slug %q of %q, want %q", got, tt.text, tt.want)
		}
	}
}

func TestClipKeepsSixHundredCharacters(t *testing.T) {
	long := strings.Repeat("é", 700)
	if got := tools.Clip(long); len([]rune(got)) != tools.MaxText || !strings.HasSuffix(got, "...") {
		t.Errorf("clip kept %d characters", len([]rune(got)))
	}
	if got := tools.Clip("short"); got != "short" {
		t.Errorf("a short text was changed: %q", got)
	}
}

func TestFromEnv(t *testing.T) {
	for _, name := range []string{
		tools.EnvAPIKey, tools.EnvBaseURL, tools.EnvDescriberModel, tools.EnvImageModel,
		tools.EnvAssetsDir, tools.EnvDailyCap, config.EnvDataDir,
	} {
		t.Setenv(name, "")
	}
	cfg := tools.FromEnv()
	if cfg.APIKey != "" || cfg.BaseURL != tools.DefaultBaseURL || cfg.DescriberModel != tools.DefaultDescriberModel ||
		cfg.ImageModel != tools.DefaultImageModel || cfg.DailyCapUSD != tools.DefaultDailyCapUSD || cfg.Problem != "" ||
		cfg.DataDir != "./data" || cfg.AssetsDir != filepath.Join(".", "data", "assets") {
		t.Errorf("defaults %+v", cfg)
	}
	t.Setenv(tools.EnvAPIKey, " key ")
	t.Setenv(tools.EnvBaseURL, "https://example.invalid/api/")
	t.Setenv(tools.EnvDescriberModel, "other/describer")
	t.Setenv(tools.EnvImageModel, "other/image")
	t.Setenv(config.EnvDataDir, "/srv/data")
	t.Setenv(tools.EnvAssetsDir, "/srv/assets")
	t.Setenv(tools.EnvDailyCap, "1.5")
	cfg = tools.FromEnv()
	if cfg.APIKey != "key" || cfg.BaseURL != "https://example.invalid/api" || cfg.DescriberModel != "other/describer" ||
		cfg.ImageModel != "other/image" || cfg.DailyCapUSD != 1.5 || cfg.Problem != "" || cfg.AssetsDir != "/srv/assets" {
		t.Errorf("overrides %+v", cfg)
	}
	t.Setenv(tools.EnvDailyCap, "-1")
	if cfg = tools.FromEnv(); !strings.Contains(cfg.Problem, tools.EnvDailyCap) {
		t.Errorf("a negative cap: %+v", cfg)
	}
	t.Setenv(tools.EnvDailyCap, "five")
	if cfg = tools.FromEnv(); !strings.Contains(cfg.Problem, tools.EnvDailyCap) {
		t.Errorf("a word as cap: %+v", cfg)
	}
	t.Setenv(tools.EnvDailyCap, "0")
	if cfg = tools.FromEnv(); cfg.Problem != "" || cfg.DailyCapUSD != 0 {
		t.Errorf("a zero cap is valid: %+v", cfg)
	}
}

func TestCoreRefusals(t *testing.T) {
	tests := []struct {
		name string
		cfg  tools.Config
		rule tools.Rule
		code string
	}{
		{name: "no key", cfg: tools.Config{DailyCapUSD: 5}, rule: tooltest.Rule{}, code: tools.CodeDisabled},
		{name: "wrong variable", cfg: tools.Config{APIKey: "k", Problem: "NEROKA_IMAGE_DAILY_CAP_USD: bad"}, rule: tooltest.Rule{}, code: tools.CodeConfiguration},
		{name: "no rule", cfg: tools.Config{APIKey: "k", DailyCapUSD: 5}, code: tools.CodeDisabled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core := tools.NewCore(tt.cfg, tt.rule)
			refused := core.Refused()
			if refused == nil || refused.ReasonCode != tt.code || refused.Reason == "" {
				t.Fatalf("refused %+v, want %s with a reason", refused, tt.code)
			}
		})
	}
	core := tools.NewCore(tools.Config{APIKey: "k", BaseURL: "https://example.invalid", DataDir: t.TempDir(), DailyCapUSD: 5}, tooltest.Rule{Terms: []string{"school"}})
	if core.Refused() != nil {
		t.Fatal("a complete core is refused")
	}
	if hit := core.Check("wish", "kiss me at school"); hit == nil || hit.ReasonCode != tools.CodePolicy || !strings.Contains(hit.Reason, "nothing was sent") {
		t.Errorf("policy hit %+v", hit)
	}
	if hit := core.Check("wish", "a rooftop at dusk"); hit != nil {
		t.Errorf("an allowed wish: %+v", hit)
	}
}

func TestSelectRefsAlwaysStartsWithTheDefaults(t *testing.T) {
	tree, _ := tooltest.Tree(t)
	refs, unknown := tools.SelectRefs(tree.Refs, []string{"body"}, []string{"body", "ghost", "face"})
	if got := refIDs(refs); !slices.Equal(got, []string{"face", "body"}) {
		t.Errorf("refs %v", got)
	}
	if !slices.Equal(unknown, []string{"ghost"}) {
		t.Errorf("unknown %v", unknown)
	}
	if refs, unknown = tools.SelectRefs(tree.Refs, nil, nil); len(refs) != 1 || refs[0].ID != "face" || unknown != nil {
		t.Errorf("defaults alone: %v %v", refs, unknown)
	}
	if used := tools.RefsUsed(refs); len(used) != 1 || used[0].ID != "face" || len(used[0].SHA256) != 64 || used[0].File != "face.jpg" {
		t.Errorf("refs used %+v", used)
	}
}

func refIDs(refs []*assets.Ref) []string {
	ids := make([]string, 0, len(refs))
	for _, ref := range refs {
		ids = append(ids, ref.ID)
	}
	return ids
}

type gateFunc func(context.Context, tools.GateRequest) (tools.Verdict, error)

func (f gateFunc) Gate(ctx context.Context, req tools.GateRequest) (tools.Verdict, error) {
	return f(ctx, req)
}

func TestRenderNeedsTheDefaultReference(t *testing.T) {
	f := tooltest.New(t, nil, []tooltest.ImageStep{{Images: [][]byte{tooltest.JPEG(2, 2)}}})
	tree, _ := tooltest.Tree(t)
	body, _ := tree.Refs.Get("body")
	_, failed := tools.Render(context.Background(), tooltest.Core(t, f), gateFunc(pass), tools.RenderRequest{
		Tool: "photobooth", Prompt: "a photo", Ratio: "3:4", Slug: "shot", Refs: []*assets.Ref{body},
	})
	if failed == nil || failed.ReasonCode != tools.CodeNoReference || f.ImageCalls() != 0 {
		t.Fatalf("render without the default reference: %+v, %d image calls", failed, f.ImageCalls())
	}
}

func pass(context.Context, tools.GateRequest) (tools.Verdict, error) {
	return tools.Verdict{IdentityMatch: true}, nil
}

func TestFromError(t *testing.T) {
	provider := &nanogpt.Error{Reason: nanogpt.ReasonTimeout, Message: "late"}
	if got := tools.FromError(provider); got.ReasonCode != string(nanogpt.ReasonTimeout) || got.Reason != "late" {
		t.Errorf("provider error %+v", got)
	}
	if got := tools.FromError(errors.New("disk full")); got.ReasonCode != tools.CodeIO || got.Reason != "disk full" {
		t.Errorf("other error %+v", got)
	}
}

func TestPlanFailure(t *testing.T) {
	if got := tools.PlanFailure(&promptcheck.RefusalError{Text: "minor-coded"}); got.ReasonCode != tools.CodePolicy || !strings.Contains(got.Reason, "minor-coded") {
		t.Errorf("refusal %+v", got)
	}
	if got := tools.PlanFailure(&promptcheck.InvalidPlanError{Issues: []string{"a"}}); got.ReasonCode != tools.CodePlanInvalid || !strings.Contains(got.Reason, "a") {
		t.Errorf("invalid plan %+v", got)
	}
	if got := tools.PlanFailure(&nanogpt.Error{Reason: nanogpt.ReasonRateLimited}); got.ReasonCode != string(nanogpt.ReasonRateLimited) {
		t.Errorf("provider error %+v", got)
	}
}

func TestReadImage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "photo.jpg")
	if err := os.WriteFile(path, tooltest.JPEG(3, 3), 0o600); err != nil {
		t.Fatal(err)
	}
	img, err := tools.ReadImage(path)
	if err != nil || img.Name != "photo.jpg" || img.MIME != "image/jpeg" || !strings.HasPrefix(img.DataURL(), "data:image/jpeg;base64,") {
		t.Fatalf("read %+v, %v", img, err)
	}
	if tools.Extension(img.Data) != ".jpg" || tools.Extension(tooltest.PNG(1, 1)) != ".png" || tools.Extension([]byte("RIFF\x00\x00\x00\x00WEBP")) != ".webp" {
		t.Error("extensions")
	}
	notes := filepath.Join(dir, "notes.txt")
	if writeErr := os.WriteFile(notes, []byte("text"), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	for name, path := range map[string]string{
		"missing":   filepath.Join(dir, "gone.jpg"),
		"directory": dir,
		"not image": notes,
	} {
		if _, readErr := tools.ReadImage(path); readErr == nil {
			t.Errorf("%s was read as an image", name)
		}
	}
}

func TestCoreSizeFollowsTheModelMetadata(t *testing.T) {
	f := tooltest.New(t, nil, nil)
	core := tooltest.Core(t, f)
	core.ImageModel = "v5.5"
	f.SetModels(map[string]tooltest.ModelParameters{
		"pro":  {Resolutions: []string{"1:1", "3:4"}},
		"v5.5": {Resolutions: []string{"1k", "2k"}, AspectRatios: []string{"3:4", "1:1"}},
	})
	tests := []struct {
		model string
		want  tools.Size
	}{
		{model: "pro", want: tools.Size{Resolution: "3:4"}},
		{model: "v5.5", want: tools.Size{Resolution: "1k", AspectRatio: "3:4"}},
		{model: "unknown", want: tools.Size{Resolution: "3:4"}},
	}
	for _, tt := range tests {
		before := f.Metadata()
		if got := core.Size(context.Background(), tt.model, "3:4"); got != tt.want {
			t.Errorf("%s: %+v, want %+v", tt.model, got, tt.want)
		}
		again := core.Size(context.Background(), tt.model, "3:4")
		// A model the catalogue knows is asked once; an unknown one is not
		// remembered, and the proven shape is used every time.
		asks := 1
		if tt.model == "unknown" {
			asks = 2
		}
		if again != tt.want || f.Metadata() != before+asks {
			t.Errorf("%s: second call %+v, %d metadata requests, want %d", tt.model, again, f.Metadata()-before, asks)
		}
	}
}
