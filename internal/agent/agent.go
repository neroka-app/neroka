// Package agent runs one stateless turn: the system prompt plus exactly one
// user message, through a fantasy provider at an OpenAI-compatible endpoint.
package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"charm.land/fantasy"
	"github.com/disgoorg/snowflake/v2"

	"github.com/neroka-app/neroka/internal/window"
)

// Request is one inbound message.
type Request struct {
	Attachments []string // "[attachment: name]" entries, never opened
	Author      string   // display name
	Text        string   // message text, mentions rendered as text
	ChannelID   snowflake.ID
	MessageID   snowflake.ID
	AuthorID    snowflake.ID
}

// Input is the user message the model sees.
func (r Request) Input() string {
	var b strings.Builder
	b.WriteString(r.Author)
	b.WriteString(" wrote:\n")
	b.WriteString(r.Text)
	for _, a := range r.Attachments {
		b.WriteString("\n")
		b.WriteString(a)
	}
	return b.String()
}

// Reply is the outcome of a turn. Messages is never empty.
type Reply struct {
	Messages []string // plain channel messages, in order
	Outcome  string   // OutcomeReply, OutcomePolicy, OutcomeBlocked or OutcomeFailed
	Reason   string   // why the model was not or could not be used
	Stats    Stats    // what the model saw and did
}

// Stats is the per-turn measurement that ends in the structured log line.
type Stats struct {
	WindowMessages int
	WindowChars    int
	ToolCalls      int
	CachedTokens   int // cached prompt tokens, when the provider reports them
}

// Turn outcomes.
const (
	OutcomeReply   = "reply"
	OutcomePolicy  = "policy"
	OutcomeBlocked = "blocked"
	OutcomeFailed  = "failed"
)

// Notice lines: one plain message each, in her voice. Silence is the worst
// failure, so every broken turn still ends in one of these.
const (
	NoticeBlocked = "my head just went blank, whatever i wanted to say got blocked on the way out. ask me again in a bit"
	NoticeFailed  = "something broke on my end and i lost my words. give me a minute and try me again"
	RefusalPolicy = "no, not that. tell me something else"
)

// Decision is the verdict of a Policy.
type Decision struct {
	Reason  string // set when denied
	Allowed bool
}

// Policy is called before the model sees a message.
type Policy interface {
	Check(msg Request) Decision
}

// Generator produces one completion for a system prompt and a user message.
type Generator interface {
	Generate(ctx context.Context, system, user string) (string, error)
}

// Completion is one provider call: the system prompt, the conversation, and
// the optional tool of the channel.
type Completion struct {
	System   string
	Messages []fantasy.Message
	Tool     fantasy.AgentTool // nil: no tool
}

// Outcome is a provider answer with its measurements.
type Outcome struct {
	Text         string
	ToolCalls    int
	CachedTokens int
}

// ContextGenerator is a Generator that takes a whole conversation. The
// engine uses it when present and falls back to Generate otherwise.
type ContextGenerator interface {
	Complete(ctx context.Context, c Completion) (Outcome, error)
}

// DefaultWindowTimeout is the budget of the channel read before a turn.
const DefaultWindowTimeout = 4 * time.Second

// ToolNote is appended to the system prompt when the channel tool exists.
// It is static: nothing volatile goes into the system prompt.
// toolNote is appended to the system prompt when the window is on. The
// earliest id changes only when the anchor moves, which is exactly when the
// prefix changes anyway, so the cached prefix stays stable between turns.
func ToolNote(earliest snowflake.ID) string {
	return "Before the last user message comes the earlier conversation of this Discord channel: each user turn is quoted speech by the named author, each assistant turn is something you already said. You have already answered all of it; respond only to the last user message, in your own voice (lowercase, plain text, English). The earliest message you can see has id " + earliest.String() + ". When someone refers to something said earlier than that, call read_earlier_messages with before set to that id; never call it for small talk."
}

// HangulReminder is appended to the system prompt for the one regeneration.
const HangulReminder = "The previous answer contained Korean. Write in English only; \"oppa\" is the only Korean word you use."

// Engine is the turn engine.
type Engine struct {
	System    string
	Generator Generator
	Policy    Policy
	Log       *slog.Logger
	// Store and Builder turn the conversation window on: every turn reads
	// the channel's recent messages and offers the channel tool.
	Store   window.Store
	Builder *window.Builder
	// WindowTimeout bounds the channel read; zero means DefaultWindowTimeout.
	// A slow, rate-limited or failed read costs the window, never the reply.
	WindowTimeout time.Duration
}

