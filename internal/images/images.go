// Package images puts the three image tools into the model's tool set and
// posts what they produce: one acknowledgement line when a call starts, then
// the checked picture, or one plain line with the reason. The harness posts;
// the model only says the line it wants her to hear first.
package images

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"charm.land/fantasy"
	"github.com/disgoorg/snowflake/v2"

	"github.com/neroka-app/neroka/internal/agent"
	"github.com/neroka-app/neroka/internal/assets"
	"github.com/neroka-app/neroka/internal/tools"
	"github.com/neroka-app/neroka/internal/tools/loupe"
	"github.com/neroka-app/neroka/internal/tools/mimic"
	"github.com/neroka-app/neroka/internal/tools/photobooth"
)

// Tool names as the model sees them.
const (
	TakeName    = "take_a_picture"
	LookName    = "look_at_image"
	RestyleName = "restyle_image"
)

// Limits of what she hears, and how long a wish is remembered.
const (
	maxLine   = 160
	maxReason = 400
	repeatFor = 30 * time.Minute
)

// Sentences that are not reasons.
const (
	repeatLine = "i just sent you that one, oppa, it's right up there"
	noPicture  = "no picture this time, oppa: "
	mine       = "mine"
)

// ackPicture and ackLook are sent at once when a call starts and the model
// gave no line of its own; captions go with a sent picture. One is picked at
// random.
var (
	ackPicture = []string{
		"one sec, oppa, getting my camera",
		"give me a minute, i'll be right back with it",
		"hold on, this takes a moment",
		"on it. a picture takes a minute or two",
		"wait right there, oppa",
	}
	ackLook = []string{
		"let me look at that for a second",
		"looking now, one moment",
		"hold on, let me take a proper look",
	}
	captions = []string{
		"here you go, oppa",
		"what do you think?",
		"took it just for you",
		"there. all mine",
	}
)

// Poster is how the harness talks to a channel.
type Poster interface {
	Say(ctx context.Context, channelID snowflake.ID, text string) error
	File(ctx context.Context, channelID snowflake.ID, name string, data []byte, caption string) error
}

// PictureInput is take_a_picture.
type PictureInput struct {
	Wish        string `description:"the picture you want, in a few words: a mood, a place, an outfit, a pose. never your face, hair or body" json:"wish"`
	Say         string `description:"one short line in your voice, sent at once while the picture is made"                                    json:"say"`
	AspectRatio string `description:"optional: 1:1, 16:9, 9:16, 3:2, 2:3, 4:3, 3:4"                                                           json:"aspect_ratio,omitempty"`
}

// LookInput is look_at_image.
type LookInput struct {
	Image    string `description:"the id of a picture he sent, as in [image: 123], or mine for the last picture you sent here" json:"image"`
	Question string `description:"what to answer about it; empty for a description"                                            json:"question,omitempty"`
	Say      string `description:"one short line in your voice, sent at once while you look"                                   json:"say"`
}

// RestyleInput is restyle_image.
type RestyleInput struct {
	Image string `description:"the id of a picture he sent, as in [image: 123], or mine for the last picture you sent here" json:"image"`
	Note  string `description:"a change to apply; empty keeps the shot as it is"                                            json:"note,omitempty"`
	Say   string `description:"one short line in your voice, sent at once while the picture is made"                        json:"say"`
}

// Toolkit is the image tools of the model, bound to the service's core.
type Toolkit struct {
	core   *tools.Core
	booth  *photobooth.Photobooth
	mimic  *mimic.Mimic
	looker *loupe.Loupe
	poster Poster
	log    *slog.Logger

	mu   sync.Mutex
	last map[snowflake.ID]entry  // the wish of the last picture per channel
	mine map[snowflake.ID]string // the last picture she sent per channel
}

// entry is a wish and when its picture was sent.
type entry struct {
	wish string
	at   time.Time
}

// sameShare is how much two wishes must have in common to be the same wish.
const sameShare = 0.75

