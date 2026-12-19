// Package agent runs one stateless turn: the system prompt plus exactly one
// user message, through a fantasy provider at an OpenAI-compatible endpoint.
package agent

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/disgoorg/snowflake/v2"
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

// HangulReminder is appended to the system prompt for the one regeneration.
const HangulReminder = "The previous answer contained Korean. Write in English only; \"oppa\" is the only Korean word you use."

// Engine is the turn engine.
type Engine struct {
	System    string
	Generator Generator
	Policy    Policy
	Log       *slog.Logger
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
	text, err := e.complete(ctx, msg)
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
	return Reply{Messages: messages, Outcome: OutcomeReply}
}

// complete calls the model and enforces the English rule: Hangul triggers
// exactly one regeneration with a reminder; if Hangul remains, the answer is
// sent anyway and logged.
func (e *Engine) complete(ctx context.Context, msg Request) (string, error) {
	text, err := e.Generator.Generate(ctx, e.System, msg.Input())
	if err != nil || !HasHangul(text) {
		return text, err
	}
	again, err := e.Generator.Generate(ctx, e.System+"\n\n"+HangulReminder, msg.Input())
	if err != nil {
		return "", err
	}
	if HasHangul(again) {
		e.log(msg, "hangul_persisted", "answer still contains Hangul after one regeneration; sending it anyway")
	}
	return again, nil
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
