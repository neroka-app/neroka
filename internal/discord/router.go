// Package discord connects Neroka to Discord through disgo and owns the
// routing rules that decide which messages she answers.
package discord

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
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
	// SendFile posts one file with an optional one-line caption.
	SendFile(ctx context.Context, channelID snowflake.ID, name string, data []byte, caption string) (*discord.Message, error)
}

// Poster posts one line, or one picture with a caption: what the image
// tools use to put their results in the channel.
type Poster interface {
	Say(ctx context.Context, channelID snowflake.ID, text string) error
	File(ctx context.Context, channelID snowflake.ID, name string, data []byte, caption string) error
}

// Receiver keeps a picture she was sent, by attachment id. The image tools
// look them up by that id.
type Receiver interface {
	KeepInbound(id, filename string, data []byte) error
}

// maxInboundBytes is the largest attachment that is kept.
const maxInboundBytes = 10 << 20

// imageAttachment reports whether an attachment is a picture the describer
// can read.
func imageAttachment(a discord.Attachment) bool {
	if a.ContentType != nil && strings.HasPrefix(*a.ContentType, "image/") {
		return true
	}
	switch strings.ToLower(filepath.Ext(a.Filename)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif":
		return true
	}
	return false
}

// Responder runs a turn for an inbound message.
type Responder interface {
	Reply(ctx context.Context, msg agent.Request) agent.Reply
}

// Router applies the routing rules. It lives outside the gateway session, so
// a reconnect does not change what it answers.
type Router struct {
	// SlowReply and SlowPicture mark a turn line slow; zero means
	// DefaultSlowReply and DefaultSlowPicture.
	SlowReply, SlowPicture time.Duration
	Guilds                 map[snowflake.ID]struct{} // fail closed: only these guilds are served
	Channels               map[snowflake.ID]struct{} // optional narrowing inside the guilds
	Sender                 Sender
	Responder              Responder
	Log                    *slog.Logger
	// Inbox keeps the pictures she is sent; nil leaves them unread.
	Inbox Receiver
	// Fetch downloads attachments; nil uses the default client.
	Fetch *http.Client

	// TurnTimeout bounds one turn; zero means config.TurnTimeout.
	TurnTimeout time.Duration
	// QueueWait is how long a message waits for the turn before it in its
	// channel; zero means DefaultQueueWait. Past it she says she is still on
	// the last one, and the message is not answered now.
	QueueWait time.Duration

	self         atomic.Uint64
	mu           sync.Mutex
	seen         map[snowflake.ID]time.Time
	channelLocks map[snowflake.ID]chan struct{}
}

// DefaultQueueWait is how long a message waits for the turn before it in
// its channel: longer than an ordinary turn, far shorter than a picture.
const DefaultQueueWait = 45 * time.Second

// Time of the two steps around a turn: fetching what he sent, and posting
// one line.
const (
	receiveTimeout = 30 * time.Second
	sendTimeout    = 15 * time.Second
)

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

// turnLock is the token a turn of a channel takes: one turn at a time, so
// her answer to the previous message is part of the window of the next.
func (r *Router) turnLock(channelID snowflake.ID) chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.channelLocks == nil {
		r.channelLocks = make(map[snowflake.ID]chan struct{})
	}
	lock, ok := r.channelLocks[channelID]
	if !ok {
		lock = make(chan struct{}, 1)
		r.channelLocks[channelID] = lock
	}
	return lock
}

// queueWait is how long a message waits for the turn before it.
func (r *Router) queueWait() time.Duration {
	if r.QueueWait != 0 {
		return r.QueueWait
	}
	return DefaultQueueWait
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
	go r.Handle(context.Background(), &e.Message)
}

// Handle runs one turn synchronously for a message that Accepts approved.
func (r *Router) Handle(ctx context.Context, msg *discord.Message) {
	start := time.Now()
	req := Request(msg)
	fetch, cancelFetch := context.WithTimeout(ctx, receiveTimeout)
	r.receive(fetch, msg, &req)
	cancelFetch()
	// one turn at a time per channel: her answer to the previous message
	// is part of the window of the next, and bursts do not hit the provider
	// in parallel. A message that waits too long is told so now instead of
	// running later on a deadline that passed while it waited.
	lock := r.turnLock(msg.ChannelID)
	select {
	case lock <- struct{}{}:
	case <-time.After(r.queueWait()):
		const reason = "the turn before it in the channel was still running"
		created, err := r.send(ctx, msg.ChannelID, agent.NoticeBusy)
		if err != nil {
			r.log(req, start, "send_failed", err.Error(), agent.Stats{})
			return
		}
		r.log(req, start, agent.OutcomeBusy, reason, agent.Stats{}, slog.String("reply_message_id", created.ID.String()))
		return
	}
	defer func() { <-lock }()
	// the turn's time starts here, not while the message waited
	r.answer(newBudget(ctx, r.timeout()), req, start, msg.ChannelID) //nolint:contextcheck // the budget derives from ctx, with a deadline that can move
}