// same reports whether two wishes ask for the same picture: three quarters
// of the shorter one's words are in the other, so a rephrased repeat counts.
func same(a, b string) bool {
	wa, wb := words(a), words(b)
	if len(wa) == 0 || len(wb) == 0 {
		return false
	}
	shared := 0
	for w := range wa {
		if _, in := wb[w]; in {
			shared++
		}
	}
	return float64(shared)/float64(min(len(wa), len(wb))) >= sameShare
}

// words are the lower-case words of a wish.
func words(text string) map[string]struct{} {
	out := map[string]struct{}{}
	for w := range strings.FieldsSeq(strings.ToLower(text)) {
		out[strings.Trim(w, ".,!?;:\"")] = struct{}{}
	}
	return out
}

// New builds the toolkit. The caller holds nil for it when no key is set.
func New(core *tools.Core, gate tools.Gater, tree *assets.Tree, poster Poster, log *slog.Logger) *Toolkit {
	return &Toolkit{
		core:   core,
		booth:  photobooth.New(core, gate, tree),
		mimic:  mimic.New(core, gate, tree),
		looker: loupe.New(core, tree.Loupe),
		poster: poster,
		log:    log,
		last:   map[snowflake.ID]entry{},
		mine:   map[snowflake.ID]string{},
	}
}

// Tools implements agent.Toolkit: three typed tools for the channel of the
// turn, reporting to one state.
func (t *Toolkit) Tools(_ context.Context, msg agent.Request) ([]fantasy.AgentTool, *agent.TurnState) {
	state := &agent.TurnState{}
	ch := msg.ChannelID
	return []fantasy.AgentTool{
		fantasy.NewAgentTool(TakeName,
			"Make one picture of yourself from a short wish. It takes a minute or two and costs money. Never describe your face, hair or body: the booth knows your references.",
			func(ctx context.Context, in PictureInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
				started := time.Now()
				t.ack(ctx, ch, in.Say, ackPicture)
				if t.repeat(ch, in.Wish) {
					t.post(ctx, ch, repeatLine, TakeName, "repeat", started)
					state.Outcome, state.Posted = agent.OutcomeRefusal, true
					return over(), nil
				}
				res := t.booth.Run(ctx, photobooth.Input{Wish: in.Wish, AspectRatio: in.AspectRatio})
				if res.OK {
					t.remember(ch, in.Wish, res.Path)
				}
				t.deliver(ctx, ch, TakeName, res.Result, res.Images, res.Path, res.CostUSD, started)
				state.Outcome, state.Posted = outcomeOf(TakeName, res.Result), true
				return over(), nil
			}),
		fantasy.NewAgentTool(LookName,
			"Look at a picture he sent you and answer a question about it, or describe it. Use the id his message shows, as in [image: 123], or mine for the last picture you sent here.",
			func(ctx context.Context, in LookInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
				started := time.Now()
				pic := t.path(ch, in.Image)
				if pic.missing != "" {
					// no acknowledgement for a picture that is not there
					return fantasy.NewTextResponse("that picture is not at hand: " + pic.missing), nil
				}
				t.ack(ctx, ch, in.Say, ackLook)
				d := t.looker.Describe(ctx, []string{pic.path}, in.Question)
				t.log.Info("image tool", "tool", LookName, "channel_id", ch.String(), "ok", d.OK, "reason_code", d.ReasonCode,
					"cost_usd", d.Usage.CostUSD, "request_id", d.RequestID, "latency_ms", time.Since(started).Milliseconds())
				if !d.OK {
					state.Outcome = outcomeOf(LookName, d.Result)
					return fantasy.NewTextErrorResponse("i could not look at it: " + d.Reason), nil
				}
				state.Outcome = agent.OutcomeDescription
				return fantasy.NewTextResponse(d.Text()), nil
			}),
		fantasy.NewAgentTool(RestyleName,
			"Recreate a picture with you as the person: pose, place and light of the source, your face from your references. Give the id of a picture he sent, or mine for the last picture you sent here, and a note.",
			func(ctx context.Context, in RestyleInput, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
				started := time.Now()
				pic := t.path(ch, in.Image)
				if pic.missing != "" {
					return fantasy.NewTextResponse("that picture is not at hand: " + pic.missing), nil
				}
				t.ack(ctx, ch, in.Say, ackPicture)
				res := t.mimic.Run(ctx, mimic.Input{Source: pic.path, Note: in.Note})
				if res.OK {
					t.rememberMine(ch, res.Path)
				}
				t.deliver(ctx, ch, RestyleName, res.Result, res.Images, res.Path, res.CostUSD, started)
				state.Outcome, state.Posted = outcomeOf(RestyleName, res.Result), true
				return over(), nil
			}),
	}, state
}

