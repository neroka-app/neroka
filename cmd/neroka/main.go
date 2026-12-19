// Command neroka is the Neroka service: a Discord bot that replies with a
// large language model.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/disgoorg/disgo"
	dcdiscord "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	_ "time/tzdata" // zone info on images without tzdata

	"github.com/urfave/cli/v3"

	"github.com/neroka-app/neroka/internal/agent"
	"github.com/neroka-app/neroka/internal/assets"
	"github.com/neroka-app/neroka/internal/config"
	"github.com/neroka-app/neroka/internal/discord"
	"github.com/neroka-app/neroka/internal/health"
	"github.com/neroka-app/neroka/internal/images"
	"github.com/neroka-app/neroka/internal/persona"
	"github.com/neroka-app/neroka/internal/policy"
	"github.com/neroka-app/neroka/internal/tools"
	"github.com/neroka-app/neroka/internal/tools/loupe"
	toolspolicy "github.com/neroka-app/neroka/internal/tools/policy"
)

// Build information, set with -ldflags
// -X main.version=... -X main.commit=... -X main.date=...
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

const discordAPI = "https://discord.com/api/v10"

func main() {
	cmd := &cli.Command{
		Name:           "neroka",
		Usage:          "discord companion service",
		Version:        version,
		DefaultCommand: "run",
		Commands: []*cli.Command{
			{
				Name:    "run",
				Usage:   "run the service (reads configuration from the environment)",
				Aliases: []string{"serve"},
				Action:  run,
			},
			{
				Name:   "version",
				Usage:  "print version, git commit, build time and the active persona seed",
				Action: printVersion,
			},
			{
				Name:   "check",
				Usage:  "validate configuration and connectivity without starting the service",
				Action: check,
			},
		},
	}
	if err := cmd.Run(context.Background(), os.Args); err != nil {
		fmt.Fprintln(os.Stderr, "neroka:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, _ *cli.Command) error {
	cfg, err := config.FromEnv()
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	log := cfg.NewLogger()
	svc, err := buildService(ctx, cfg, log)
	if err != nil {
		return err
	}
	log.Info("neroka starting", "version", version, "commit", commit, "listen", cfg.ListenAddr, "model", cfg.Model)

	runCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	err = svc.client.Run(runCtx)
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(runCtx), 3*time.Second)
	defer cancel()
	healthErr := svc.health.Stop(shutdownCtx)
	if err == nil || errors.Is(err, context.Canceled) {
		err = healthErr
	} else {
		err = errors.Join(err, healthErr)
	}
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Info("neroka stopped")
	return nil
}

// service is everything `run` wires up.
type service struct {
	client *discord.Client
	health *health.Server
}

func buildService(ctx context.Context, cfg config.Config, log *slog.Logger) (*service, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	seed, err := persona.Load(cfg.DataDir, cfg.Persona)
	if err != nil {
		return nil, err
	}
	persona.LogActive(log, seed)

	generator, err := agent.NewFantasyGenerator(ctx, cfg.BaseURL, cfg.ZAIKey, cfg.Model)
	if err != nil {
		return nil, err
	}
	client, err := discord.New(ctx, cfg, nil, log, version, commit, date, seed.Source)
	if err != nil {
		return nil, fmt.Errorf("build discord client: %w", err)
	}
	engine := &agent.Engine{
		System: seed.Text, Generator: generator, Policy: policy.NewLists(), Log: log,
		Store:   discord.NewChannelStore(client),
		Builder: agent.NewWindowBuilder(cfg.Context),
	}
	// The image tools exist only with a NanoGPT key; without one a request
	// for a picture gets one line, and the service starts all the same.
	if tcfg := tools.FromEnv(); tcfg.APIKey != "" && tcfg.Problem == "" {
		core := tools.NewCore(tcfg, toolspolicy.New(policy.NewLists()))
		tree, loadErr := assets.Load(tcfg.AssetsDir)
		if loadErr != nil {
			// an empty tree keeps every builder safe to call; the core refuses
			code := tools.CodeAssetsInvalid
			if broken, ok := errors.AsType[*assets.Error](loadErr); ok {
				code = broken.Code
			}
			core = core.WithProblem(code, loadErr.Error())
			tree = &assets.Tree{Dir: tcfg.AssetsDir}
		}
		gate := loupe.New(core, tree.Loupe)
		engine.Toolkit = images.New(core, gate, tree, client.Poster(), log)
		client.Router().Inbox = core.Store
		log.Info("image tools", "enabled", true, "assets", tcfg.AssetsDir, "image_model", tcfg.ImageModel)
	} else {
		log.Info("image tools", "enabled", false)
	}

	client.SetResponder(engine)

	healthSrv := health.New(cfg.ListenAddr, health.Build{Version: version, Commit: commit, Date: date}, client.GatewayState, log)
	healthDone, err := healthSrv.Start(ctx)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", cfg.ListenAddr, err)
	}
	go func() {
		serveErr := <-healthDone
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			log.Error("health server stopped", "err", serveErr.Error())
		}
	}()
	return &service{client: client, health: healthSrv}, nil
}