// answer runs the model with the turn's time and sends what it answered.
func (r *Router) answer(ctx *budget, req agent.Request, start time.Time, channelID snowflake.ID) {
	defer ctx.Stop()
	stopTyping := r.keepTyping(ctx, channelID)
	var reply agent.Reply
	if r.Responder != nil {
		reply = r.Responder.Reply(ctx, req)
	} else {
		reply = agent.Reply{Messages: []string{agent.NoticeFailed}, Outcome: agent.OutcomeFailed, Reason: "no responder"}
	}
	stopTyping()
	outcome := reply.Outcome
	if len(reply.Messages) == 0 {
		// a tool's result was posted by the harness; the turn is complete
		r.log(req, start, outcome, reply.Reason, reply.Stats)
	}
	for _, content := range reply.Messages {
		created, err := r.send(ctx, channelID, content)
		if err != nil {
			outcome = "send_failed"
			r.log(req, start, outcome, err.Error(), reply.Stats)
			continue
		}
		r.log(req, start, outcome, reply.Reason, reply.Stats, slog.String("reply_message_id", created.ID.String()))
	}
}

// receive downloads the pictures of a message into the inbox, so the model
// refers to them by id and never by a URL. A picture that cannot be kept
// stays an attachment the model cannot see.
func (r *Router) receive(ctx context.Context, msg *discord.Message, req *agent.Request) {
	if r.Inbox == nil {
		return
	}
	client := r.Fetch
	if client == nil {
		client = http.DefaultClient
	}
	for i, a := range msg.Attachments {
		if !imageAttachment(a) {
			continue
		}
		data, err := download(ctx, client, a.URL)
		if err == nil {
			err = r.Inbox.KeepInbound(a.ID.String(), a.Filename, data)
		}
		if err != nil {
			r.Log.Warn("inbound picture not kept", "channel_id", msg.ChannelID.String(), "message_id", msg.ID.String(), "err", err.Error())
			continue
		}
		req.Attachments[i] = "[image: " + a.ID.String() + "]"
	}
}

// download reads an attachment of at most maxInboundBytes.
func download(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %s", res.Status)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxInboundBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxInboundBytes {
		return nil, errors.New("larger than 10 MB")
	}
	return data, nil
}

// send delivers one plain message: no thread, no formal reply, no mentions.
// One retry covers a dropped connection.
func (r *Router) send(ctx context.Context, channelID snowflake.ID, content string) (*discord.Message, error) {
	build := discord.MessageCreate{Content: content, AllowedMentions: &noMentions}
	created, err := r.Sender.CreateMessage(ctx, channelID, build)
	if err == nil || errors.Is(ctx.Err(), context.Canceled) {
		return created, err
	}
	// once more, on the channel's time and not on the turn's: a turn whose
	// time ran out still ends in its line
	retry, cancel := context.WithTimeout(context.WithoutCancel(ctx), sendTimeout)
	defer cancel()
	if sleep(retry, time.Second) != nil {
		return nil, err
	}
	return r.Sender.CreateMessage(retry, channelID, build)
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

// Slow-turn marks: a first reply slower than this is flagged, and a picture
// slower than that.
const (
	DefaultSlowReply   = 20 * time.Second
	DefaultSlowPicture = 12 * time.Minute
)

func (r *Router) log(req agent.Request, start time.Time, outcome, reason string, stats agent.Stats, extra ...any) {
	slowReply, slowPicture := r.SlowReply, r.SlowPicture
	if slowReply == 0 {
		slowReply = DefaultSlowReply
	}
	if slowPicture == 0 {
		slowPicture = DefaultSlowPicture
	}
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
	// a slow turn is marked on its line: a first reply that took longer than
	// slowReply, a picture longer than slowPicture (a picture is allowed to
	// take minutes)
	limit := slowReply
	if outcome == agent.OutcomePicture {
		limit = slowPicture
	}
	attrs = append(attrs, slog.Bool("slow", time.Since(start) > limit))
	r.Log.Info("turn", append(attrs, extra...)...)
}

func (r *Router) timeout() time.Duration {
	if r.TurnTimeout != 0 {
		return r.TurnTimeout
	}
	return config.TurnTimeout
}

// SendFile posts a picture with an optional caption: no mentions. One retry
// covers a dropped connection.
func (r *Router) SendFile(ctx context.Context, channelID snowflake.ID, name string, data []byte, caption string) (*discord.Message, error) {
	created, err := r.Sender.SendFile(ctx, channelID, name, data, caption)
	if err == nil || errors.Is(ctx.Err(), context.Canceled) {
		return created, err
	}
	if sleepErr := sleep(ctx, time.Second); sleepErr != nil {
		return nil, sleepErr
	}
	return r.Sender.SendFile(ctx, channelID, name, data, caption)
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