// Call implements agent.Toolkit: the tool by name, run with the given JSON
// input, as fantasy would have run a structured call.
func (t *Toolkit) Call(ctx context.Context, msg agent.Request, name, input string) (*agent.TurnState, fantasy.ToolResponse, error) {
	list, state := t.Tools(ctx, msg)
	for _, tool := range list {
		if tool.Info().Name == name {
			res, err := tool.Run(ctx, fantasy.ToolCall{ID: "text", Name: name, Input: input})
			return state, res, err
		}
	}
	return state, fantasy.NewTextErrorResponse("there is no tool named " + name), nil
}

// ack posts the acknowledgement at once, before any work: the model's own
// line if it gave one, else one of the fixed lines. It also moves the
// deadline of the turn: it counts from here.
func (t *Toolkit) ack(ctx context.Context, ch snowflake.ID, say string, lines []string) {
	if b := agent.BudgetOf(ctx); b != nil {
		b.Put(agent.ImageWork)
	}
	// her line when she gave one that is a line; else one of the fixed lines
	line := herLine(say)
	if line == "" || agent.LooksLikeToolCall(line) {
		line = lines[rand.IntN(len(lines))]
	}
	if err := t.poster.Say(ctx, ch, line); err != nil {
		t.log.Warn("acknowledgement not sent", "channel_id", ch.String(), "err", err.Error())
	}
}

// postTimeout bounds one posting to the channel; postAttempts is how often
// it is tried, a moment apart.
const (
	postTimeout  = 30 * time.Second
	postAttempts = 3
)

// deliver posts the result of a picture tool: the checked picture with a
// caption, or one plain line with the reason. The acknowledgement has gone
// out already; this never comes first, and it outlives the turn's deadline:
// after an acknowledgement the turn always ends with a line. attempts are
// the provider calls the picture took, for the log.
func (t *Toolkit) deliver(ctx context.Context, ch snowflake.ID, name string, res tools.Result, attempts []tools.Attempt, path string, cost float64, started time.Time) {
	ids := make([]string, 0, len(attempts))
	for _, a := range attempts {
		ids = append(ids, a.RequestID)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postTimeout)
	defer cancel()
	var err error
	if res.OK {
		var data []byte
		if data, err = os.ReadFile(path); err == nil {
			caption := captions[rand.IntN(len(captions))]
			err = retryPost(ctx, func() error { return t.poster.File(ctx, ch, filepath.Base(path), data, caption) })
		}
	} else {
		err = retryPost(ctx, func() error { return t.poster.Say(ctx, ch, reasonLine(res.Reason)) })
	}
	if err != nil {
		t.log.Warn("result not sent", "tool", name, "channel_id", ch.String(), "ok", res.OK, "err", err.Error())
	}
	t.logTool(name, ch, res, cost, ids, time.Since(started))
}

