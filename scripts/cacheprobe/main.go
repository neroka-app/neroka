// Command cacheprobe measures the provider's prompt cache on a Neroka-shaped
// conversation: the same prefix twice in a row, then with a lookup in
// between. It is a script, not a test: NEROKA_ZAI_API_KEY, optionally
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
	store := &memoryStore{}
	for i := range 60 {
		store.msgs = append(store.msgs, window.Message{ID: snowflake.ID(1000 + i), AuthorID: 2, Author: "ann",
			Content: fmt.Sprintf("message %d: %s", i, strings.Repeat("we talked about the day and what to cook for dinner ", 4)), Self: i%2 == 1})
	}
	b := agent.NewWindowBuilder(window.Config{Messages: 40, MaxChars: 6000})
	w := b.Build(1, store.msgs)
	base := agent.Completion{
		System:   strings.Repeat("You are Neroka. ", 40) + "\n\n" + agent.ToolNote(w.Oldest),
		Messages: append(w.Prompt(), fantasy.NewUserMessage("ann wrote:\nwhat did we say about dinner")),
		Tool:     window.NewTool(store, 1, &window.ToolState{}, slog.New(slog.DiscardHandler)),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	call := func(label string, c agent.Completion) {
		start := time.Now()
		out, callErr := gen.Complete(ctx, c)
		if callErr != nil {
			fmt.Printf("%-28s ERROR %v\n", label, callErr)
			return
		}
		fmt.Printf("%-28s cached=%-6d latency=%-8s tool_calls=%d text=%q\n", label, out.CachedTokens, time.Since(start).Round(time.Millisecond), out.ToolCalls, firstLine(out.Text))
	}
	call("1 first call", base)
	call("2 identical prefix", base)
	lookup := base
	lookup.Messages = append(append([]fantasy.Message{}, base.Messages...), fantasy.NewUserMessage("ann wrote:\nwhat was the very first thing i said"))
	call("3 lookup in between", lookup)
	call("4 identical prefix again", base)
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
