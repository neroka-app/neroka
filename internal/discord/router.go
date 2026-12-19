// Package discord connects Neroka to Discord through disgo and owns the
// routing rules that decide which messages she answers.
package discord

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"

	"github.com/neroka-app/neroka/internal/agent"
	"github.com/neroka-app/neroka/internal/config"
)

// noMentions is set on every message so nothing she says can ping anyone.
// disgo's default permits @everyone, roles and users.
var noMentions = discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}

// Discord drops a typing indicator after ten seconds.
const typingRefresh = 8 * time.Second

// Sender is the part of the Discord REST API the router uses. It is small so
// the routing rules can be tested against a recording fake.
type Sender interface {
	TriggerTyping(ctx context.Context, channelID snowflake.ID) error
	CreateMessage(ctx context.Context, channelID snowflake.ID, message discord.MessageCreate) (*discord.Message, error)
}

// Responder runs a turn for an inbound message.
type Responder interface {
	Reply(ctx context.Context, msg agent.Request) agent.Reply
}

// Router applies the routing rules. It lives outside the gateway session, so
// a reconnect does not change what it answers.
type Router struct {
	Guilds    map[snowflake.ID]struct{} // fail closed: only these guilds are served
	Channels  map[snowflake.ID]struct{} // optional narrowing inside the guilds
	Sender    Sender
	Responder Responder
	Log       *slog.Logger

	// TurnTimeout bounds one turn; zero means config.TurnTimeout.
	TurnTimeout time.Duration

	self         atomic.Uint64
	mu           sync.Mutex
	seen         map[snowflake.ID]time.Time
	channelLocks map[snowflake.ID]*sync.Mutex
}

// Accepts reports whether the router answers this message: from a human or a
// webhook, in an allowed guild and channel, not from the bot itself or
// another bot account, and not one it has already handled.
func (r *Router) Accepts(msg *discord.Message) bool {
	if msg.Author.ID == r.SelfID() {
		return false
	}
	if msg.Author.Bot && msg.WebhookID == nil {
		return false
	}
	if msg.GuildID == nil {
		return false
	}
	if _, ok := r.Guilds[*msg.GuildID]; !ok {
		return false
	}
	if len(r.Channels) > 0 {
		if _, ok := r.Channels[msg.ChannelID]; !ok {
			return false
		}
	}
	return !r.alreadySeen(msg.ID)
}

// lockChannel serialises the turns of a channel and returns the unlock.
func (r *Router) lockChannel(channelID snowflake.ID) func() {
	r.mu.Lock()
	if r.channelLocks == nil {
		r.channelLocks = make(map[snowflake.ID]*sync.Mutex)
	}
	lock, ok := r.channelLocks[channelID]
	if !ok {
		lock = &sync.Mutex{}
		r.channelLocks[channelID] = lock
	}
	r.mu.Unlock()
	lock.Lock()
	return lock.Unlock
}

func (r *Router) alreadySeen(id snowflake.ID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	for seenID, at := range r.seen {
		if now.Sub(at) > 10*time.Minute {
			delete(r.seen, seenID)
		}
	}
	if _, dup := r.seen[id]; dup {
		return true
	}
	if r.seen == nil {
		r.seen = make(map[snowflake.ID]time.Time)
	}
	r.seen[id] = now
	return false
}

// SetBotID records her own user id: before the gateway is ready only the
// token tells it, and on READY the gateway confirms it.
func (r *Router) SetBotID(id snowflake.ID) { r.self.Store(uint64(id)) }

// SelfID is her own user id (0 until it is known).
func (r *Router) SelfID() snowflake.ID { return snowflake.ID(r.self.Load()) }

// OnReady runs on the gateway READY event and fixes her own user id, so her
// earlier messages are recognised as hers in the conversation window.
func (r *Router) OnReady(e *events.Ready) { r.SetBotID(e.User.ID) }

// OnMessageCreate handles a gateway event. Each turn runs in its own
// goroutine so a slow model call never holds up the event loop.
func (r *Router) OnMessageCreate(e *events.MessageCreate) {
	if !r.Accepts(&e.Message) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), r.timeout())
		defer cancel()
		r.Handle(ctx, &e.Message)
	}()
}

