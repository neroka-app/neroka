// Package tools holds what the three image tools share: configuration, the
// reason codes of a tool result, the spend ledger, the private image store,
// the policy hook and the generate-and-check loop.
package tools

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/neroka-app/neroka/internal/config"
)

// Environment variables of the image tools. Unknown variables are ignored.
const (
	// EnvAPIKey holds the NanoGPT API key. Without it the tools are disabled.
	EnvAPIKey = "NEROKA_NANOGPT_API_KEY" //nolint:gosec // names an environment variable; the value is never in the binary
	// EnvBaseURL overrides the NanoGPT base URL.
	EnvBaseURL = "NEROKA_NANOGPT_BASE_URL"
	// EnvDescriberModel is the model that describes images and designs prompts.
	EnvDescriberModel = "NEROKA_KIMI_MODEL"
	// EnvImageModel is the image model.
	EnvImageModel = "NEROKA_IMAGE_MODEL"
	// EnvAssetsDir is the asset directory.
	EnvAssetsDir = "NEROKA_ASSETS_DIR"
	// EnvDailyCap is the image spend cap of one day, in USD.
	EnvDailyCap = "NEROKA_IMAGE_DAILY_CAP_USD"
)

// Defaults of the optional variables.
const (
	DefaultBaseURL        = "https://api.nano-gpt.com"
	DefaultDescriberModel = "yetalabs/kimi-k3.1-pro-abliterated"
	DefaultImageModel     = "bytedance/seedream-v5.0-pro"
	DefaultDailyCapUSD    = 5.00
)

// Config is the configuration of the image tools.
type Config struct {
	APIKey         string // empty: the tools are disabled
	BaseURL        string
	DescriberModel string
	ImageModel     string
	DataDir        string
	AssetsDir      string
	DailyCapUSD    float64
	Problem        string // set when a variable is wrong; the tools then say so
}

// FromEnv reads the configuration from the process environment. It never
// fails: a missing key disables the tools and a wrong value is reported
// through Problem.
func FromEnv() Config {
	cfg := Config{
		BaseURL:        strings.TrimRight(env(EnvBaseURL, DefaultBaseURL), "/"),
		DescriberModel: env(EnvDescriberModel, DefaultDescriberModel),
		ImageModel:     env(EnvImageModel, DefaultImageModel),
		DataDir:        env(config.EnvDataDir, config.DefaultDataDir),
		DailyCapUSD:    DefaultDailyCapUSD,
		APIKey:         strings.TrimSpace(os.Getenv(EnvAPIKey)),
		AssetsDir:      "",
	}
	cfg.AssetsDir = env(EnvAssetsDir, filepath.Join(cfg.DataDir, "assets"))
	if raw := strings.TrimSpace(os.Getenv(EnvDailyCap)); raw != "" {
		limit, err := strconv.ParseFloat(raw, 64)
		switch {
		case err != nil || math.IsNaN(limit) || math.IsInf(limit, 0) || limit < 0:
			cfg.Problem = fmt.Sprintf("%s: %q is not an amount in USD (a number of 0 or more)", EnvDailyCap, raw)
		default:
			cfg.DailyCapUSD = limit
		}
	}
	return cfg
}

func env(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}
