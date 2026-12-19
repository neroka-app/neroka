// Package window builds the conversation Neroka sees on a turn: the channel's
// recent messages as prompt turns, starting at a stable anchor so that the
// provider's prompt cache is hit, and the tool that reads further back.
package window

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"charm.land/fantasy"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

// Message is one channel message, as the store returns it.
type Message struct {
	Attachments []string // "[attachment: name]" entries, never opened
	Author      string
	Content     string
	AuthorID    snowflake.ID
	ID          snowflake.ID
	OtherBot    bool // another bot account: left out
	Self        bool // one of her own messages
}

// IsOtherBot classifies a message as another bot's: flagged as a bot, not
// posted through a webhook, and not her own (her messages carry the bot
// flag too).
func IsOtherBot(self, bot, webhook bool) bool {
	return bot && !webhook && !self
}

// Store reads a channel's messages, oldest first.
type Store interface {
	// Latest returns up to limit messages ending at the newest.
	Latest(ctx context.Context, channelID snowflake.ID, limit int) ([]Message, error)
	// Before returns up to limit messages older than beforeID.
	Before(ctx context.Context, channelID, beforeID snowflake.ID, limit int) ([]Message, error)
}

// Config bounds the window.
type Config struct {
	Messages int // N; 0 turns the window off
	MaxChars int // oldest turns are dropped first
}

// Defaults for NEROKA_CONTEXT_MESSAGES and NEROKA_CONTEXT_MAX_CHARS.
const (
	DefaultMessages = 40
	DefaultMaxChars = 6000
)

// Tool limits: at most two lookups per turn, and the results count toward
// the per-turn character cap.
const (
	ToolName           = "read_earlier_messages"
	ToolDefaultLimit   = 30
	ToolMaxLimit       = 50
	ToolMaxCalls       = 2
	ToolMaxResultChars = 6000
)

// Turn is one prompt turn: a user turn (a human or webhook author) or an
// assistant turn (her own message).
type Turn struct {
	Self bool
	Text string
}

// Window is the result of one build.
type Window struct {
	// Oldest is the id of the oldest message inside the window; the tool's
	// "before" parameter.
	Oldest snowflake.ID
	Turns  []Turn
	// Messages counts the channel messages inside the window.
	Messages int
	// Chars is the rendered size of the turns.
	Chars int
}

// Prompt renders the window as fantasy messages.
func (w Window) Prompt() []fantasy.Message {
	msgs := make([]fantasy.Message, 0, len(w.Turns))
	for _, t := range w.Turns {
		if t.Self {
			msgs = append(msgs, fantasy.Message{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.TextPart{Text: t.Text}}})
			continue
		}
		msgs = append(msgs, fantasy.NewUserMessage(t.Text))
	}
	return msgs
}

// Builder keeps the per-channel anchors in memory; after a restart the
// window is simply the newest N messages.
type Builder struct {
	Config Config

	anchors map[snowflake.ID]snowflake.ID
}

// New creates a builder.
func New(cfg Config) *Builder {
	return &Builder{Config: cfg, anchors: make(map[snowflake.ID]snowflake.ID)}
}

// Build renders the conversation in msgs (oldest first, the trigger message
// already removed). The window starts at the channel's anchor and runs to
// the newest message, so its prefix stays byte-identical between turns; the
// anchor moves forward only when the window has grown past twice N, and
// then jumps so that N messages remain.
func (b *Builder) Build(channelID snowflake.ID, msgs []Message) Window {
	if b.Config.Messages <= 0 {
		return Window{}
	}
	anchor, known := b.anchors[channelID]
	if !known {
		if len(msgs) > b.Config.Messages {
			msgs = msgs[len(msgs)-b.Config.Messages:]
		}
	} else {
		start := 0
		for start < len(msgs) && msgs[start].ID < anchor {
			start++
		}
		msgs = msgs[start:]
		if len(msgs) > 2*b.Config.Messages {
			known = false
			msgs = msgs[len(msgs)-b.Config.Messages:]
		}
	}
	if len(msgs) > 0 && !known {
		anchor = msgs[0].ID
		b.anchors[channelID] = anchor
	}
	r := render(msgs)
	for r.Chars > b.Config.MaxChars && len(r.turns) > 1 {
		r.Chars -= len(r.turns[0].Text) + 1
		r.turns = r.turns[1:]
	}
	w := Window{Turns: make([]Turn, 0, len(r.turns)), Messages: r.Messages, Chars: r.Chars}
	for _, t := range r.turns {
		w.Turns = append(w.Turns, t.Turn)
	}
	if len(r.turns) > 0 {
		w.Oldest = r.turns[0].id
	}
	return w
}