// post sends one line as the whole result of a call.
func (t *Toolkit) post(ctx context.Context, ch snowflake.ID, line, name, code string, started time.Time) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postTimeout)
	defer cancel()
	if err := retryPost(ctx, func() error { return t.poster.Say(ctx, ch, line) }); err != nil {
		t.log.Warn("result not sent", "tool", name, "channel_id", ch.String(), "err", err.Error())
	}
	t.logTool(name, ch, tools.Fail(code, line), 0, nil, time.Since(started))
}

// logTool writes the line of one image tool call: what it delivered, and
// for every failure the provider's reason and request id.
func (t *Toolkit) logTool(name string, ch snowflake.ID, res tools.Result, cost float64, ids []string, took time.Duration) {
	fields := []any{"tool", name, "channel_id", ch.String(), "ok", res.OK, "reason_code", res.ReasonCode, "cost_usd", cost,
		"request_ids", strings.Join(ids, " "), "latency_ms", took.Milliseconds()}
	if !res.OK {
		fields = append(fields, "reason", res.Reason, "provider_request_id", res.RequestID)
	}
	t.log.Info("image tool", fields...)
}

// retry runs a posting until it succeeds or postAttempts are over, a moment
// apart: the channel's rate limit answers a burst.
func retryPost(ctx context.Context, post func() error) error {
	var err error
	for range postAttempts {
		if err = post(); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(2 * time.Second):
		}
	}
	return err
}

// outcomeOf names how a tool's call ended: a picture, a description, a
// refusal with its reason, or a failure.
func outcomeOf(name string, res tools.Result) string {
	if res.OK {
		if name == LookName {
			return agent.OutcomeDescription
		}
		return agent.OutcomePicture
	}
	if res.ReasonCode == "repeat" || slices.Contains(tools.RefusalCodes, res.ReasonCode) {
		return agent.OutcomeRefusal
	}
	return agent.OutcomeFailure
}

// found is a resolved picture: its path, or why it is missing.
type found struct {
	path    string
	missing string
}

// path resolves the id of a picture, a kept attachment or mine.
func (t *Toolkit) path(ch snowflake.ID, id string) found {
	if id == mine {
		t.mu.Lock()
		defer t.mu.Unlock()
		if path := t.mine[ch]; path != "" {
			return found{path: path}
		}
		return found{missing: "you have not sent a picture here yet"}
	}
	path, err := t.core.Store.Inbound(id)
	if err != nil {
		return found{missing: err.Error()}
	}
	return found{path: path}
}

// repeat reports whether the same wish got its picture in this channel a
// moment ago, so she does not send the same one twice.
func (t *Toolkit) repeat(ch snowflake.ID, wish string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	last, ok := t.last[ch]
	return ok && time.Since(last.at) < repeatFor && same(last.wish, wish)
}

func (t *Toolkit) remember(ch snowflake.ID, wish, path string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.last[ch] = entry{wish: wish, at: time.Now()}
	t.mine[ch] = path
}

func (t *Toolkit) rememberMine(ch snowflake.ID, path string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.mine[ch] = path
}

// herLine makes a line of the model ready for the channel: lower case, no
// markdown, the first line only, at most maxLine characters. Empty stays
// empty.
func herLine(text string) string {
	first, _, _ := strings.Cut(strings.ToLower(agent.Strip(text)), "\n")
	first = strings.TrimSpace(first)
	if utf8.RuneCountInString(first) > maxLine {
		first = string([]rune(first)[:maxLine-1]) + "..."
	}
	return first
}

// reasonLine is one plain line with the reason of a failed picture.
func reasonLine(reason string) string {
	line := strings.Join(strings.Fields(strings.ToLower(agent.Strip(reason))), " ")
	if utf8.RuneCountInString(line) > maxReason {
		line = string([]rune(line)[:maxReason-3]) + "..."
	}
	return noPicture + line
}

// over ends the turn: the harness posted the result, the model says no more.
func over() fantasy.ToolResponse {
	return fantasy.ToolResponse{Type: "text", Content: "the result was posted to him; say nothing more", StopTurn: true}
}
