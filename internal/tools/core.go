package tools

import (
	"context"
	"path/filepath"
	"slices"
	"sync"

	"github.com/neroka-app/neroka/internal/nanogpt"
)

// Core is what the three image tools share at run time.
type Core struct {
	Client         *nanogpt.Client
	Ledger         *Ledger
	Store          *Store
	DescriberModel string
	ImageModel     string
	DailyCapUSD    float64
	Rule           Rule
	problem        *Result    // set when nothing can run
	sizes          *sizeCache // what each image model takes for size
}

// sizeCache remembers the size parameters of the image models used so far.
type sizeCache struct {
	mu     sync.Mutex
	models map[string]nanogpt.ImageParameters
}

// tierWithRatio is the resolution sent beside an aspect_ratio: the smallest
// tier a model lists, which is also its cheapest.
const tierWithRatio = "1k"

// Size is how a picture is ordered from an image model.
type Size struct {
	Resolution  string // the resolution field
	AspectRatio string // the aspect_ratio field; empty when the model takes the ratio as the resolution
}

// Size asks the model's public metadata, once per process, how it takes an
// aspect ratio (RE-039: the model is configuration, so its request shape
// cannot be a constant). Without an answer, the ratio goes into resolution,
// the shape the originals proved on Seedream 5.0 Pro.
func (c *Core) Size(ctx context.Context, model, ratio string) Size {
	if c.sizes == nil {
		return Size{Resolution: ratio}
	}
	c.sizes.mu.Lock()
	params, known := c.sizes.models[model]
	c.sizes.mu.Unlock()
	if !known {
		found, err := c.Client.ImageParameters(ctx, model)
		if err != nil {
			return Size{Resolution: ratio}
		}
		c.sizes.mu.Lock()
		c.sizes.models[model] = found
		c.sizes.mu.Unlock()
		params = found
	}
	if slices.Contains(params.AspectRatios, ratio) && !slices.Contains(params.Resolutions, ratio) {
		return Size{Resolution: tierWithRatio, AspectRatio: ratio}
	}
	return Size{Resolution: ratio}
}

// NewCore builds the core from the configuration. It never fails: a missing
// key leaves the tools disabled and a wrong variable is reported; both say so
// on every call instead of crashing. Without a content rule nothing runs.
func NewCore(cfg Config, rule Rule) *Core {
	core := &Core{
		DescriberModel: cfg.DescriberModel,
		ImageModel:     cfg.ImageModel,
		DailyCapUSD:    cfg.DailyCapUSD,
		Rule:           rule,
	}
	switch {
	case cfg.Problem != "":
		core.problem = &Result{ReasonCode: CodeConfiguration, Reason: cfg.Problem}
	case cfg.APIKey == "":
		core.problem = &Result{ReasonCode: CodeDisabled, Reason: "the image tools are off: " + EnvAPIKey + " is not set"}
	case rule == nil:
		core.problem = &Result{ReasonCode: CodeDisabled, Reason: "the image tools are off: no content rule was given"}
	default:
		core.Client = nanogpt.New(cfg.BaseURL, cfg.APIKey)
		core.Ledger = NewLedger(filepath.Join(cfg.DataDir, "ledger"))
		core.Store = NewStore(filepath.Join(cfg.DataDir, "images"))
		core.sizes = &sizeCache{models: map[string]nanogpt.ImageParameters{}}
	}
	return core
}

// Refused reports why nothing can run, or nil when the tools are ready.
func (c *Core) Refused() *Result { return c.problem }

// WithProblem returns a core that refuses every call with the reason. A
// caller uses it when something went wrong after the core was built: an
// asset tree that did not load.
func (c *Core) WithProblem(code, reason string) *Core {
	refusing := *c
	refusing.problem = &Result{ReasonCode: code, Reason: reason}
	return &refusing
}

// Check applies the hard content rule to a text before anything is sent. It
// returns nil when the text is allowed.
func (c *Core) Check(what, text string) *Result {
	if d := c.Rule.Check(text); !d.Allowed {
		return &Result{
			ReasonCode: CodePolicy,
			Reason:     "the " + what + " breaks the one hard rule (" + d.Reason + "); nothing was sent to the provider",
		}
	}
	return nil
}

// Record writes one provider request into the spend ledger.
func (c *Core) Record(entry Entry) error { return c.Ledger.Record(entry) }

// Chat makes one chat call for a tool and records it in the ledger: counted,
// never capped.
func (c *Core) Chat(ctx context.Context, tool string, req nanogpt.ChatRequest) (nanogpt.ChatResult, error) {
	res, callErr := c.Client.Chat(ctx, req)
	recordErr := c.recordChat(tool, res)
	if callErr != nil {
		return res, callErr
	}
	return res, recordErr
}

// recordChat writes a call that the provider answered, even with a refusal.
func (c *Core) recordChat(tool string, res nanogpt.ChatResult) error {
	if res.Usage.TotalTokens == 0 && !res.Usage.CostKnown && res.RequestID == "" {
		return nil
	}
	return c.Record(Entry{
		Tool:             tool,
		Kind:             KindChat,
		CostUSD:          res.Usage.CostUSD,
		CostKnown:        res.Usage.CostKnown,
		PromptTokens:     res.Usage.PromptTokens,
		CompletionTokens: res.Usage.CompletionTokens,
		RequestID:        res.RequestID,
	})
}
