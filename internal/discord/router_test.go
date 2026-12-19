package discord_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	dc "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/snowflake/v2"

	"github.com/neroka-app/neroka/internal/agent"
	"github.com/neroka-app/neroka/internal/discord"
)

// Snowflake ids of the fake guilds. Nothing here is real.
var (
	guildID      = snowflake.ID(222)
	otherGuildID = snowflake.ID(333)
	channelID    = snowflake.ID(111)
	otherChanID  = snowflake.ID(112)
	botID        = snowflake.ID(3333)
	userID       = snowflake.ID(444)
	hookID       = snowflake.ID(555)
)

type sentMessage struct {
	Typing   bool
	Channel  snowflake.ID
	Content  string
	Mentions *dc.AllowedMentions
	Ref      *dc.MessageReference
	Embeds   int
}

// fakeSender records what the router sends and can fail a number of times.
type fakeSender struct {
	mu      sync.Mutex
	sent    []sentMessage
	failN   int
	failErr error
}

func (f *fakeSender) SendFile(_ context.Context, channelID snowflake.ID, name string, _ []byte, caption string) (*dc.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, sentMessage{Channel: channelID, Content: "[file " + name + "] " + caption})
	return &dc.Message{ID: snowflake.ID(len(f.sent))}, nil
}

func (f *fakeSender) TriggerTyping(_ context.Context, channelID snowflake.ID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, sentMessage{Typing: true, Channel: channelID})
	return nil
}

func (f *fakeSender) CreateMessage(_ context.Context, channelID snowflake.ID, m dc.MessageCreate) (*dc.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failN > 0 {
		f.failN--
		return nil, f.failErr
	}
	f.sent = append(f.sent, sentMessage{Channel: channelID, Content: m.Content, Mentions: m.AllowedMentions, Ref: m.MessageReference, Embeds: len(m.Embeds)})
	return &dc.Message{ID: snowflake.ID(9000 + len(f.sent))}, nil
}

func (f *fakeSender) messages() []sentMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []sentMessage
	for _, s := range f.sent {
		if !s.Typing {
			out = append(out, s)
		}
	}
	return out
}

func (f *fakeSender) typings() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, s := range f.sent {
		if s.Typing {
			n++
		}
	}
	return n
}

// fakeResponder answers with canned text and reports when it was called.
type fakeResponder struct {
	onCall func()
	calls  chan agent.Request
	text   string
}

func (r *fakeResponder) Reply(_ context.Context, msg agent.Request) agent.Reply {
	if r.onCall != nil {
		r.onCall()
	}
	r.calls <- msg
	return agent.Reply{Messages: agent.Format(r.text), Outcome: agent.OutcomeReply}
}

func newRouter(t *testing.T, sender *fakeSender, channels map[snowflake.ID]struct{}, text string) (*discord.Router, *fakeResponder) {
	t.Helper()
	sender.failErr = errors.New("connection reset")
	responder := &fakeResponder{calls: make(chan agent.Request, 16), text: text}
	log := slog.New(slog.DiscardHandler)
	r := &discord.Router{
		Guilds:    map[snowflake.ID]struct{}{guildID: {}},
		Channels:  channels,
		Sender:    sender,
		Responder: responder,
		Log:       log,
	}
	r.SetBotID(botID)
	return r, responder
}

func message(id snowflake.ID, author snowflake.ID, opts ...func(*dc.Message)) *dc.Message {
	m := &dc.Message{
		ID:        id,
		ChannelID: channelID,
		GuildID:   &guildID,
		Content:   "hey",
		Author:    dc.User{ID: author, Username: "friend"},
	}
	for _, o := range opts {
		o(m)
	}
	return m
}

func webhook(m *dc.Message) { m.WebhookID = &hookID }

func fromBot(m *dc.Message) { m.Author.Bot = true }

func inGuild(g snowflake.ID) func(*dc.Message) {
	return func(m *dc.Message) { m.GuildID = &g }
}

func dm(m *dc.Message) { m.GuildID = nil }

