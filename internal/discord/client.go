package discord

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/neroka-app/neroka/internal/config"
	"github.com/neroka-app/neroka/internal/window"
)

// RESTSender sends through disgo's REST client. Calls are serialised: the
// REST rate limiter of disgo v0.20 is not safe for concurrent requests
// (see docs/known-issues.md), and her traffic is a few requests per turn.
type RESTSender struct {
	Rest rest.Rest
	mu   sync.Mutex
}

// TriggerTyping implements Sender.
func (s *RESTSender) TriggerTyping(ctx context.Context, channelID snowflake.ID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Rest.SendTyping(channelID, rest.WithCtx(ctx))
}

// CreateMessage implements Sender.
func (s *RESTSender) CreateMessage(ctx context.Context, channelID snowflake.ID, message discord.MessageCreate) (*discord.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Rest.CreateMessage(channelID, message, rest.WithCtx(ctx))
}

// SendFile implements Sender: one file as multipart, with its caption.
func (s *RESTSender) SendFile(ctx context.Context, channelID snowflake.ID, name string, data []byte, caption string) (*discord.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	message := discord.MessageCreate{
		Content:         caption,
		AllowedMentions: &noMentions,
		Files:           []*discord.File{discord.NewFile(name, "", bytes.NewReader(data))},
	}
	return s.Rest.CreateMessage(channelID, message, rest.WithCtx(ctx))
}

// Say posts one plain line: no mentions.
func (s *RESTSender) Say(ctx context.Context, channelID snowflake.ID, text string) error {
	_, err := s.CreateMessage(ctx, channelID, discord.MessageCreate{Content: text, AllowedMentions: &noMentions})
	return err
}

// File posts one picture with its caption.
func (s *RESTSender) File(ctx context.Context, channelID snowflake.ID, name string, data []byte, caption string) error {
	_, err := s.SendFile(ctx, channelID, name, data, caption)
	return err
}

// Poster exposes the REST sender as what the image tools post with.
func (c *Client) Poster() Poster { return c.poster }

// Client is the running Discord connection.
type Client struct {
	bot    *bot.Client
	router *Router
	poster *RESTSender
	log    *slog.Logger
	notice *StartupNotice
}

// New builds the client and its router. It opens no connection.
// New builds the client and its router. Extra disgo options are appended
// (tests point the REST client and the gateway at fakes). It opens no
// connection and never touches presence, status, avatar or username: another
// runtime shares this bot token.
func New(ctx context.Context, cfg config.Config, responder Responder, log *slog.Logger, version, commit, buildDate, personaSource string, opts ...bot.ConfigOpt) (*Client, error) {
	router := &Router{
		Guilds:    cfg.Guilds,
		Channels:  cfg.Channels,
		Responder: responder,
		Log:       log,
	}
	base := []bot.ConfigOpt{
		bot.WithLogger(log),
		bot.WithRestConfigOpts(rest.WithDefaultAllowedMentions(noMentions)),
		bot.WithEventListenerFunc(router.OnMessageCreate),
		bot.WithEventListenerFunc(router.OnReady),
		bot.WithGatewayConfigOpts(
			gateway.WithIntents(gateway.IntentGuildMessages, gateway.IntentMessageContent),
		),
	}
	client, err := disgo.New(cfg.DiscordToken, append(base, opts...)...)
	if err != nil {
		return nil, err
	}
	sender := &RESTSender{Rest: client.Rest}
	// her own user id must be known before the first message is handled: the
	// token only yields it once the gateway is ready, so one REST call
	// resolves it here and the READY event confirms it
	if app, appErr := client.Rest.GetCurrentApplication(rest.WithCtx(ctx)); appErr == nil {
		router.SetBotID(app.ID)
	}
	if router.SelfID() == 0 {
		client.Close(context.WithoutCancel(ctx))
		return nil, errors.New("could not determine the bot's own user id (GET /applications/@me); the Discord token may be invalid")
	}
	router.Sender = sender
	return &Client{bot: client, router: router, poster: sender, log: log, notice: &StartupNotice{
		Sender:        sender,
		Channels:      cfg.Channels,
		OpsChannel:    cfg.OpsChannel,
		Version:       version,
		Commit:        commit,
		Built:         buildDate,
		PersonaSource: personaSource,
		Log:           log,
	}}, nil
}

// SetResponder replaces what the router answers with; the store needs the
// client, so the engine is wired after construction.
func (c *Client) SetResponder(r Responder) { c.router.Responder = r }

// NewChannelStore reads channel history for the conversation window and the
// channel tool: this is the only read path, and it reads one channel per
// call, the one the message came from.
func NewChannelStore(c *Client) window.Store {
	return &channelStore{rest: c.bot.Rest, router: c.router}
}