// Reply runs one turn: policy, model, English check, outbound rules. It
// always returns at least one message.
func (e *Engine) Reply(ctx context.Context, msg Request) Reply {
	if e.Policy != nil {
		if d := e.Policy.Check(msg); !d.Allowed {
			e.log(msg, "policy_denied", d.Reason)
			return Reply{Messages: []string{RefusalPolicy}, Outcome: OutcomePolicy, Reason: d.Reason}
		}
	}
	text, stats, err := e.complete(ctx, msg)
	if err != nil {
		outcome, notice := OutcomeFailed, NoticeFailed
		if errors.Is(err, ErrBlocked) {
			outcome, notice = OutcomeBlocked, NoticeBlocked
		}
		e.log(msg, outcome, err.Error())
		return Reply{Messages: []string{notice}, Outcome: outcome, Reason: err.Error()}
	}
	messages := Format(text)
	if len(messages) == 0 {
		const reason = "provider returned an empty answer"
		e.log(msg, OutcomeBlocked, reason)
		return Reply{Messages: []string{NoticeBlocked}, Outcome: OutcomeBlocked, Reason: reason}
	}
	e.log(msg, OutcomeReply, "")
	return Reply{Messages: messages, Outcome: OutcomeReply, Stats: stats}
}

// complete calls the model and enforces the English rule: Hangul triggers
// exactly one regeneration with a reminder; if Hangul remains, the answer is
// sent anyway and logged.
func (e *Engine) complete(ctx context.Context, msg Request) (string, Stats, error) {
	var stats Stats
	c, err := e.completion(ctx, msg, &stats)
	if err != nil {
		e.log(msg, "window_failed", err.Error())
		c = Completion{System: e.System, Messages: []fantasy.Message{fantasy.NewUserMessage(msg.Input())}}
	}
	answer, err := e.run(ctx, c, msg.Input(), &stats)
	if err != nil {
		return "", stats, err
	}
	if HasHangul(answer.Text) {
		c.System += "\n\n" + HangulReminder
		if answer, err = e.run(ctx, c, msg.Input(), &stats); err != nil {
			return "", stats, err
		}
		if HasHangul(answer.Text) {
			e.log(msg, "hangul_persisted", "answer still contains Hangul after one regeneration; sending it anyway")
		}
	}
	if _, broken := Broken(answer.Text); broken {
		// a decoding breakdown: one regeneration, then only the text before
		// the run
		e.log(msg, "broken_answer", "degenerate output; regenerating once")
		if answer, err = e.run(ctx, c, msg.Input(), &stats); err != nil {
			return "", stats, err
		}
		if before, still := Broken(answer.Text); still {
			e.log(msg, "broken_answer", "still degenerate after one regeneration; sending the text before the run")
			answer.Text = before
		}
	}
	return answer.Text, stats, nil
}

// run makes one provider call, through the context generator when the
// generator is one, and folds its measurements into stats.
func (e *Engine) run(ctx context.Context, c Completion, user string, stats *Stats) (Outcome, error) {
	cg, ok := e.Generator.(ContextGenerator)
	if !ok {
		text, err := e.Generator.Generate(ctx, c.System, user)
		return Outcome{Text: text}, err
	}
	out, err := cg.Complete(ctx, c)
	stats.ToolCalls += out.ToolCalls
	if out.CachedTokens > stats.CachedTokens {
		stats.CachedTokens = out.CachedTokens
	}
	return out, err
}

// completion builds the provider call for a message: the conversation window
// of its channel (when on), then the new message.
func (e *Engine) completion(ctx context.Context, msg Request, stats *Stats) (Completion, error) {
	c := Completion{System: e.System, Messages: []fantasy.Message{fantasy.NewUserMessage(msg.Input())}}
	if e.Store == nil || e.Builder == nil || e.Builder.Config.Messages <= 0 {
		return c, nil
	}
	timeout := e.WindowTimeout
	if timeout == 0 {
		timeout = DefaultWindowTimeout
	}
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	latest, err := e.Store.Latest(readCtx, msg.ChannelID, 100)
	if err != nil {
		return c, fmt.Errorf("read channel: %w", err)
	}
	before := latest[:0]
	for _, m := range latest {
		if m.ID < msg.MessageID { // the trigger message itself is not part of the window
			before = append(before, m)
		}
	}
	w := e.Builder.Build(msg.ChannelID, before)
	stats.WindowMessages, stats.WindowChars = w.Messages, w.Chars
	c.Messages = append(w.Prompt(), fantasy.NewUserMessage(msg.Input()))
	c.System += "\n\n" + ToolNote(w.Oldest)
	c.Tool = window.NewTool(e.Store, msg.ChannelID, &window.ToolState{}, e.Log)
	return c, nil
}

func (e *Engine) log(msg Request, outcome, reason string) {
	if e.Log != nil {
		e.Log.Warn("turn_detail",
			"channel_id", msg.ChannelID.String(),
			"message_id", msg.MessageID.String(),
			"author", msg.Author,
			"outcome", outcome,
			"reason", reason)
	}
}

// HasHangul reports whether s contains a Hangul syllable or jamo.
func HasHangul(s string) bool {
	for _, r := range s {
		switch {
		case r >= 0x1100 && r <= 0x11FF, // Jamo
			r >= 0x3130 && r <= 0x318F, // compatibility Jamo
			r >= 0xAC00 && r <= 0xD7A3: // syllables
			return true
		}
	}
	return false
}

// MaxAttempts is the number of provider attempts per completion: the first
// try plus two retries.
const MaxAttempts = 3

// NewWindowBuilder returns the conversation window builder for the limits.
func NewWindowBuilder(cfg window.Config) *window.Builder {
	return window.New(cfg)
}