func inChannel(c snowflake.ID) func(*dc.Message) {
	return func(m *dc.Message) { m.ChannelID = c }
}

func withAttachment(m *dc.Message) {
	m.Attachments = []dc.Attachment{{Filename: "voice-note.ogg"}}
}

// ignored feeds msg through the event handler and asserts that nothing
// happens: no typing indicator, no model call, no reply.
func ignored(t *testing.T, r *discord.Router, responder *fakeResponder, sender *fakeSender, msg *dc.Message) {
	t.Helper()
	r.OnMessageCreate(&events.MessageCreate{GenericMessage: &events.GenericMessage{
		MessageID: msg.ID, ChannelID: msg.ChannelID, GuildID: msg.GuildID, Message: *msg,
	}})
	time.Sleep(50 * time.Millisecond)
	select {
	case got := <-responder.calls:
		t.Fatalf("the model was asked to answer a message it must ignore: %+v", got)
	default:
	}
	if n := sender.typings(); n != 0 {
		t.Errorf("%d typing indicators were triggered for an ignored message", n)
	}
	if msgs := sender.messages(); len(msgs) != 0 {
		t.Errorf("replied to an ignored message: %+v", msgs)
	}
}

// The routing rules: nine months of logs say she answers humans and the
// owner's webhooks, in her own guilds and channels, and nothing else.
func TestRouterRoutingRules(t *testing.T) {
	for _, tc := range []struct {
		name   string
		msg    *dc.Message
		answer bool
	}{
		{"human", message(1, userID), true},
		{"human with attachment", message(1, userID, withAttachment), true},
		{"webhook (author flagged as bot)", message(1, userID, webhook, fromBot), true},
		{"webhook author", message(1, userID, webhook), true},
		{"own message", message(1, botID), false},
		{"own message through a webhook", message(1, botID, webhook), false},
		{"other bot account", message(1, snowflake.ID(777), fromBot), false},
		{"other guild", message(1, userID, inGuild(otherGuildID)), false},
		{"direct message", message(1, userID, dm), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sender := &fakeSender{}
			r, responder := newRouter(t, sender, nil, "hi")
			if tc.answer {
				go r.Handle(context.Background(), tc.msg)
				select {
				case got := <-responder.calls:
					if got.Text != "hey" || got.AuthorID != userID || got.ChannelID != channelID || got.MessageID != 1 {
						t.Errorf("request: %+v", got)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("no turn ran")
				}
				return
			}
			ignored(t, r, responder, sender, tc.msg)
		})
	}
}

func TestRouterChannelAllowlist(t *testing.T) {
	allow := map[snowflake.ID]struct{}{channelID: {}}
	sender := &fakeSender{}
	r, _ := newRouter(t, sender, allow, "hi")
	r.Handle(context.Background(), message(1, userID))
	if len(sender.messages()) != 1 {
		t.Fatalf("allowed channel: %+v", sender.messages())
	}

	// a second instance with a different allowlist, same token: it answers
	// only its own channel
	sender2 := &fakeSender{}
	r2, responder2 := newRouter(t, sender2, map[snowflake.ID]struct{}{otherChanID: {}}, "hi")
	ignored(t, r2, responder2, sender2, message(1, userID))

	// and it answers the other channel while the first instance does not
	r2.Handle(context.Background(), message(2, userID, inChannel(otherChanID)))
	if msgs := sender2.messages(); len(msgs) != 1 || msgs[0].Channel != otherChanID {
		t.Errorf("second instance: %+v", msgs)
	}
	sender3 := &fakeSender{}
	r3, responder3 := newRouter(t, sender3, allow, "hi")
	ignored(t, r3, responder3, sender3, message(3, userID, inChannel(otherChanID)))
}

