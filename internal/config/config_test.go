package config_test

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/neroka-app/neroka/internal/config"
	"github.com/neroka-app/neroka/internal/window"
)

func setenv(t *testing.T, key, value string) {
	t.Helper()
	t.Setenv(key, value)
}

func TestFromEnvDefaults(t *testing.T) {
	setenv(t, config.EnvDiscordToken, "tok")
	setenv(t, config.EnvZAIKey, "key")
	setenv(t, config.EnvGuilds, "10")
	setenv(t, config.EnvGuilds, "10")
	setenv(t, "NEROKA_SOMETHING_ELSE", "ignored")

	cfg, err := config.FromEnv()
	if err != nil {
		t.Fatalf("FromEnv: %v", err)
	}
	if cfg.DiscordToken != "tok" || cfg.ZAIKey != "key" {
		t.Errorf("tokens not read: %+v", cfg)
	}
	if cfg.BaseURL != config.DefaultBaseURL || cfg.Model != config.DefaultModel {
		t.Errorf("base url / model defaults: %q %q", cfg.BaseURL, cfg.Model)
	}
	if cfg.DataDir != config.DefaultDataDir || cfg.ListenAddr != config.DefaultListenAddr {
		t.Errorf("data dir / listen defaults: %q %q", cfg.DataDir, cfg.ListenAddr)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Errorf("log level default: %v", cfg.LogLevel)
	}
	if len(cfg.Channels) != 0 {
		t.Errorf("expected no allowlist, got %v", cfg.Channels)
	}
	if cfg.OpsChannel != 0 {
		t.Errorf("ops channel default: %d", cfg.OpsChannel)
	}
	if config.TurnTimeout != 60*time.Second || config.TurnMaxAttempts != 3 {
		t.Errorf("turn timing: %v %d", config.TurnTimeout, config.TurnMaxAttempts)
	}
}

func TestFromEnvMissingRequired(t *testing.T) {
	setenv(t, config.EnvDiscordToken, "")
	setenv(t, config.EnvGuilds, "10")

	_, err := config.FromEnv()
	if err == nil {
		t.Fatal("expected an error without the required variables")
	}
	for _, want := range []string{config.EnvDiscordToken, config.EnvZAIKey} {
		if !contains(err.Error(), want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
}

func TestFromEnvOverrides(t *testing.T) {
	setenv(t, config.EnvDiscordToken, "tok")
	setenv(t, config.EnvZAIKey, "key")
	setenv(t, config.EnvGuilds, "10,20")
	setenv(t, config.EnvBaseURL, "https://example.test/v9/")
	setenv(t, config.EnvModel, "other")
	setenv(t, config.EnvChannels, "1, 2,,3")
	setenv(t, config.EnvOpsChannel, "7")
	setenv(t, config.EnvDataDir, "/var/neroka")
	setenv(t, config.EnvListenAddr, "0.0.0.0:9000")
	setenv(t, config.EnvLogLevel, "WARN")

	cfg, err := config.FromEnv()
	if err != nil {
		t.Fatalf("FromEnv: %v", err)
	}
	if cfg.BaseURL != "https://example.test/v9" {
		t.Errorf("base url: %q", cfg.BaseURL)
	}
	if cfg.Model != "other" || cfg.DataDir != "/var/neroka" || cfg.ListenAddr != "0.0.0.0:9000" {
		t.Errorf("overrides: %+v", cfg)
	}
	if cfg.LogLevel != slog.LevelWarn {
		t.Errorf("log level: %v", cfg.LogLevel)
	}
	if len(cfg.Guilds) != 2 {
		t.Errorf("guilds: %v", cfg.Guilds)
	}
	if cfg.OpsChannel != 7 {
		t.Errorf("ops channel: %d", cfg.OpsChannel)
	}
	want := map[snowflake.ID]struct{}{1: {}, 2: {}, 3: {}}
	if len(cfg.Channels) != len(want) {
		t.Errorf("channels: %v", cfg.Channels)
	}
	for id := range want {
		if _, ok := cfg.Channels[id]; !ok {
			t.Errorf("channel %d missing from %v", id, cfg.Channels)
		}
	}
}

func TestFromEnvInvalidValues(t *testing.T) {
	setenv(t, config.EnvDiscordToken, "tok")
	setenv(t, config.EnvZAIKey, "key")
	setenv(t, config.EnvGuilds, "10")
	setenv(t, config.EnvChannels, "not-an-id")
	setenv(t, config.EnvLogLevel, "loud")
	setenv(t, config.EnvOpsChannel, "seven")

	_, err := config.FromEnv()
	if err == nil {
		t.Fatal("expected errors for an invalid channel id and log level")
	}
	for _, want := range []string{"not-an-id", config.EnvLogLevel, config.EnvOpsChannel} {
		if !contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// The bot is a member of several guilds, so run refuses to start without an
// explicit guild allowlist.
func TestFromEnvGuildsRequired(t *testing.T) {
	setenv(t, config.EnvDiscordToken, "tok")
	setenv(t, config.EnvZAIKey, "key")
	setenv(t, config.EnvGuilds, "")

	_, err := config.FromEnv()
	if err == nil || !contains(err.Error(), config.EnvGuilds) || !contains(err.Error(), "several guilds") {
		t.Fatalf("want a clear error naming %s, got %v", config.EnvGuilds, err)
	}
}

func TestContextAndPersonaDefaults(t *testing.T) {
	setenv(t, config.EnvDiscordToken, "tok")
	setenv(t, config.EnvZAIKey, "key")
	setenv(t, config.EnvGuilds, "10")
	cfg, err := config.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Context.Messages != window.DefaultMessages || cfg.Context.MaxChars != window.DefaultMaxChars || cfg.Persona != "seed" {
		t.Errorf("defaults: %+v %q", cfg.Context, cfg.Persona)
	}
}

func TestContextAndPersonaInvalidValues(t *testing.T) {
	for _, tc := range []struct{ name, key, value, want string }{
		{"negative messages", config.EnvContextMsgs, "-1", config.EnvContextMsgs},
		{"zero chars", config.EnvContextChars, "0", config.EnvContextChars},
		{"not a number", config.EnvContextChars, "many", config.EnvContextChars},
		{"persona with path", config.EnvPersona, "persona/seed", config.EnvPersona},
		{"persona with suffix", config.EnvPersona, "seed.md", config.EnvPersona},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setenv(t, config.EnvDiscordToken, "tok")
			setenv(t, config.EnvZAIKey, "key")
			setenv(t, config.EnvGuilds, "10")
			setenv(t, tc.key, tc.value)
			_, err := config.FromEnv()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want an error naming %s, got %v", tc.want, err)
			}
		})
	}
}
