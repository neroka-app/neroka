// Package discord_test exercises the Discord layer against fakes: a recording REST
// sender and an imitation gateway that drops and resumes a session.
package discord_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/gorilla/websocket"

	"github.com/neroka-app/neroka/internal/agent"
	"github.com/neroka-app/neroka/internal/config"
	"github.com/neroka-app/neroka/internal/discord"
)

// fakeDiscord answers the REST routes the service uses and imitates the
// gateway at /ws. After the first READY it delivers one message and then
// drops the connection without a close handshake; on the next connection it
// delivers five messages and stays open.
type fakeDiscord struct {
	*httptest.Server

	mu         sync.Mutex
	restCalls  []string // "METHOD /path" per REST request
	replies    []string // content of every message created
	identifies []int64  // intents of every IDENTIFY
	ops        []int    // opcode of every frame the bot sent
	errors     []error  // write failures inside the gateway fake
	sessions   int
	ready      chan struct{}
	replied    chan struct{}
}

// recorded is a copy of everything the fake saw.
type recorded struct {
	rest       []string
	replies    []string
	identifies []int64
	ops        []int
	errors     []error
	sessions   int
}

func botToken() string {
	return base64.RawStdEncoding.EncodeToString([]byte(botID.String())) + ".dummy.dummy"
}

func (f *fakeDiscord) snapshot() recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	return recorded{
		rest:       append([]string(nil), f.restCalls...),
		replies:    append([]string(nil), f.replies...),
		identifies: append([]int64(nil), f.identifies...),
		ops:        append([]int(nil), f.ops...),
		errors:     append([]error(nil), f.errors...),
		sessions:   f.sessions,
	}
}

// webhookID is the webhook that posted a message, or null for a human.
func webhookID(posted bool) *string {
	if !posted {
		return nil
	}
	id := hookID.String()
	return &id
}

func messageEvent(id int, channel, guild, author snowflake.ID, bot, hook bool) map[string]any {
	return map[string]any{
		"id": strconv.Itoa(id), "channel_id": channel.String(), "guild_id": guild.String(),
		"webhook_id": webhookID(hook),
		"content":    "hey " + strconv.Itoa(id), "timestamp": "2026-12-19T00:00:00.000000+00:00", "type": 0,
		"author": map[string]any{"id": author.String(), "username": "friend", "discriminator": "0", "bot": bot},
	}
}

func writeJSON(w http.ResponseWriter, v any) error {
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(v)
}

func newFakeDiscord(t *testing.T) *fakeDiscord {
	t.Helper()
	f := &fakeDiscord{ready: make(chan struct{}, 4), replied: make(chan struct{}, 4)}
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws" {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				t.Errorf("fake discord: upgrade: %v", err)
				return
			}
			f.session(conn)
			return
		}
		body, readErr := io.ReadAll(r.Body)
		f.mu.Lock()
		f.restCalls = append(f.restCalls, r.Method+" "+r.URL.RequestURI())
		f.mu.Unlock()
		h := w.Header()
		h.Set("X-RateLimit-Bucket", "b-"+r.Method)
		h.Set("X-RateLimit-Limit", "5")
		h.Set("X-RateLimit-Remaining", "4")
		h.Set("X-RateLimit-Reset-After", "1")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/gateway":
			if err := writeJSON(w, map[string]any{"url": "ws" + strings.TrimPrefix(f.URL, "http") + "/ws"}); err != nil {
				t.Errorf("fake discord: write: %v", err)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/applications/@me":
			if err := writeJSON(w, map[string]any{"id": botID.String(), "name": "neroka"}); err != nil {
				t.Errorf("fake discord: write: %v", err)
			}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages"):
			f.createMessage(t, w, body, readErr)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/typing"):
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("fake discord: unexpected %s %s", r.Method, r.URL.RequestURI())
			http.Error(w, "unexpected", 599)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeDiscord) createMessage(t *testing.T, w http.ResponseWriter, body []byte, readErr error) {
	t.Helper()
	var created struct {
		Content string `json:"content"`
	}
	if err := errors.Join(readErr, json.Unmarshal(body, &created)); err != nil {
		t.Errorf("fake discord: CreateMessage body: %v", err)
	}
	f.mu.Lock()
	f.replies = append(f.replies, created.Content)
	f.mu.Unlock()
	err := writeJSON(w, map[string]any{
		"id": "9001", "channel_id": channelID.String(), "guild_id": guildID.String(), "content": created.Content,
		"timestamp": "2026-12-19T00:00:00.000000+00:00", "type": 0,
		"author": map[string]any{"id": botID.String(), "username": "neroka", "discriminator": "0", "bot": true},
	})
	if err != nil {
		t.Errorf("fake discord: write: %v", err)
	}
	select {
	case f.replied <- struct{}{}:
	default:
	}
}

// writeFrame writes one gateway frame; a failure is recorded for the test.
func (f *fakeDiscord) writeFrame(conn *websocket.Conn, v any) {
	if err := conn.WriteJSON(v); err != nil {
		f.mu.Lock()
		f.errors = append(f.errors, err)
		f.mu.Unlock()
	}
}