func TestRouterIgnoresRepeatedMessage(t *testing.T) {
	sender := &fakeSender{}
	r, _ := newRouter(t, sender, nil, "hi")
	// the same message delivered three times (a gateway resume replaying
	// events) must produce one reply
	for range 3 {
		r.OnMessageCreate(&events.MessageCreate{GenericMessage: &events.GenericMessage{
			MessageID: 7, ChannelID: channelID, GuildID: &guildID, Message: *message(7, userID),
		}})
	}
	deadline := time.After(2 * time.Second)
	for len(sender.messages()) == 0 {
		select {
		case <-deadline:
			t.Fatal("no reply")
		case <-time.After(10 * time.Millisecond):
		}
	}
	time.Sleep(100 * time.Millisecond)
	if msgs := sender.messages(); len(msgs) != 1 {
		t.Errorf("got %d replies for one message, want 1", len(msgs))
	}
}

func TestRouterTypingBeforeModelAndPlainMessages(t *testing.T) {
	sender := &fakeSender{}
	r, responder := newRouter(t, sender, nil, "one\n\ntwo **bold**")
	seenTyping := make(chan int, 1)
	responder.onCall = func() {
		select {
		case seenTyping <- sender.typings():
		default:
		}
	}
	r.Handle(context.Background(), message(1, userID, withAttachment))
	if n := <-seenTyping; n < 1 {
		t.Errorf("typing indicators before the model call: %d", n)
	}
	msgs := sender.messages()
	if len(msgs) != 2 || msgs[0].Content != "one" || msgs[1].Content != "two bold" {
		t.Fatalf("messages: %+v", msgs)
	}
	for i, m := range msgs {
		if m.Channel != channelID {
			t.Errorf("message %d in channel %d", i, m.Channel)
		}
		if m.Mentions == nil || len(m.Mentions.Parse) != 0 || len(m.Mentions.Users) != 0 || len(m.Mentions.Roles) != 0 || m.Mentions.RepliedUser {
			t.Errorf("message %d: mentions not disabled: %+v", i, m.Mentions)
		}
		if m.Ref != nil {
			t.Errorf("message %d is a formal reply", i)
		}
		if m.Embeds != 0 {
			t.Errorf("message %d carries embeds", i)
		}
		if n := len([]rune(m.Content)); n == 0 || n > agent.MaxMessageChars {
			t.Errorf("message %d has %d runes", i, n)
		}
	}
}

func TestRouterRetriesASendOnce(t *testing.T) {
	sender := &fakeSender{failN: 1}
	r, _ := newRouter(t, sender, nil, "hi")
	start := time.Now()
	r.Handle(context.Background(), message(1, userID))
	if msgs := sender.messages(); len(msgs) != 1 {
		t.Fatalf("the reply was lost after one failed send: %+v", msgs)
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("retry took %v", time.Since(start))
	}

	sender2 := &fakeSender{failN: 10}
	r2, _ := newRouter(t, sender2, nil, "hi")
	r2.Handle(context.Background(), message(1, userID))
	if msgs := sender2.messages(); len(msgs) != 0 {
		t.Errorf("unexpected delivery: %+v", msgs)
	}
}

func TestRouterLogsOneStructuredLinePerTurn(t *testing.T) {
	var buf bytes.Buffer
	sender := &fakeSender{}
	r, responder := newRouter(t, sender, nil, "one\n\ntwo")
	responder.text = "one\n\ntwo"
	r.Log = slog.New(slog.NewJSONHandler(&buf, nil))
	r.Handle(context.Background(), message(42, userID, withAttachment))
	lines := make([]map[string]any, 0, 4)
	for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		var l map[string]any
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatalf("log line is not JSON: %q", line)
		}
		lines = append(lines, l)
	}
	if len(lines) != 2 {
		t.Fatalf("want one line per sent message, got %d: %s", len(lines), buf.String())
	}
	for _, l := range lines {
		if l["msg"] != "turn" || l["channel_id"] != channelID.String() || l["message_id"] != "42" || l["outcome"] != agent.OutcomeReply {
			t.Errorf("log line: %v", l)
		}
		if l["author"] == nil || l["latency"] == nil {
			t.Errorf("log line lacks author or latency: %v", l)
		}
		for _, key := range []string{"window_messages", "window_chars", "tool_calls", "cached_prompt_tokens"} {
			if _, ok := l[key]; !ok {
				t.Errorf("log line lacks %s: %v", key, l)
			}
		}
	}
}

