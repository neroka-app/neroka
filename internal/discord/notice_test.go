package discord_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/disgoorg/snowflake/v2"

	"github.com/neroka-app/neroka/internal/discord"
)

var opsChannel = snowflake.ID(200)

func notice(sender *fakeSender, channels map[snowflake.ID]struct{}, ops snowflake.ID) *discord.StartupNotice {
	return &discord.StartupNotice{
		Sender: sender, Channels: channels, OpsChannel: ops,
		Version: "1.2.3", Commit: "0123456789abcdef", Built: "2026-12-21T04:00:11Z", PersonaSource: "embedded",
		Log: slog.New(slog.DiscardHandler),
	}
}

func TestStartupNoticePostedExactlyOnce(t *testing.T) {
	sender := &fakeSender{}
	n := notice(sender, map[snowflake.ID]struct{}{channelID: {}}, opsChannel)
	n.Post(context.Background())
	n.Post(context.Background()) // a second call stands in for a reconnect
	msgs := sender.messages()
	if len(msgs) != 1 {
		t.Fatalf("got %d notices, want 1: %+v", len(msgs), msgs)
	}
	m := msgs[0]
	if m.Channel != opsChannel {
		t.Errorf("notice in channel %d, want the ops channel %d", m.Channel, opsChannel)
	}
	want := "neroka 1.2.3 (0123456) built 2026-12-21 online, embedded persona"
	if m.Content != want {
		t.Errorf("notice: %q, want %q", m.Content, want)
	}
	if m.Mentions == nil || len(m.Mentions.Parse) != 0 || m.Ref != nil {
		t.Errorf("notice is not a plain unmentioning message: %+v", m)
	}
}

func TestStartupNoticeSilentWhenUnset(t *testing.T) {
	sender := &fakeSender{}
	notice(sender, map[snowflake.ID]struct{}{channelID: {}}, 0).Post(context.Background())
	if msgs := sender.messages(); len(msgs) != 0 {
		t.Errorf("posted without an ops channel: %+v", msgs)
	}
}

// The ops channel must never be a channel she chats in.
func TestStartupNoticeNeverIntoPersonaChannel(t *testing.T) {
	for _, tc := range []struct {
		name     string
		channels map[snowflake.ID]struct{}
	}{
		{"ops channel in the allowlist", map[snowflake.ID]struct{}{channelID: {}, opsChannel: {}}},
		{"no channel allowlist: every served channel is hers", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sender := &fakeSender{}
			notice(sender, tc.channels, opsChannel).Post(context.Background())
			if msgs := sender.messages(); len(msgs) != 0 {
				t.Errorf("notice posted into a persona channel: %+v", msgs)
			}
		})
	}
}

func TestStartupNoticeFailureIsLoggedNotFatal(t *testing.T) {
	sender := &fakeSender{failN: 5, failErr: errors.New("missing permissions")}
	var buf threadsafeBuffer
	n := notice(sender, map[snowflake.ID]struct{}{channelID: {}}, opsChannel)
	n.Log = slog.New(slog.NewJSONHandler(&buf, nil))
	n.Post(context.Background())
	if !strings.Contains(buf.String(), "start-up notice failed") {
		t.Errorf("failure not logged: %s", buf.String())
	}
	n.Post(context.Background())
	if got := sender.messages(); len(got) != 0 {
		t.Errorf("unexpected delivery: %+v", got)
	}
}

func TestStartupNoticeFormat(t *testing.T) {
	for _, tc := range []struct {
		name, version, commit, built, source, want string
	}{
		{"full build time", "1.2.3", "0123456789abcdef", "2026-12-21T04:00:11Z", "embedded", "neroka 1.2.3 (0123456) built 2026-12-21 online, embedded persona"},
		{"short commit and dev defaults", "dev", "none", "unknown", "/data/persona/system.md", "neroka dev (none) built unknown online, /data/persona/system.md persona"},
		{"empty build time", "1.0.0", "abc", "", "embedded", "neroka 1.0.0 (abc) built  online, embedded persona"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sender := &fakeSender{}
			n := notice(sender, map[snowflake.ID]struct{}{channelID: {}}, opsChannel)
			n.Version, n.Commit, n.Built, n.PersonaSource = tc.version, tc.commit, tc.built, tc.source
			n.Post(context.Background())
			msgs := sender.messages()
			if len(msgs) != 1 || msgs[0].Content != tc.want {
				t.Errorf("notice: %+v, want %q", msgs, tc.want)
			}
		})
	}
}

type threadsafeBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (t *threadsafeBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.b.Write(p)
}

func (t *threadsafeBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.b.String()
}