// render merges consecutive messages of the same author into one turn and
// leaves other bots out.
func render(msgs []Message) rendered {
	var w rendered
	for _, m := range msgs {
		if m.OtherBot && !m.Self || (strings.TrimSpace(m.Content) == "" && len(m.Attachments) == 0) {
			continue
		}
		body := m.Content
		for _, a := range m.Attachments {
			if body != "" {
				body += "\n"
			}
			body += a
		}
		w.Messages++
		n := len(w.turns)
		if n > 0 && w.turns[n-1].Self == m.Self && (!m.Self && w.turns[n-1].author == m.AuthorID || m.Self) {
			if m.Self {
				// her own consecutive messages were separate bubbles: a blank
				// line keeps them in the form she wrote them
				w.turns[n-1].Text += "\n\n" + body
				w.Chars += len(body) + 3
				continue
			}
			w.turns[n-1].Text += "\n" + body
			w.Chars += len(body) + 1
			continue
		}
		next := Turn{Self: m.Self, Text: body}
		if !m.Self {
			next.Text = m.Author + " wrote:\n" + body
		}
		w.turns = append(w.turns, turn{Turn: next, author: m.AuthorID, id: m.ID})
		w.Chars += len(next.Text)
	}
	return w
}

// ReadInput is the parameter set of the channel tool. There is no channel
// parameter on purpose: she can only read the channel she is in. The system
// prompt names the id of the earliest message she can see, so she can name
// where her view ends.
type ReadInput struct {
	Before string `description:"the id of the earliest message you can see, given in the system prompt" json:"before"`
	Limit  int    `description:"how many earlier messages to read, at most 50"                          json:"limit,omitempty"`
}

// ToolState counts the lookups of one turn.
type ToolState struct {
	Calls int
	Chars int
}

// NewTool returns the typed fantasy tool that reads earlier messages of the
// current channel, in the same format as the window.
func NewTool(store Store, channelID snowflake.ID, state *ToolState, log *slog.Logger) fantasy.AgentTool {
	return fantasy.NewAgentTool(ToolName,
		"Read earlier messages of this Discord channel, older than the message id you pass as before. Use it when someone refers to something said earlier than the earliest message you can see; never for small talk.",
		func(ctx context.Context, in ReadInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			if state.Calls >= ToolMaxCalls {
				return fantasy.NewTextResponse("that is all you can look up this turn; answer from what you have"), nil
			}
			before, err := snowflake.Parse(in.Before)
			if err != nil {
				//nolint:nilerr // a bad id is told to the model, it is not a turn failure
				return fantasy.NewTextResponse("before must be the id of the oldest message you can see"), nil
			}
			limit := in.Limit
			if limit <= 0 {
				limit = ToolDefaultLimit
			}
			limit = min(limit, ToolMaxLimit)
			msgs, err := store.Before(ctx, channelID, before, limit)
			if err != nil {
				log.Warn("tool read failed", "channel_id", channelID.String(), "before", before.String(),
					"reason", err.Error(), "request_id", requestID(err))
				return fantasy.NewTextErrorResponse("could not read earlier messages"), err
			}
			state.Calls++
			log.Info("tool read", "channel_id", channelID.String(), "before", before.String(), "limit", limit, "count", len(msgs))
			r := render(msgs)
			var b strings.Builder
			for _, t := range r.turns {
				if state.Chars+len(t.Text)+1 > ToolMaxResultChars {
					break
				}
				state.Chars += len(t.Text) + 1
				b.WriteString(t.Text)
				b.WriteString("\n\n")
			}
			if b.Len() == 0 {
				return fantasy.NewTextResponse("nothing earlier than that"), nil
			}
			return fantasy.NewTextResponse(strings.TrimRight(b.String(), "\n")), nil
		})
}

// turn carries the fields render needs while merging, and rendered is its
// working result.
type turn struct {
	Turn
	author snowflake.ID
	id     snowflake.ID
}

type rendered struct {
	turns    []turn
	Messages int
	Chars    int
}

// requestID is Discord's id of a failed request, when the error carries the
// response: the header an operator quotes in a report or a search.
func requestID(err error) string {
	var rerr *rest.Error
	if !errors.As(err, &rerr) || rerr.Response == nil {
		return ""
	}
	if id := rerr.Response.Header.Get("X-Request-Id"); id != "" {
		return id
	}
	return rerr.Response.Header.Get("Cf-Ray")
}
