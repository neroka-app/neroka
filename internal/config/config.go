// Package config reads the service configuration from the environment.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"

	"github.com/neroka-app/neroka/internal/window"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

// Environment variables. Unknown variables are ignored.
const (
	// EnvDiscordToken holds the Discord bot token. Required.
	EnvDiscordToken = "NEROKA_DISCORD_TOKEN" //nolint:gosec // names an environment variable; the value is never in the binary
	// EnvZAIKey holds the z.ai API key. Required.
	EnvZAIKey       = "NEROKA_ZAI_API_KEY"
	EnvBaseURL      = "NEROKA_BASE_URL"
	EnvModel        = "NEROKA_MODEL"
	EnvGuilds       = "NEROKA_GUILDS" // required for the service: fail closed
	EnvChannels     = "NEROKA_CHANNELS"
	EnvOpsChannel   = "NEROKA_OPS_CHANNEL"
	EnvContextMsgs  = "NEROKA_CONTEXT_MESSAGES"
	EnvContextChars = "NEROKA_CONTEXT_MAX_CHARS"
	EnvPersona      = "NEROKA_PERSONA"
	EnvDataDir      = "NEROKA_DATA_DIR"
	EnvListenAddr   = "NEROKA_LISTEN_ADDR"
	EnvLogLevel     = "NEROKA_LOG_LEVEL"
)

// Defaults for the optional variables.
const (
	DefaultBaseURL    = "https://api.z.ai/api/paas/v4"
	DefaultModel      = "glm-5.4"
	DefaultDataDir    = "./data"
	DefaultListenAddr = "127.0.0.1:8080"
	DefaultLogLevel   = "info"
	DefaultPersona    = "seed"
)

// Config is the complete service configuration.
type Config struct {
	DiscordToken string
	ZAIKey       string
	BaseURL      string
	Model        string
	Guilds       map[snowflake.ID]struct{} // the only guilds served
	Channels     map[snowflake.ID]struct{} // optional narrowing inside them
	OpsChannel   snowflake.ID              // 0: no start-up notice (must be outside Channels)
	DataDir      string
	ListenAddr   string
	LogLevel     slog.Level
	Context      window.Config
	Persona      string // an embedded prompt under persona/, without .md
}

// FromEnv reads the configuration from the process environment.
func FromEnv() (Config, error) {
	cfg := Config{
		BaseURL:    strings.TrimRight(env(EnvBaseURL, DefaultBaseURL), "/"),
		Model:      env(EnvModel, DefaultModel),
		DataDir:    env(EnvDataDir, DefaultDataDir),
		ListenAddr: env(EnvListenAddr, DefaultListenAddr),
	}
	var errs []error
	var err error
	if cfg.DiscordToken = os.Getenv(EnvDiscordToken); cfg.DiscordToken == "" {
		errs = append(errs, fmt.Errorf("%s is required (the Discord bot token)", EnvDiscordToken))
	}
	if cfg.ZAIKey = os.Getenv(EnvZAIKey); cfg.ZAIKey == "" {
		errs = append(errs, fmt.Errorf("%s is required (the z.ai API key)", EnvZAIKey))
	}
	if cfg.Guilds, err = ParseIDs(os.Getenv(EnvGuilds)); err != nil || len(cfg.Guilds) == 0 {
		errs = append(errs, fmt.Errorf("%s is required: the bot is a member of several guilds and the service answers only in the guilds listed here, as comma-separated guild ids (%v)", EnvGuilds, errText(err)))
	}
	if cfg.Channels, err = ParseIDs(os.Getenv(EnvChannels)); err != nil {
		errs = append(errs, fmt.Errorf("%s: %w", EnvChannels, err))
	}
	if cfg.Context, err = parseContext(); err != nil {
		errs = append(errs, err)
	}
	if cfg.Persona = env(EnvPersona, DefaultPersona); strings.ContainsAny(cfg.Persona, "/\\") || strings.HasSuffix(cfg.Persona, ".md") {
		errs = append(errs, fmt.Errorf("%s: %q must be a prompt name without a path or .md", EnvPersona, cfg.Persona))
	}
	if raw := os.Getenv(EnvOpsChannel); raw != "" {
		if cfg.OpsChannel, err = snowflake.Parse(raw); err != nil {
			errs = append(errs, fmt.Errorf("%s: %q is not a channel id: %w", EnvOpsChannel, raw, err))
		}
	}
	level := strings.ToLower(env(EnvLogLevel, DefaultLogLevel))
	if cfg.LogLevel, err = parseLevel(level); err != nil {
		errs = append(errs, err)
	}
	return cfg, errors.Join(errs...)
}

// ParseIDs parses a comma-separated list of snowflake ids. An empty or blank
// list yields an empty set.
func ParseIDs(raw string) (map[snowflake.ID]struct{}, error) {
	set := make(map[snowflake.ID]struct{})
	for _, field := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' }) {
		id, err := snowflake.Parse(field)
		if err != nil {
			return nil, fmt.Errorf("%q is not an id: %w", field, err)
		}
		set[id] = struct{}{}
	}
	return set, nil
}

func parseLevel(level string) (slog.Level, error) {
	switch level {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("%s: unknown log level %q (debug, info, warn, error)", EnvLogLevel, level)
}

func env(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

// Turn timing, fixed for this stage.
const (
	TurnTimeout     = 60 * time.Second
	TurnMaxAttempts = 3 // the first attempt plus two retries
	TurnBaseBackoff = time.Second
)

// NewLogger builds the service logger.
func (c Config) NewLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: c.LogLevel}))
}

// errText renders a nil error as "not set".
// parseContext reads the conversation window bounds.
func parseContext() (window.Config, error) {
	var limits window.Config
	var errs []error
	var err error
	if limits.Messages, err = strconv.Atoi(env(EnvContextMsgs, strconv.Itoa(window.DefaultMessages))); err != nil || limits.Messages < 0 {
		errs = append(errs, fmt.Errorf("%s: want a number of messages of 0 or more: %v", EnvContextMsgs, errText(err)))
	}
	if limits.MaxChars, err = strconv.Atoi(env(EnvContextChars, strconv.Itoa(window.DefaultMaxChars))); err != nil || limits.MaxChars < 1 {
		errs = append(errs, fmt.Errorf("%s: want a positive number of characters: %v", EnvContextChars, errText(err)))
	}
	return limits, errors.Join(errs...)
}

func errText(err error) string {
	if err == nil {
		return "not set"
	}
	return err.Error()
}