// Handle runs one turn synchronously for a message that Accepts approved.
func (r *Router) Handle(ctx context.Context, msg *discord.Message) {
	start := time.Now()
	req := Request(msg)
	// one turn at a time per channel: her answer to the previous message
	// is part of the window of the next, and bursts do not hit the provider
	// in parallel
	unlock := r.lockChannel(msg.ChannelID)
	defer unlock()
	stopTyping := r.keepTyping(ctx, msg.ChannelID)
	var reply agent.Reply
	if r.Responder != nil {
		reply = r.Responder.Reply(ctx, req)
	} else {
		reply = agent.Reply{Messages: []string{agent.NoticeFailed}, Outcome: agent.OutcomeFailed, Reason: "no responder"}
	}
	stopTyping()
	outcome := reply.Outcome
	for _, content := range reply.Messages {
		created, err := r.send(ctx, msg.ChannelID, content)
		if err != nil {
			outcome = "send_failed"
			r.log(req, start, outcome, err.Error(), reply.Stats)
			continue
		}
		r.log(req, start, outcome, reply.Reason, reply.Stats, slog.String("reply_message_id", created.ID.String()))
	}
}

// send delivers one plain message: no thread, no formal reply, no mentions.
// One retry covers a dropped connection.
func (r *Router) send(ctx context.Context, channelID snowflake.ID, content string) (*discord.Message, error) {
	build := discord.MessageCreate{Content: content, AllowedMentions: &noMentions}
	created, err := r.Sender.CreateMessage(ctx, channelID, build)
	if err == nil || errors.Is(ctx.Err(), context.Canceled) {
		return created, err
	}
	if sleepErr := sleep(ctx, time.Second); sleepErr != nil {
		return nil, sleepErr
	}
	return r.Sender.CreateMessage(ctx, channelID, build)
}

// keepTyping triggers the typing indicator before the model call and
// refreshes it until the returned function is called.
func (r *Router) keepTyping(ctx context.Context, channelID snowflake.ID) func() {
	r.typeOnce(ctx, channelID)
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(typingRefresh)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.typeOnce(ctx, channelID)
			}
		}
	}()
	return func() { close(done) }
}

func (r *Router) typeOnce(ctx context.Context, channelID snowflake.ID) {
	if err := r.Sender.TriggerTyping(ctx, channelID); err != nil && !errors.Is(err, context.Canceled) {
		r.Log.Debug("typing indicator failed", slog.String("err", err.Error()))
	}
}

func (r *Router) log(req agent.Request, start time.Time, outcome, reason string, stats agent.Stats, extra ...any) {
	attrs := []any{
		slog.Int("window_messages", stats.WindowMessages),
		slog.Int("window_chars", stats.WindowChars),
		slog.Int("tool_calls", stats.ToolCalls),
		slog.Int("cached_prompt_tokens", stats.CachedTokens),
		slog.String("channel_id", req.ChannelID.String()),
		slog.String("message_id", req.MessageID.String()),
		slog.String("author", req.Author),
		slog.String("outcome", outcome),
		slog.Duration("latency", time.Since(start)),
	}
	if reason != "" {
		attrs = append(attrs, slog.String("reason", reason))
	}
	r.Log.Info("turn", append(attrs, extra...)...)
}

func (r *Router) timeout() time.Duration {
	if r.TurnTimeout != 0 {
		return r.TurnTimeout
	}
	return config.TurnTimeout
}

// Request converts a Discord message into the agent's request.
func Request(msg *discord.Message) agent.Request {
	req := agent.Request{
		ChannelID: msg.ChannelID,
		MessageID: msg.ID,
		AuthorID:  msg.Author.ID,
		Author:    msg.Author.EffectiveName(),
		Text:      msg.Content,
	}
	for _, a := range msg.Attachments {
		req.Attachments = append(req.Attachments, "[attachment: "+a.Filename+"]")
	}
	return req
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
