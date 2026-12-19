// Command cacheprobe measures the provider's prompt cache on a Neroka-shaped
// conversation: the same prefix twice in a row, then with a lookup in
// between, then twice again. It is a script, not a test: NEROKA_ZAI_API_KEY, optionally
// NEROKA_BASE_URL and NEROKA_MODEL, must be set.
//
//	go run ./scripts/cacheprobe
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"charm.land/fantasy"
	"github.com/disgoorg/snowflake/v2"

	"github.com/neroka-app/neroka/internal/agent"
	"github.com/neroka-app/neroka/internal/config"
	"github.com/neroka-app/neroka/internal/persona"
	"github.com/neroka-app/neroka/internal/window"
)

// memoryStore serves a fixed history.
type memoryStore struct{ msgs []window.Message }

func (m *memoryStore) Latest(context.Context, snowflake.ID, int) ([]window.Message, error) {
	return m.msgs, nil
}

func (m *memoryStore) Before(_ context.Context, _ snowflake.ID, before snowflake.ID, limit int) ([]window.Message, error) {
	var out []window.Message
	for _, x := range m.msgs {
		if x.ID < before {
			out = append(out, x)
		}
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func main() {
	cfg, err := config.FromEnv()
	if err != nil && !strings.Contains(err.Error(), config.EnvDiscordToken) && !strings.Contains(err.Error(), config.EnvGuilds) {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(1)
	}
	gen, genErr := agent.NewFantasyGenerator(context.Background(), cfg.BaseURL, cfg.ZAIKey, cfg.Model)
	if genErr != nil {
		fmt.Fprintln(os.Stderr, genErr)
		os.Exit(1)
	}
	// a conversation of 60 messages with the prefix well past 3,000 tokens
	store := &memoryStore{}
	for i := range 60 {
		store.msgs = append(store.msgs, window.Message{ID: snowflake.ID(1000 + i), AuthorID: 2, Author: "ann",
			Content: fmt.Sprintf("message %d: %s", i, strings.Repeat("we talked about the day and what to cook for dinner, and the train was late again ", 3)), Self: i%2 == 1})
	}
	b := agent.NewWindowBuilder(window.Config{Messages: 40, MaxChars: 600000})
	w := b.Build(1, store.msgs)
	base := agent.Completion{
		System:   systemPrompt() + "\n\n" + agent.ToolNote(w.Oldest),
		Messages: append(w.Prompt(), fantasy.NewUserMessage("ann wrote:\ngood morning oppa")),
		Tools:    []fantasy.AgentTool{window.NewTool(store, 1, &window.ToolState{}, slog.New(slog.DiscardHandler))},
	}
	prefixChars := len(base.System)
	for _, m := range base.Messages {
		prefixChars += len(fmt.Sprint(m.Content))
	}
	fmt.Printf("prefix: %d messages, about %d characters\n", len(base.Messages), prefixChars)
	// the tool call is the only difference between the two variants
	lookup := base
	lookup.Messages = append(append([]fantasy.Message{}, base.Messages...), fantasy.NewUserMessage("ann wrote:\nwhat was the very first message in this channel, word for word"))
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	call := func(label string, c agent.Completion) {
		start := time.Now()
		out, callErr := gen.Complete(ctx, c)
		if callErr != nil {
			fmt.Printf("%-26s ERROR %v\n", label, callErr)
			return
		}
		fmt.Printf("%-26s cached=%-6d latency=%-8s tool_calls=%d text=%q\n", label, out.CachedTokens, time.Since(start).Round(time.Millisecond), out.ToolCalls, firstLine(out.Text))
	}
	call("1 prefix", base)
	call("2 prefix again", base)
	call("3 lookup (tool call)", lookup)
	call("4 prefix again", base)
	call("5 prefix again", base)
}

// systemPrompt is the embedded seed, the production shape of the prompt.
func systemPrompt() string {
	dir, err := os.MkdirTemp("", "cacheprobe")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	p, err := persona.Load(dir, "seed")
	if err != nil {
		panic(err)
	}
	return p.Text
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 60 {
		s = s[:60]
	}
	return s
}
