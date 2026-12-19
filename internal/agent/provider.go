package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/openai"
)

// ErrBlocked marks an error where the provider refused or filtered the
// request. Wrapping it lets errors.Is tell a filter from a plain failure.
var ErrBlocked = errors.New("provider blocked the request")

// Provider error codes and words that mean a content filter, as sent by
// OpenAI-compatible hosts (z.ai uses code "1301" and "1113").
var (
	filterCodes  = []string{"1301", "1113", "content_filter", "content_policy_violation", "sensitive_content_detected", "data_inspection_failed"}
	filterWords  = []string{"content filter", "sensitive", "unsafe", "inappropriate content", "safety"}
	retryBackoff = time.Second
)

// FantasyGenerator is a Generator backed by a fantasy provider at an
// OpenAI-compatible endpoint. It retries 429 and 5xx answers up to two times
// with exponential backoff and never retries a content error.
type FantasyGenerator struct {
	model   fantasy.LanguageModel
	backoff time.Duration // base delay; doubles per retry
}

// NewFantasyGenerator builds the generator for the endpoint and model.
func NewFantasyGenerator(ctx context.Context, baseURL, apiKey, model string) (*FantasyGenerator, error) {
	provider, err := openai.New(openai.WithBaseURL(baseURL), openai.WithAPIKey(apiKey))
	if err != nil {
		return nil, fmt.Errorf("build model provider: %w", err)
	}
	langModel, err := provider.LanguageModel(ctx, model)
	if err != nil {
		return nil, fmt.Errorf("load model %s: %w", model, err)
	}
	return &FantasyGenerator{model: langModel, backoff: retryBackoff}, nil
}

// SetBackoff changes the retry delay. It is for tests.
func (g *FantasyGenerator) SetBackoff(d time.Duration) { g.backoff = d }

// Generate implements Generator.
func (g *FantasyGenerator) Generate(ctx context.Context, system, user string) (string, error) {
	out, err := g.Complete(ctx, Completion{System: system, Messages: []fantasy.Message{fantasy.NewUserMessage(user)}})
	return out.Text, err
}

// Complete implements ContextGenerator: one agent loop with the turn's tool,
// the same retry rule as Generate.
func (g *FantasyGenerator) Complete(ctx context.Context, c Completion) (Outcome, error) {
	var last error
	for attempt := range MaxAttempts {
		if attempt > 0 {
			if err := sleepCtx(ctx, g.backoff<<(attempt-1)); err != nil {
				return Outcome{}, err
			}
		}
		out, err := g.once(ctx, c)
		if err == nil {
			return out, nil
		}
		last = err
		verdict := classify(err)
		if verdict.retryable && ctx.Err() == nil {
			continue
		}
		if verdict.blocked {
			return Outcome{}, fmt.Errorf("%w: %w", ErrBlocked, last)
		}
		return Outcome{}, last
	}
	return Outcome{}, last
}

func (g *FantasyGenerator) once(ctx context.Context, c Completion) (Outcome, error) {
	opts := []fantasy.AgentOption{fantasy.WithMaxRetries(0)}
	if len(c.Tools) > 0 {
		opts = append(opts, fantasy.WithTools(c.Tools...))
	}
	// the system prompt is the first message of every call, so the cached
	// prefix starts with it
	messages := append([]fantasy.Message{fantasy.NewSystemMessage(c.System)}, c.Messages...)
	result, err := fantasy.NewAgent(g.model, opts...).Generate(ctx, fantasy.AgentCall{Messages: messages})
	if err != nil {
		return Outcome{}, err
	}
	if result.Response.FinishReason == fantasy.FinishReasonContentFilter {
		return Outcome{}, fmt.Errorf("%w: finish_reason content_filter", ErrBlocked)
	}
	var text strings.Builder
	for _, part := range result.Response.Content {
		if tc, ok := fantasy.AsContentType[fantasy.TextContent](part); ok {
			text.WriteString(tc.Text)
		}
	}
	// every call the model made counts, also the one that ended the turn
	calls := 0
	for _, step := range result.Steps {
		calls += len(step.Content.ToolCalls())
	}
	return Outcome{
		Text:         text.String(),
		ToolCalls:    calls,
		CachedTokens: int(result.TotalUsage.CacheReadTokens),
	}, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// classify reports whether err is worth retrying and whether it is a filter.
// classification says what to do with a provider error.
type classification struct {
	retryable bool
	blocked   bool
}

func classify(err error) classification {
	var pe *fantasy.ProviderError
	if !errors.As(err, &pe) {
		blocked := errors.Is(err, ErrBlocked)
		return classification{retryable: !blocked && !errors.Is(err, context.DeadlineExceeded), blocked: blocked}
	}
	switch {
	case pe.StatusCode == http.StatusTooManyRequests, pe.StatusCode >= 500, pe.StatusCode == http.StatusRequestTimeout:
		return classification{retryable: true}
	case pe.StatusCode >= 400 && pe.StatusCode < 500:
		return classification{blocked: isFilter(pe)}
	case pe.StatusCode >= 200 && pe.StatusCode < 300:
		return classification{blocked: isFilter(pe)}
	default:
		return classification{}
	}
}

// isFilter recognises the error codes and words OpenAI-compatible hosts use
// for a content filter (z.ai sends code "1301" and "1113").
func isFilter(pe *fantasy.ProviderError) bool {
	code := strings.ToLower(pe.ErrorType)
	msg := strings.ToLower(pe.Message)
	if slices.Contains(filterCodes, code) {
		return true
	}
	for _, w := range filterWords {
		if strings.Contains(msg, w) {
			return true
		}
	}
	return false
}