func TestRouterAttachmentsAreNamedNotOpened(t *testing.T) {
	sender := &fakeSender{}
	r, responder := newRouter(t, sender, nil, "hi")
	go r.Handle(context.Background(), message(1, userID, withAttachment))
	select {
	case got := <-responder.calls:
		if len(got.Attachments) != 1 || got.Attachments[0] != "[attachment: voice-note.ogg]" {
			t.Errorf("attachments: %q", got.Attachments)
		}
		if got.Input() != "friend wrote:\nhey\n[attachment: voice-note.ogg]" {
			t.Errorf("input: %q", got.Input())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no turn")
	}
}

// Through the real engine: a long model answer is split under Discord's limit
// and a broken provider still produces exactly one plain line.
func TestRouterEndToEndOutboundRules(t *testing.T) {
	for _, tc := range []struct {
		name   string
		gen    agent.Generator
		policy agent.Policy
		want   []string
	}{
		{"long answer", genFunc(strings.Repeat("word ", 900)), nil, []string{"", "", ""}},
		{"provider failure", genFuncErr{errors.New("status 503")}, nil, []string{agent.NoticeFailed}},
		{"provider filter", genFuncErr{agent.ErrBlocked}, nil, []string{agent.NoticeBlocked}},
		{"policy denial", genFunc("never seen"), denyAll{}, []string{agent.RefusalPolicy}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sender := &fakeSender{}
			r, _ := newRouter(t, sender, nil, "")
			r.Responder = &agent.Engine{System: "seed", Generator: tc.gen, Policy: tc.policy}
			r.Handle(context.Background(), message(1, userID))
			msgs := sender.messages()
			if len(msgs) != len(tc.want) {
				t.Fatalf("got %d messages, want %d: %+v", len(msgs), len(tc.want), msgs)
			}
			for i, m := range msgs {
				if len([]rune(m.Content)) > agent.MaxMessageChars || m.Content == "" {
					t.Errorf("message %d: %d runes", i, len([]rune(m.Content)))
				}
				if tc.want[i] != "" && m.Content != tc.want[i] {
					t.Errorf("message %d: %q, want %q", i, m.Content, tc.want[i])
				}
			}
		})
	}
}

type genFunc string

func (g genFunc) Generate(context.Context, string, string) (string, error) { return string(g), nil }

type genFuncErr struct{ err error }

func (g genFuncErr) Generate(context.Context, string, string) (string, error) { return "", g.err }

type denyAll struct{}

func (denyAll) Check(agent.Request) agent.Decision { return agent.Decision{Reason: "denied"} }