type channelStore struct {
	rest   rest.Rest
	router *Router
}

// Latest implements window.Store.
func (s *channelStore) Latest(ctx context.Context, channelID snowflake.ID, limit int) ([]window.Message, error) {
	return s.read(ctx, channelID, 0, limit)
}

// Before implements window.Store.
func (s *channelStore) Before(ctx context.Context, channelID, beforeID snowflake.ID, limit int) ([]window.Message, error) {
	return s.read(ctx, channelID, beforeID, limit)
}

// read converts disgo messages (newest first) into window messages (oldest
// first).
func (s *channelStore) read(ctx context.Context, channelID, beforeID snowflake.ID, limit int) ([]window.Message, error) {
	msgs, err := s.rest.GetMessages(channelID, 0, beforeID, 0, limit, rest.WithCtx(ctx))
	if err != nil {
		return nil, err
	}
	out := make([]window.Message, 0, len(msgs))
	for i := len(msgs) - 1; i >= 0; i-- {
		m := &msgs[i]
		wm := window.Message{
			ID: m.ID, AuthorID: m.Author.ID, Author: m.Author.EffectiveName(), Content: m.Content,
			Self:     m.Author.ID == s.router.SelfID(),
			OtherBot: window.IsOtherBot(m.Author.ID == s.router.SelfID(), m.Author.Bot, m.WebhookID != nil),
		}
		for _, a := range m.Attachments {
			switch {
			case wm.Self:
				// a picture she sent: the same one must not be sent twice
				wm.Attachments = append(wm.Attachments, "[picture]")
			case imageAttachment(a):
				wm.Attachments = append(wm.Attachments, "[image: "+a.ID.String()+"]")
			default:
				wm.Attachments = append(wm.Attachments, "[attachment: "+a.Filename+"]")
			}
		}
		out = append(out, wm)
	}
	return out, nil
}

// GatewayState reports the gateway status for the health endpoint.
func (c *Client) GatewayState() string {
	return c.bot.Gateway.Status().String()
}

// Run opens the gateway and blocks until ctx is done. disgo reconnects by
// itself with exponential backoff; the router and its allowlists are kept
// across reconnects.
func (c *Client) Run(ctx context.Context) error {
	if err := c.bot.OpenGateway(ctx); err != nil {
		return err
	}
	c.log.Info("gateway online", "bot_id", c.router.SelfID().String(), "guilds", len(c.router.Guilds), "channels", len(c.router.Channels))
	// Exactly once per process start, never again on a reconnect: disgo
	// reconnects inside OpenGateway's session and Run is not re-entered.
	c.notice.Post(ctx)
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	c.bot.Close(shutdown)
	return nil
}

// Router exposes the router for checks.
func (c *Client) Router() *Router { return c.router }

// StartupNotice posts the one-line "online" notice to the ops channel.
type StartupNotice struct {
	Sender        Sender
	Channels      map[snowflake.ID]struct{}
	OpsChannel    snowflake.ID
	Version       string
	Commit        string
	Built         string // build time as passed to -ldflags (RFC 3339)
	PersonaSource string
	Log           *slog.Logger
	posted        bool
}

// Notice format: neroka <version> (<short commit>) built <YYYY-MM-DD> online,
// <persona source> persona. shortCommit is the length of the commit hash,
// dayLength the length of the date.
const (
	shortCommit = 7
	dayLength   = 10
)

// Post sends the notice once. It does nothing when no ops channel is set or
// when the ops channel is one of the persona channels (including the
// no-allowlist case, where every served channel is a persona channel).
func (n *StartupNotice) Post(ctx context.Context) {
	if n.posted || n.OpsChannel == 0 {
		return
	}
	n.posted = true
	if _, persona := n.Channels[n.OpsChannel]; len(n.Channels) == 0 || persona {
		n.Log.Warn("ops channel is a persona channel; no start-up notice", "channel_id", n.OpsChannel.String())
		return
	}
	commit := n.Commit
	if len(commit) > shortCommit {
		commit = commit[:shortCommit]
	}
	_, err := n.Sender.CreateMessage(ctx, n.OpsChannel, discord.MessageCreate{
		Content:         fmt.Sprintf("neroka %s (%s) built %s online, %s persona", n.Version, commit, buildDay(n.Built), n.PersonaSource),
		AllowedMentions: &noMentions,
	})
	if err != nil {
		n.Log.Warn("start-up notice failed", "channel_id", n.OpsChannel.String(), "err", err.Error())
		return
	}
	n.Log.Info("start-up notice posted", "channel_id", n.OpsChannel.String())
}

// buildDay reduces a build time to YYYY-MM-DD; anything else is shown as is.
func buildDay(built string) string {
	if len(built) > dayLength {
		return built[:dayLength]
	}
	return built
}