func printVersion(_ context.Context, _ *cli.Command) error {
	dataDir := os.Getenv(config.EnvDataDir)
	if dataDir == "" {
		dataDir = config.DefaultDataDir
	}
	seed, err := persona.Load(dataDir, config.DefaultPersona)
	if err != nil {
		fmt.Printf("persona seed : error: %v\n", err)
	} else {
		fmt.Printf("persona seed : %s\n", seed.Source)
	}
	fmt.Printf("version      : %s\ncommit       : %s\nbuild time   : %s\n", version, commit, date)
	return nil
}

// reporter prints one line per check and remembers whether any failed.
type reporter struct {
	ok bool
}

func newReporter() *reporter { return &reporter{ok: true} }

func (r *reporter) failf(name, format string, args ...any) {
	r.ok = false
	fmt.Printf("%-14s FAIL  %s\n", name, fmt.Sprintf(format, args...))
}

func (*reporter) passf(name, format string, args ...any) {
	fmt.Printf("%-14s ok    %s\n", name, fmt.Sprintf(format, args...))
}

func check(ctx context.Context, _ *cli.Command) error {
	cfg, err := config.FromEnv()
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	r := newReporter()
	hc := &http.Client{Timeout: 15 * time.Second}

	r.passf("config", "%d guild(s) allowed, %d channel(s) narrowed, model %s", len(cfg.Guilds), len(cfg.Channels), cfg.Model)

	if dirErr := checkDir(cfg.DataDir); dirErr != nil {
		r.failf("data dir", "%s: %v", cfg.DataDir, dirErr)
	} else {
		r.passf("data dir", "%s is writable", cfg.DataDir)
	}

	me, tokenErr := checkDiscordToken(ctx, cfg.DiscordToken, hc)
	if tokenErr != nil {
		r.failf("discord", "token rejected: %v", tokenErr)
	} else {
		r.passf("discord", "token ok, bot %s (%s)", me.Username, me.ID)
	}

	checkIntents(ctx, cfg, r)
	checkProvider(ctx, cfg, r, hc)

	if !r.ok {
		return cli.Exit("one or more checks failed", 1)
	}
	return nil
}

func checkIntents(ctx context.Context, cfg config.Config, r *reporter) {
	client, err := disgo.New(cfg.DiscordToken)
	if err != nil {
		r.failf("gateway", "%v", err)
		return
	}
	defer client.Close(context.WithoutCancel(ctx))
	app, err := client.Rest.GetCurrentApplication(rest.WithCtx(ctx))
	if err != nil {
		r.failf("intents", "application lookup: %v", err)
		return
	}
	if !app.Flags.Has(dcdiscord.ApplicationFlagGatewayMessageContent) && !app.Flags.Has(dcdiscord.ApplicationFlagGatewayMessageContentLimited) {
		r.failf("intents", "the Message Content Intent is not enabled for this application (Discord developer portal, Bot settings)")
		return
	}
	r.passf("intents", "Message Content Intent enabled")
	info, err := client.Rest.GetGatewayBot(rest.WithCtx(ctx))
	if err != nil {
		r.failf("gateway", "gateway/bot: %v", err)
		return
	}
	r.passf("gateway", "reachable, %d of %d session starts left", info.SessionStartLimit.Remaining, info.SessionStartLimit.Total)
}

func checkDir(dir string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	probe, err := os.CreateTemp(dir, ".neroka-check-*")
	if err != nil {
		return err
	}
	name := probe.Name()
	closeErr := probe.Close()
	return errors.Join(closeErr, os.Remove(name))
}

type discordUser struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

func checkDiscordToken(ctx context.Context, token string, hc *http.Client) (discordUser, error) {
	var me discordUser
	if err := getJSON(ctx, hc, discordAPI+"/users/@me", "Bot "+token, &me); err != nil {
		return me, fmt.Errorf("GET /users/@me: %w", err)
	}
	return me, nil
}

// modelList is the OpenAI-compatible GET /models answer.
type modelList struct {
	Data []modelEntry `json:"data"`
}

type modelEntry struct {
	ID string `json:"id"`
}

func checkProvider(ctx context.Context, cfg config.Config, r *reporter, hc *http.Client) {
	var body modelList
	if err := getJSON(ctx, hc, cfg.BaseURL+"/models", "Bearer "+cfg.ZAIKey, &body); err != nil {
		r.failf("model", "%s: %v", cfg.Model, err)
		return
	}
	if len(body.Data) > 0 && !slices.ContainsFunc(body.Data, func(m modelEntry) bool { return m.ID == cfg.Model }) {
		r.failf("model", "%s is not in the provider's model list at %s", cfg.Model, cfg.BaseURL)
		return
	}
	r.passf("model", "%s reachable at %s", cfg.Model, cfg.BaseURL)
}

func getJSON(ctx context.Context, hc *http.Client, url, auth string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", auth)
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		closeErr := resp.Body.Close()
		return errors.Join(fmt.Errorf("status %s", resp.Status), closeErr)
	}
	decodeErr := json.NewDecoder(resp.Body).Decode(into)
	return errors.Join(decodeErr, resp.Body.Close())
}
