// Package agent runs one stateless turn: the system prompt plus exactly one
// user message, through a fantasy provider at an OpenAI-compatible endpoint.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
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

// Reply is the outcome of a turn. Messages is empty only when the harness
// posted a tool's result itself (OutcomeTool).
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
	OutcomeTool    = "tool" // a tool's result was posted by the harness
	OutcomeOff     = "off"  // a picture was asked for and pictures are off

	// OutcomePicture and its kind name what a turn that ran an image tool
	// delivered, by what reached the channel.
	OutcomePicture     = "picture"     // a picture
	OutcomeDescription = "description" // what a picture shows
	OutcomeRefusal     = "refusal"     // a line with the reason the tool refused
	OutcomeFailure     = "failure"     // a line with the reason the tool failed
	OutcomeBusy        = "busy"        // the turn before hers in the channel was still running
)

// Notice lines: one plain message each, in her voice. Silence is the worst
// failure, so every broken turn still ends in one of these.
const (
	NoticeBlocked = "my head just went blank, whatever i wanted to say got blocked on the way out. ask me again in a bit"
	NoticeFailed  = "something broke on my end and i lost my words. give me a minute and try me again"
	// NoticeBusy answers a message that waited for the turn before it in the
	// channel longer than a turn should make her wait.
	NoticeBusy    = "still on the last one, oppa. one at a time"
	RefusalPolicy = "no, not that. tell me something else"
	// NoticeImagesOff answers a request for a picture while the image tools
	// are off: no NanoGPT key.
	NoticeImagesOff = "pictures are off right now, oppa. my camera is unplugged, so i can't make one or look at any"
	// ImageWork is how long a turn may take once a tool acknowledged long
	// work: the deadline counts from the acknowledgement.
	ImageWork = 15 * time.Minute
	// ImageNote is appended to the system prompt when the image tools are on.
	ImageNote = "You can make and look at pictures with three tools. take_a_picture turns a short wish into one picture of you; it takes a minute or two and costs money. Never describe your face, hair or body in the wish: the booth knows your references. look_at_image sees a picture he sent (it appears in his message as [image: followed by an id]); pass that id and, if you like, a question. restyle_image recreates a picture with you in it: give the id of a picture he sent, or mine for the last picture you sent in this channel, and a note. In your own earlier turns, [picture] is a picture you already sent in this conversation: do not make the same one again, say so instead. Every call sends the short line you pass as say at once, in your own voice; the picture or the reason follows by itself, so write nothing else with the call. A wish for a picture of you (take a picture, show me yourself, a selfie, send a photo) is not small talk: call take_a_picture right away, before reading the channel, and say in the call the line that goes with the picture."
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

// pictureWords are what asks for a picture when no picture can be made.
var pictureWords = regexp.MustCompile(`(?i)\b(?:pics?|pictures?|photos?|images?|selfies?|draw|drawing|paint|sketch)\b`)

// WantsPicture reports whether a message asks for a picture, loosely: a
// false positive only costs one line saying pictures are off.
func WantsPicture(text string) bool { return pictureWords.MatchString(text) }

// pictureAsk is a clause that asks her for a picture of herself: an asking
// verb and a picture word, a picture of her, or a selfie. A question about
// pictures (did, have, why ...) or a negation in the clause takes it back.
var (
	pictureAsk  = regexp.MustCompile(`(?i)\b(?:take|snap|shoot|send|show|make|give|post|share)\s+(?:me\s+|us\s+|us all\s+)?(?:a\s+|another\s+|one\s+|the\s+|some\s+)?(?:new\s+)?(?:pictures?|pics?|photos?|shots?)\b|\b(?:pictures?|pics?|photos?|selfies?)\s+of\s+(?:you|yourself)\b|\bselfies?\b`)
	askQuestion = regexp.MustCompile(`(?i)^(?:did|do|does|have|has|had|was|were|are|is|why|when|what|who|how|where)\b`)
	askNegation = regexp.MustCompile(`(?i)\b(?:don'?t|do not|never|not|no more|stop|without|won'?t|will not)\b`)
	clauseSplit = regexp.MustCompile(`[^.!?\n]+`)
)

// AsksPicture reports whether a message asks her for a picture of herself.
// Such a wish, answered with talk alone, is ordered by the harness.
func AsksPicture(text string) bool {
	for _, clause := range clauseSplit.FindAllString(text, -1) {
		clause = strings.TrimSpace(clause)
		if pictureAsk.MatchString(clause) && !askQuestion.MatchString(clause) && !askNegation.MatchString(clause) {
			return true
		}
	}
	return false
}

var (
	askPrefix = regexp.MustCompile(`(?i)^\s*[a-z0-9_]{2,32}\s*[,:-]\s*`)                               // a leading mention of her
	askTail   = regexp.MustCompile(`(?i)^(?:\s*(?:of\s+(?:yourself|you|urself)|please|pls)\b[\s,]*)+`) // what is left of the asking
)

// fallbackInput is take_a_picture for a wish the model answered with talk
// alone: his words as the wish, her line as the acknowledgement.
func fallbackInput(ask, answer string) string {
	in, err := json.Marshal(struct {
		Wish string `json:"wish"`
		Say  string `json:"say"`
	}{wishOf(ask), herSay(answer)})
	if err != nil {
		// unreachable for two strings
		return `{"wish":"a picture of you","say":""}`
	}
	return string(in)
}

// wishOf is what he asked for, without the asking: "take a picture of
// yourself on a rooftop" is "on a rooftop".
func wishOf(text string) string {
	for _, clause := range clauseSplit.FindAllString(text, -1) {
		clause = strings.TrimSpace(askPrefix.ReplaceAllString(strings.TrimSpace(clause), ""))
		span := pictureAsk.FindStringIndex(clause)
		if span == nil || askQuestion.MatchString(clause) || askNegation.MatchString(clause) {
			continue
		}
		wish := strings.Trim(strings.TrimSpace(askTail.ReplaceAllString(clause[span[1]:], "")), " ,;:!?")
		if wish == "" {
			return "surprise me: your pick of place and mood"
		}
		return wish
	}
	return text
}

// toolText marks a text that is a tool call rendered as text rather than
// something she would say: a name and its JSON object, one of our tool
// names, the keys of a call, a tag in angle brackets.
var toolText = regexp.MustCompile(`(?s)\b[A-Za-z_]\w*\s*[:(]?\s*\{\s*"|take_a_picture|look_at_image|restyle_image|"wish"\s*:|"say"\s*:|</?[A-Za-z_][\w-]*>`)

// LooksLikeToolCall reports whether a text is a tool call rendered as text.
// Such a text never reaches a channel.
func LooksLikeToolCall(text string) bool { return toolText.MatchString(text) }

// notHerLine marks an answer that is a malformed tool call or a made-up
// failure rather than a line of hers: a tool name, a bracket at its start, a
// field of the call, the camera.
var notHerLine = regexp.MustCompile(`(?i)take_a_picture|look_at_image|restyle_image|^\s*[<{]|\[say\b|\bwish\b|"say"|\bcamera\b`)

// herSay is the model's line for the acknowledgement of a picture the harness
// orders: her answer, when it is one short line that does not talk about a
// picture, the booth or the tool; then the tool's own line is sent instead.
func herSay(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	line = strings.TrimSpace(line)
	if len(line) > 200 || pictureWords.MatchString(line) || strings.Contains(strings.ToLower(line), "booth") || notHerLine.MatchString(line) {
		return ""
	}
	return line
}

// TurnState says what the tools of one turn did.
type TurnState struct {
	Posted bool // the harness posted a tool's result itself; the model's text is not sent
	// Outcome names what the tool delivered: OutcomePicture,
	// OutcomeDescription, OutcomeRefusal or OutcomeFailure. Empty leaves
	// OutcomeTool.
	Outcome string
}

// Toolkit adds typed tools to a turn: the image tools. The engine holds nil
// for it when they are off, and then a request for a picture gets one line.
type Toolkit interface {
	// Tools returns the tools of the turn and the state they report to.
	Tools(ctx context.Context, msg Request) (tools []fantasy.AgentTool, state *TurnState)
	// Call runs one tool by name with a JSON input: what the engine does
	// when the model wrote a tool call as text instead of a structured call.
	Call(ctx context.Context, msg Request, name, input string) (state *TurnState, res fantasy.ToolResponse, err error)
}

// textualCall is a tool call the model wrote as text: the tool's name, then
// a colon, a bracket, a tag or a line break, and a flat JSON object. Some
// OpenAI-compatible models do this in place of a structured call; the forms
// were all seen against the live model.
var textualCall = regexp.MustCompile(`(?s)(take_a_picture|look_at_image|restyle_image)\s*(?::|\(|>|<|\s)?\s*(\{[^{}]*\})`)

// toolNames are the image tools a call written as text can name.
var toolNames = []string{"take_a_picture", "look_at_image", "restyle_image"}

// TextCall is a tool call the model wrote as text: the tool's name and
// its JSON input.
type TextCall struct {
	Name  string
	Input string
}

// TextualCall reports a tool call the model wrote as text, anywhere in the
// answer: the tool's name and its JSON object, or a JSON object that names
// its tool. Any other answer reports false.
func TextualCall(text string) (TextCall, bool) {
	if m := textualCall.FindStringSubmatch(text); m != nil {
		return TextCall{Name: m[1], Input: m[2]}, true
	}
	// {"tool": "take_a_picture", "wish": ...}: the object is the input, without the name
	object := map[string]json.RawMessage{}
	if json.Unmarshal([]byte(strings.TrimSpace(text)), &object) != nil {
		return TextCall{}, false
	}
	for _, key := range []string{"tool", "name"} {
		var name string
		if json.Unmarshal(object[key], &name) != nil || !slices.Contains(toolNames, name) {
			continue
		}
		delete(object, key)
		if in, err := json.Marshal(object); err == nil {
			return TextCall{Name: name, Input: string(in)}, true
		}
	}
	return TextCall{}, false
}

// Budget moves the deadline of a turn when long work starts. The router
// puts one in the context; a tool acknowledges with Budget(ctx).Put.
type Budget interface {
	Put(work time.Duration)
}

type budgetKey struct{}

// WithBudget carries b in ctx.
func WithBudget(ctx context.Context, b Budget) context.Context {
	return context.WithValue(ctx, budgetKey{}, b)
}

// BudgetOf returns the budget of the turn, or nil.
func BudgetOf(ctx context.Context) Budget {
	b, ok := ctx.Value(budgetKey{}).(Budget)
	if !ok {
		return nil
	}
	return b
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
	Tools    []fantasy.AgentTool // the channel tool and, when on, the image tools
	State    *TurnState          // what the image tools report to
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
	// Toolkit adds the image tools; nil when they are off.
	Toolkit Toolkit
	// Put moves the deadline of the turn when a tool starts long work; nil
	// in tests that do not care.
	Put func(time.Duration)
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
	if e.Toolkit == nil && WantsPicture(msg.Text) {
		const reason = "image tools are off"
		e.log(msg, OutcomeOff, reason)
		return Reply{Messages: []string{NoticeImagesOff}, Outcome: OutcomeOff, Reason: reason}
	}
	done, err := e.complete(ctx, msg)
	if err != nil {
		outcome, notice := OutcomeFailed, NoticeFailed
		if errors.Is(err, ErrBlocked) {
			outcome, notice = OutcomeBlocked, NoticeBlocked
		}
		e.log(msg, outcome, err.Error())
		return Reply{Messages: []string{notice}, Outcome: outcome, Reason: err.Error()}
	}
	if done.posted {
		outcome := done.outcome
		if outcome == "" {
			outcome = OutcomeTool
		}
		e.log(msg, outcome, "")
		return Reply{Outcome: outcome, Stats: done.stats}
	}
	messages := Format(done.text)
	if kept := slices.DeleteFunc(messages, LooksLikeToolCall); len(kept) != len(messages) {
		// a bug: the model's tool call came out as text. It is never sent.
		messages = kept
		if e.Log != nil {
			e.Log.Error("tool call rendered as text was withheld", "channel_id", msg.ChannelID.String(), "message_id", msg.MessageID.String(), "text", done.text)
		}
	}
	if len(messages) == 0 {
		const reason = "provider returned an empty answer"
		e.log(msg, OutcomeBlocked, reason)
		return Reply{Messages: []string{NoticeBlocked}, Outcome: OutcomeBlocked, Reason: reason}
	}
	outcome := OutcomeReply
	if done.outcome != "" {
		outcome = done.outcome // a description the model wrote from what the tool saw
	}
	e.log(msg, outcome, "")
	return Reply{Messages: messages, Outcome: outcome, Reason: done.detail, Stats: done.stats}
}

// complete calls the model and enforces the English rule: Hangul triggers
// exactly one regeneration with a reminder; if Hangul remains, the answer is
// sent anyway and logged.
// done is the outcome of the model calls of a turn.
type done struct {
	text    string
	stats   Stats
	posted  bool   // a tool's result was posted by the harness
	outcome string // what the tool delivered; see TurnState.Outcome
	detail  string // set when a fixed line replaced a garbled answer
}

func (e *Engine) complete(ctx context.Context, msg Request) (done, error) {
	var out done
	c, err := e.completion(ctx, msg, &out.stats)
	if err != nil {
		// the window is lost, not the turn: the image tools stay offered
		e.log(msg, "window_failed", err.Error())
		c = e.base(ctx, msg)
	}
	spoken, err := e.answer(ctx, c, msg, &out.stats)
	if c.State != nil {
		out.posted, out.outcome = c.State.Posted, c.State.Outcome
	}
	out.text, out.detail = spoken.text, spoken.detail
	if err != nil || c.State == nil || out.posted {
		return out, err
	}
	// the model wrote the call as text: the harness runs it just the same
	call, ok := TextualCall(out.text)
	if !ok && AsksPicture(msg.Text) {
		// a wish for a picture, answered with talk alone: the harness orders
		// the picture itself, with his words as the wish and her line as the
		// acknowledgement
		e.log(msg, "picture_fallback", "a wish for a picture was answered with talk alone; the harness runs take_a_picture")
		call, ok = TextCall{Name: "take_a_picture", Input: fallbackInput(msg.Text, out.text)}, true
	}
	if !ok {
		return out, nil
	}
	state, res, err := e.Toolkit.Call(ctx, msg, call.Name, call.Input)
	if state != nil {
		out.posted = state.Posted
	}
	if err != nil {
		return out, err
	}
	out.text = res.Content // what is left for the model to say; nothing when the result was posted
	e.log(msg, "textual_tool_call", call.Name)
	return out, nil
}

// FallbackLines go out when both attempts at an answer were garbled: one
// fixed short line in her voice, chosen by the message so a burst does not
// repeat itself.
var FallbackLines = []string{
	"sorry oppa, the words came out wrong on my end. say it once more?",
	"hold on, my head just skipped. what did you say?",
	"that came out garbled, ignore it. tell me again?",
	"i tripped over my own words there. one more time?",
}

// FallbackLine picks the fallback line of a message.
func FallbackLine(messageID snowflake.ID) string {
	return FallbackLines[uint64(messageID)%uint64(len(FallbackLines))]
}

// said is the final text of the model calls of a turn. detail is non-empty
// when a fixed fallback line replaced a garbled answer; it names both
// attempts.
type said struct {
	text   string
	detail string
}

// answer is what the model said, after the English rule and the guard
// against garbled output.
func (e *Engine) answer(ctx context.Context, c Completion, msg Request, stats *Stats) (said, error) {
	answer, err := e.run(ctx, c, msg.Input(), stats)
	if err != nil {
		return said{}, err
	}
	if HasHangul(answer.Text) {
		c.System += "\n\n" + HangulReminder
		if answer, err = e.run(ctx, c, msg.Input(), stats); err != nil {
			return said{}, err
		}
		if HasHangul(answer.Text) {
			e.log(msg, "hangul_persisted", "answer still contains Hangul after one regeneration; sending it anyway")
		}
	}
	reason, broken := Broken(answer.Text)
	if !broken || LooksLikeToolCall(answer.Text) {
		// a tool call written as text is not prose: the harness runs it
		return said{text: answer.Text}, nil
	}
	// garbled: one regeneration; a second garbled answer never reaches the
	// channel, a fixed line goes out instead
	first := fmt.Sprintf("attempt 1: %s (%d characters)", reason, len([]rune(answer.Text)))
	e.log(msg, "broken_answer", "garbled answer, regenerating once; "+first)
	if answer, err = e.run(ctx, c, msg.Input(), stats); err != nil {
		return said{}, err
	}
	reason, broken = Broken(answer.Text)
	if !broken || LooksLikeToolCall(answer.Text) {
		return said{text: answer.Text}, nil
	}
	detail := "both attempts garbled, a fixed line was sent; " + first + fmt.Sprintf("; attempt 2: %s (%d characters)", reason, len([]rune(answer.Text)))
	e.log(msg, "broken_answer", detail)
	return said{text: FallbackLine(msg.MessageID), detail: detail}, nil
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
	c := e.base(ctx, msg)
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
	// the window is the channel up to the trigger, and her own messages
	// after it: in a burst her replies to the earlier messages are posted
	// after the later ones arrive, and without them the model sees those
	// messages unanswered and answers them all in one breath
	before := make([]window.Message, 0, len(latest))
	for _, m := range latest {
		if m.ID < msg.MessageID || m.Self {
			before = append(before, m)
		}
	}
	w := e.Builder.Build(msg.ChannelID, before)
	stats.WindowMessages, stats.WindowChars = w.Messages, w.Chars
	c.Messages = append(w.Prompt(), fantasy.NewUserMessage(msg.Input()))
	c.System += "\n\n" + ToolNote(w.Oldest)
	// the channel tool joins the image tools; it never replaces them
	c.Tools = append(c.Tools, window.NewTool(e.Store, msg.ChannelID, &window.ToolState{}, e.Log))
	return c, nil
}

// base is the turn without its window: the system prompt with the image
// note, the image tools, and the message.
func (e *Engine) base(ctx context.Context, msg Request) Completion {
	c := Completion{System: e.System, Messages: []fantasy.Message{fantasy.NewUserMessage(msg.Input())}}
	if e.Toolkit != nil {
		c.Tools, c.State = e.Toolkit.Tools(ctx, msg)
		c.System += "\n\n" + ImageNote
	}
	return c
}

// log writes the shadow of the turn line: at INFO when the turn was normal
// and the reason is empty, at WARN when there is a reason, so that a count
// of WARN lines means something.
func (e *Engine) log(msg Request, outcome, reason string) {
	if e.Log == nil {
		return
	}
	attrs := []any{
		"channel_id", msg.ChannelID.String(),
		"message_id", msg.MessageID.String(),
		"author", msg.Author,
		"outcome", outcome,
		"reason", reason,
	}
	if reason == "" {
		e.Log.Info("turn_detail", attrs...)
		return
	}
	e.Log.Warn("turn_detail", attrs...)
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