// Two instances share one bot token. A channel is served by exactly one
// instance, so the integration suite never sees a duplicate even though
// production sees the same messages.
func TestRouterSharedTokenDisjointChannelAllowlists(t *testing.T) {
	prod := map[snowflake.ID]struct{}{snowflake.ID(10): {}}
	ci := map[snowflake.ID]struct{}{snowflake.ID(20): {}}
	senderA, senderB := &fakeSender{}, &fakeSender{}
	routerA, _ := newRouter(t, senderA, prod, "hi")
	routerB, _ := newRouter(t, senderB, ci, "hi")
	// both instances receive every message of the guild
	for i, channel := range []snowflake.ID{10, 20, snowflake.ID(30)} {
		msg := message(snowflake.ID(100+i), userID, inChannel(channel))
		routerA.OnMessageCreate(&events.MessageCreate{GenericMessage: &events.GenericMessage{MessageID: msg.ID, ChannelID: channel, GuildID: &guildID, Message: *msg}})
		routerB.OnMessageCreate(&events.MessageCreate{GenericMessage: &events.GenericMessage{MessageID: msg.ID, ChannelID: channel, GuildID: &guildID, Message: *msg}})
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(senderA.messages()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if msgs := senderA.messages(); len(msgs) != 1 || msgs[0].Channel != 10 {
		t.Errorf("instance A answered outside its allowlist: %+v", msgs)
	}
	if msgs := senderB.messages(); len(msgs) != 1 || msgs[0].Channel != 20 {
		t.Errorf("instance B answered outside its allowlist: %+v", msgs)
	}
}

// Before READY only the token tells her id, and on READY the gateway
// confirms it: her earlier messages must then count as hers.
func TestRouterLearnsOwnIDOnReady(t *testing.T) {
	sender := &fakeSender{}
	r, _ := newRouter(t, sender, nil, "hi")
	r.SetBotID(0)
	if !r.Accepts(message(1, botID)) {
		t.Fatal("precondition: without her id her own message is not recognised")
	}
	ready := gateway.EventReady{User: dc.OAuth2User{ID: botID}}
	r.OnReady(&events.Ready{EventReady: ready})
	if r.Accepts(message(2, botID)) {
		t.Error("her own message is still answered after READY")
	}
	if !r.Accepts(message(3, userID)) || r.SelfID() != botID {
		t.Errorf("self id %d", r.SelfID())
	}
}

// A turn that ran out of time still ends in a visible message: the send
// gets its own deadline, independent of the turn's.
func TestRouterSendsAfterTheTurnDeadline(t *testing.T) {
	sender := &fakeSender{}
	r, _ := newRouter(t, sender, nil, "hi")
	ctx, cancel := context.WithCancel(context.Background())
	r.Responder = responderThatCancels{cancel}
	r.Handle(ctx, message(1, userID))
	if msgs := sender.messages(); len(msgs) != 1 || msgs[0].Content != "ok" {
		t.Errorf("the reply was not sent after the turn's context ended: %+v", msgs)
	}
}

type responderThatCancels struct{ cancel context.CancelFunc }

func (r responderThatCancels) Reply(context.Context, agent.Request) agent.Reply {
	r.cancel()
	return agent.Reply{Messages: []string{"ok"}, Outcome: agent.OutcomeFailed}
}

// slowResponder answers after a delay with a given outcome.
type slowResponder struct {
	delay    time.Duration
	outcome  string
	messages []string
}

func (s *slowResponder) Reply(ctx context.Context, _ agent.Request) agent.Reply {
	select {
	case <-time.After(s.delay):
	case <-ctx.Done():
	}
	return agent.Reply{Messages: s.messages, Outcome: s.outcome}
}

// A slow turn is marked: a reply slower than the reply limit, a picture
// slower than the picture limit, and nothing else.
func TestTurnLineMarksSlowTurns(t *testing.T) {
	for _, tc := range []struct {
		name    string
		delay   time.Duration
		outcome string
		slow    bool
		picture bool
	}{
		{"fast reply", 5 * time.Millisecond, agent.OutcomeReply, false, false},
		{"slow reply", 40 * time.Millisecond, agent.OutcomeReply, true, false},
		{"picture within its limit", 40 * time.Millisecond, agent.OutcomePicture, false, true},
		{"slow picture", 90 * time.Millisecond, agent.OutcomePicture, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			sender := &fakeSender{}
			r, _ := newRouter(t, sender, nil, "")
			r.Log = slog.New(slog.NewJSONHandler(&buf, nil))
			r.SlowReply, r.SlowPicture = 20*time.Millisecond, 60*time.Millisecond
			r.Responder = &slowResponder{delay: tc.delay, outcome: tc.outcome, messages: []string{"line"}}
			r.Handle(context.Background(), message(1, userID))
			var line map[string]any
			for l := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
				var entry map[string]any
				if err := json.Unmarshal([]byte(l), &entry); err != nil {
					t.Fatalf("log line: %q", l)
				}
				if entry["msg"] == "turn" {
					line = entry
				}
			}
			if line == nil {
				t.Fatal("no turn line")
			}
			if line["slow"] != tc.slow || line["outcome"] != tc.outcome {
				t.Errorf("slow %v (want %v), outcome %v: %v", line["slow"], tc.slow, line["outcome"], line)
			}
		})
	}
}