// session runs one gateway connection.
func (f *fakeDiscord) session(conn *websocket.Conn) {
	defer func() { _ = conn.Close() }()
	f.mu.Lock()
	f.sessions++
	n := f.sessions
	f.mu.Unlock()
	f.writeFrame(conn, map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 60000}})
	sawReady := false
	var frame struct {
		Op int             `json:"op"`
		D  json.RawMessage `json:"d"`
	}
	for {
		if err := conn.ReadJSON(&frame); err != nil {
			return
		}
		f.mu.Lock()
		f.ops = append(f.ops, frame.Op)
		f.mu.Unlock()
		switch frame.Op {
		case 2: // IDENTIFY
			var id struct {
				Intents int64 `json:"intents"`
			}
			if err := json.Unmarshal(frame.D, &id); err != nil {
				return
			}
			f.mu.Lock()
			f.identifies = append(f.identifies, id.Intents)
			f.mu.Unlock()
		case 6: // RESUME
		default:
			continue
		}
		if sawReady {
			continue
		}
		sawReady = true
		f.writeFrame(conn, map[string]any{"op": 0, "s": 1, "t": "READY", "d": map[string]any{
			"v": 10, "session_id": "fake-session", "resume_gateway_url": "", "shard": []int{0, 1}, "guilds": []any{},
			"user":        map[string]any{"id": botID.String(), "username": "neroka", "discriminator": "0", "bot": true},
			"application": map[string]any{"id": botID.String(), "flags": 0},
		}})
		f.ready <- struct{}{}
		if n == 1 {
			f.writeFrame(conn, map[string]any{"op": 0, "s": 2, "t": "MESSAGE_CREATE",
				"d": messageEvent(1, channelID, guildID, userID, false, false)})
			// let the reply land, then drop the socket without a close frame
			time.Sleep(300 * time.Millisecond)
			return
		}
		for i, ev := range []map[string]any{
			messageEvent(2, channelID, guildID, userID, false, false),           // human
			messageEvent(3, channelID, otherGuildID, userID, false, false),      // other guild
			messageEvent(4, channelID, guildID, botID, true, false),             // herself
			messageEvent(5, channelID, guildID, userID, false, true),            // the owner's webhook
			messageEvent(6, channelID, guildID, snowflake.ID(999), true, false), // another bot
		} {
			f.writeFrame(conn, map[string]any{"op": 0, "s": 10 + i, "t": "MESSAGE_CREATE", "d": ev})
		}
	}
}

func TestGatewayReconnectKeepsRoutingRules(t *testing.T) {
	f := newFakeDiscord(t)
	engine := &agent.Engine{System: "seed", Generator: genFunc("hi"), Log: slog.New(slog.DiscardHandler)}
	cfg := config.Config{
		DiscordToken: botToken(),
		Guilds:       map[snowflake.ID]struct{}{guildID: {}},
		Channels:     map[snowflake.ID]struct{}{channelID: {}},
		OpsChannel:   opsChannel,
	}
	client, err := discord.New(context.Background(), cfg, engine, slog.New(slog.DiscardHandler), "1.2.3", "0123456789", "2026-12-21T04:00:11Z", "embedded",
		bot.WithRestClientConfigOpts(rest.WithURL(f.URL)),
		bot.WithGatewayConfigOpts(gateway.WithCompression(gateway.CompressionNone)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	runErr := make(chan error, 1)
	go func() { runErr <- client.Run(ctx) }()

	wait := func(what string, ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", what)
		}
	}
	wait("first READY", f.ready)
	wait("reply before the drop", f.replied)
	wait("reconnect", f.ready)
	for range 2 { // the human and the webhook message after the reconnect
		wait("reply after the reconnect", f.replied)
	}
	time.Sleep(300 * time.Millisecond)
	cancel()
	if runErr := <-runErr; runErr != nil {
		t.Errorf("Run: %v", runErr)
	}

	got := f.snapshot()
	if len(got.errors) > 0 {
		t.Errorf("fake discord: write failures: %v", got.errors)
	}
	if got.sessions != 2 {
		t.Errorf("sessions: %d, want 2 (one drop, one reconnect)", got.sessions)
	}
	// one start-up notice, then one reply per served message; her own
	// message, the other guild and the other bot are ignored, before and
	// after the drop
	want := []string{"neroka 1.2.3 (0123456) built 2026-12-21 online, embedded persona", "hi", "hi", "hi"}
	if strings.Join(got.replies, "\n") != strings.Join(want, "\n") {
		t.Errorf("replies: %q, want %q", got.replies, want)
	}
	for i, intents := range got.identifies {
		if want := int64(gateway.IntentGuildMessages | gateway.IntentMessageContent); intents != want {
			t.Errorf("IDENTIFY %d intents: %d, want %d", i, intents, want)
		}
	}
	for _, op := range got.ops {
		if op == 3 { // PRESENCE_UPDATE: another runtime owns the shared token's presence
			t.Error("the service sent a presence update")
		}
	}
	notices := 0
	for _, c := range got.rest {
		switch {
		case c == "POST /channels/"+opsChannel.String()+"/messages":
			notices++
		case strings.HasSuffix(c, "/typing") && !strings.HasPrefix(c, "POST /channels/"+channelID.String()+"/typing"):
			t.Errorf("typing indicator outside the allowed channel: %s", c)
		default:
		}
	}
	if notices != 1 {
		t.Errorf("%d start-up notices posted over two gateway sessions, want 1", notices)
	}
	if state := client.GatewayState(); state == "" {
		t.Error("empty gateway state")
	}
}
