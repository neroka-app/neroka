# Neroka

A minimal Go service that replies to Discord messages with a large language
model (z.ai GLM through its OpenAI-compatible endpoint, via
[charm.land/fantasy](https://charm.land/fantasy)). One binary, no cgo,
configuration from the environment, the persona embedded in the binary.

This is the first stage: a minimal persona and the ability to answer a
message, with no context beyond what the system prompt gives her. The
owner's decisions are recorded in `docs/decisions.md` of the research
repository [`neroka-app/harness`](https://github.com/neroka-app/harness).

## Layout

    cmd/neroka        main: the urfave/cli v3 command line (run, version, check)
    internal/config   environment configuration
    internal/discord  disgo gateway, routing rules, typing indicator, sender
    internal/agent    fantasy provider, retries, the turn engine, outbound rules
    internal/persona  the embedded seed prompt and its runtime override
    internal/policy   the deterministic pre-model check (interim)
    internal/health   GET /healthz
    integration/      real-Discord tests behind the `integration` build tag
    Dockerfile, docker-compose.yml, Makefile, .github/workflows

## Turn flow

1. A `MESSAGE_CREATE` arrives. The router answers only in the allowlisted
   guilds and channels, only humans and webhooks (not herself, not other
   bot accounts, not a message it already handled). A production instance
   and the CI instance share one bot token; each only answers in its own
   `NEROKA_CHANNELS`, so replies never duplicate.
   Rule for the shared token: a channel is served by exactly one instance.
   `ci-tests` belongs to the integration workflow, `smoke` to the smoke
   test and production, persona channels to production; every instance
   lists its channels in `NEROKA_CHANNELS` and leaves the others alone.
2. The typing indicator is triggered for the channel and refreshed while
   she thinks.
3. The policy hook sees the message first. A message that mixes a
   minor-related term with a sexual term gets a one-line in-character
   refusal, and the model is never called.
4. The agent makes one stateless call: the system prompt plus exactly one
   user message (author display name, text, attachments as
   `[attachment: name]`). Timeout 60 seconds; up to two retries with
   backoff on 429 and 5xx; no retry on a content error.
5. Outbound rules: code fences and markdown emphasis are stripped, the
   answer is split at blank lines into up to three messages of at most
   2000 characters. Hangul triggers one regeneration with a reminder; if
   it remains, the answer is sent anyway and logged.
6. Before the call, the conversation window: the channel's last 100
   messages are read through Discord and become turns before the new
   message (see Context).
7. Whatever breaks, she says so: a provider filter or an error that
   remains after retries turns into exactly one plain line in her voice,
   never silence.

## Commands

    neroka            run the service (same as `neroka run`)
    neroka run        run the service
    neroka version    version, commit, build time, which persona seed is active
    neroka check      configuration and connectivity: Discord token, the
                      Message Content Intent, the model endpoint, the data
                      directory; one line per check, non-zero exit on failure

## Configuration

Environment variables only. Unknown variables are ignored; a missing
required variable fails at start with a message that names it.

| Variable                | Required | Default                          | Meaning |
| ----------------------- | -------- | -------------------------------- | ------- |
| `NEROKA_DISCORD_TOKEN`  | yes      |                                  | Discord bot token |
| `NEROKA_ZAI_API_KEY`    | yes      |                                  | z.ai API key |
| `NEROKA_GUILDS`         | yes      |                                  | Comma-separated guild ids. The bot is a member of several guilds; the service fails closed and answers only in these |
| `NEROKA_BASE_URL`       | no       | `https://api.z.ai/api/paas/v4`   | OpenAI-compatible base URL |
| `NEROKA_MODEL`          | no       | `glm-5.4`                        | Model name |
| `NEROKA_CHANNELS`       | no       | empty: every text channel of the allowed guilds | Comma-separated channel ids, a narrowing inside the allowed guilds |
| `NEROKA_CONTEXT_MESSAGES` | no | `40` | Messages in the conversation window; 0 turns it off |
| `NEROKA_CONTEXT_MAX_CHARS` | no | `6000` | Character cap of the window, oldest turns dropped first |
| `NEROKA_PERSONA` | no | `seed` | Name of an embedded prompt (`seed.md` today) |
| `NEROKA_OPS_CHANNEL`    | no       | none                             | Channel id for the one-line start-up notice (`neroka <version> (<commit>) built <date> online, <persona> persona`), posted once per process start after the first gateway connection, never on a reconnect. Never a persona channel |
| `NEROKA_DATA_DIR`       | no       | `./data` (`/data` in the image)  | Data directory; `<data dir>/persona/system.md` overrides the embedded seed without a rebuild |
| `NEROKA_LISTEN_ADDR`    | no       | `127.0.0.1:8080` (`0.0.0.0:8080` in the image) | Health endpoint |
| `NEROKA_LOG_LEVEL`      | no       | `info`                           | `debug`, `info`, `warn`, `error` |

The service never sets presence, custom status, avatar or username: another
runtime shares the bot token and owns what it shows. Typing indicators are
fine, and only inside allowed channels.

## Context

She always gets some context and can look further back herself.

- **Window.** On every message in an allowed channel the service reads the
  channel's recent messages (one REST call, `limit=100`) and builds the
  prompt as: system prompt, then the conversation, then the new message.
  Every human or webhook message is one user turn with the author's
  display name; her own previous messages are assistant turns; consecutive
  messages by the same author are merged into one turn; attachments appear
  as `[attachment: name]` and are never opened; other bots' messages are
  left out. `NEROKA_CONTEXT_MESSAGES` (default 40, 0 turns it off) bounds
  the window, `NEROKA_CONTEXT_MAX_CHARS` (default 6000) drops the oldest
  turns first.
- **Anchor rule.** A window of "the newest N messages" changes its first
  token on every turn and would miss the provider's prompt cache. So the
  window starts at an anchor message and runs to the newest; the anchor
  moves forward only when the window has grown past twice N, and then
  jumps so that N messages remain. The anchors live in memory per channel;
  after a restart the window is simply the newest N. Nothing volatile (no
  clock, no counter) goes into the system prompt, so between two turns in
  a channel the rendered conversation is byte-identical up to the new
  message.
- **Channel tool.** `read_earlier_messages` reads earlier messages of the
  current channel only (parameters `before`, the id of the oldest message
  she can see, and `limit`, default 30, at most 50). There is no channel
  parameter, so she cannot read other channels or guilds. At most two calls
  per turn; the results count toward the per-turn character cap. The system
  prompt says: use it only when the visible conversation is not enough,
  never for small talk.
- **Restart.** After a restart or redeploy she still knows the current
  conversation, because the window is read from Discord.
- **Log.** The per-turn line carries `window_messages`, `window_chars`,
  `tool_calls` and `cached_prompt_tokens` (when the provider reports it).
- **Measurement.** `go run ./scripts/cacheprobe` (needs
  `NEROKA_ZAI_API_KEY`) calls the real provider twice with an identical
  prefix, with and without a lookup in between, and prints the cached
  token counts and latency.

## Persona

Every `.md` file under `internal/persona/` is embedded with `go:embed`.
`NEROKA_PERSONA` (default `seed`) picks one by name; a wrong name fails at
start with the available names. If `<data dir>/persona/system.md` exists
and is not blank, it overrides everything; the log line `persona loaded`
says which prompt is active, and `neroka version` prints it.

A scheduled smoke test writes to her once an hour through a webhook in a
`smoke` channel. The service treats that channel like any other. When
memory is added in a later stage, the smoke channel must be excluded from
it.

## Run locally

As a binary:

    make build            # bin/neroka with version, commit and date
    export NEROKA_DISCORD_TOKEN=... NEROKA_ZAI_API_KEY=... NEROKA_GUILDS=...
    ./bin/neroka check
    ./bin/neroka

With Docker (the image starts with only the two tokens plus the guild
list):

    docker build -t neroka/neroka:local .
    docker run --rm -p 127.0.0.1:8080:8080 \
      -e NEROKA_DISCORD_TOKEN -e NEROKA_ZAI_API_KEY \
      -e NEROKA_GUILDS=<guild id> neroka/neroka:local

With Compose, which reads `DISCORD_BOT_TOKEN` and `ZAI_API_KEY` from the
env file (`./.env` by default, `NEROKA_ENV_FILE` to change it):

    docker compose up --build -d
    docker compose logs -f
    curl -s http://127.0.0.1:8080/healthz

## Discord setup

- Create an application and a bot at the Discord developer portal; the
  token is `NEROKA_DISCORD_TOKEN`.
- Enable the **Message Content Intent** under Bot > Privileged Gateway
  Intents, and the **Server Members Intent** is not needed. `neroka check`
  reports a missing intent.
- Invite the bot to the guild with `Send Messages` and (for typing)
  `Send Messages`-adjacent permissions; Administrator works for the test
  guild but is not required.
- The owner talks to her through webhooks; the service answers webhook
  messages like human ones.
- Guild and channel ids: enable Developer Mode in Discord, then
  right-click a guild or channel > Copy ID.

## Development

    make test          # unit tests (fakes for Discord and the provider)
    make lint          # golangci-lint v2, strict configuration in .golangci.yml
    make integration   # against a running instance; needs
                       # NEROKA_INTEGRATION_TOKEN, NEROKA_INTEGRATION_WEBHOOK_URL
                       # and NEROKA_INTEGRATION_CHANNEL_ID

Work happens through pull requests. Every check runs on `pull_request` as
well as on `main`, with stable job names that become required status
checks:

One pipeline, [docker.yml](.github/workflows/docker.yml), runs on every
push to `main`, every pull request, every Sunday 04:00 UTC and on demand:
`build` -> `ci` and `integration` in parallel -> `publish` (main only).

- `build`: the image is built once (linux/amd64; arm64 is left out for
  now, add `docker/setup-qemu-action` and the platform to get it back)
  with the immutable tags `sha-<short commit>` and `pr-<number>`, pushed,
  and referenced by digest from here on.
- `ci` ([ci.yml](.github/workflows/ci.yml)): gofmt, vet, golangci-lint,
  arbitre, tests with the race detector, build.
- `integration` ([integration.yml](.github/workflows/integration.yml)):
  pulls exactly that digest and runs real Discord: the job finds or
  creates the `ci-tests` channel through the Discord API, creates a
  webhook for the run, posts four probes and deletes the webhook in an
  `always` step. A fork pull request has no secrets and stops after `ci`
  with a clear message.
- `publish` (main, after both passed): no rebuild. `main`, `latest`, the
  date tag and `v<version>` are moved onto the tested digest with
  `docker buildx imagetools create`, so the server's Watchtower deploys
  only images that passed the suite. Then `pr-` tags of closed pull
  requests are deleted and only the twenty newest `sha-` tags are kept.

With the checks green a pull request auto-merges (auto-merge is not enabled
yet; until then green pull requests are merged by hand); the server deploys
the `main` tag through Watchtower.

Immutable tags exist before the test, so untested images sit in the
registry under `sha-...` and `pr-...`; only `main`, `latest`, date tags and
`v*` tags point at tested images.

Tags: `main` and `latest` on the default branch, `sha-<short commit>`, the
build date (`20261221`) so a scheduled rebuild is recognisable,
`v<version>` on release tags, and `pr-<number>` for pull requests (pushed
from a branch of this repository, never from a fork). The image carries the OCI labels `source`, `revision`
and `created`; `created` is also embedded in the binary and shown by
`neroka version` and in the start-up notice
(`neroka <version> (<commit>) built <YYYY-MM-DD> online`).

Secrets and variables the workflows use: `DISCORD_BOT_TOKEN` and
`ZAI_API_KEY` (secrets) and, for the image push, `DOCKER_PASSWORD`
(secret) and `DOCKER_USERNAME` (variable). The integration job creates
its own test setup per run; nothing is stored in the repository. A pull
request from a fork fails with a clear message instead of running half a
suite; nothing of Neroka's own workflows uses `pull_request_target`.

### Staying current

- **Weekly rebuild** (Sunday 04:00 UTC, `docker.yml`): rebuilds `main`
  with `pull: true`. This refreshes the Alpine base image
  (`alpine:3.23`), the Go builder image (`golang:1.27-alpine`) and the
  binary's build date, so `neroka/neroka:main` gets a new digest
  (`YYYYMMDD` tag as well) and the server's Watchtower restarts on it.
- **Weekly action pins** (Sunday 05:30 UTC,
  [actions-up.yml](.github/workflows/actions-up.yml)): `actions-up`
  rewrites every pinned action to its latest release at least three days
  old, as a full commit SHA with a `# vX.Y.Z` comment, and opens or
  updates one pull request on `chore/actions-up`. It runs `ci` and
  `integration` like any other and is merged by hand until auto-merge is
  switched on.
- **Workflow lint** (`ci`): [arbitre](https://arbitre.jdx.dev) v3.1.0
  runs on every check with its online checks, under the `default`
  profile with the policy rules as errors (`.github/arbitre.yaml`):
  pinned commits, declared `permissions:`, `timeout-minutes`. Nothing is
  suppressed; a false positive gets a durable `ignores` entry with a
  reason and an expiry date. Locally:
  `curl -fsSL https://arbitre.jdx.dev/install.sh | sh && arbitre` (or
  `docker run --rm -v "$PWD:/repo" -e GITHUB_TOKEN ghcr.io/jdx/arbitre:3.1.0`).
- **Go modules are not updated by any of these.** Bump them in a pull
  request by hand (`go get -u ./... && go mod tidy`).

## Known issues

[docs/known-issues.md](docs/known-issues.md) records the disgo data
races and how the service works around them.

## How the system prompt was lost once

Between `e7d33d0` and `5f681ac` the provider call sent only the
conversation, not the system prompt: the engine built `Completion.System`
(persona, reminder, tool note) and the generator dropped it. The unit tests
asserted on `Completion.System`, not on what went over the wire, so they
stayed green while the model answered as its default self. Closed by
`TestEveryRequestStartsWithTheSystemPrompt` (a fake endpoint records every
request body, with and without a tool-call loop) and by the integration
suite, which fails on a reply containing the model's identity words
(`GLM`, `Z.ai`, `large language model`, `AI assistant`, `language model`)
and asks "are you an ai?" on every run. Lesson: provider-level tests read
the request, never the struct handed to the provider.

## Security notes

- The repository is public and contains no credential. Tokens come from
  the environment; the log never prints them.
- Replies are plain messages with mentions disabled; disgo's default would
  allow `@everyone`.
- The bot is a member of several guilds. `NEROKA_GUILDS` is required so a
  missing variable fails closed instead of answering everywhere.
- The runtime image is alpine with `ca-certificates` and `tzdata`, runs as
  an unprivileged user, and has a shell and a package manager for a later
  stage; it exposes only the health endpoint.

## Image tools

Three tools of the earlier runtime are part of the service:
`take_a_picture` (a short wish becomes a picture of her, through
`internal/tools/photobooth`), `look_at_image` (describe a picture or answer
a question about it, through `internal/tools/loupe`) and `restyle_image`
(recreate a source photo with her in it, through `internal/tools/mimic`).
They sit on a small NanoGPT client (`internal/nanogpt`) and on an asset
tree in the data directory (`internal/assets`), and are registered only
when `NEROKA_NANOGPT_API_KEY` is set.

- When a call starts, one short line goes to the channel at once: hers if
  the model wrote one, else a fixed one in her voice. The result follows as
  its own message: the picture, or one plain line with the reason. The
  harness posts both.
- Every picture is checked against her face reference before it is sent;
  a picture that reads as minor-coded is deleted, one that could not be
  checked is not sent.
- A picture he sends is kept in the data directory and reaches the model as
  `[image: id]`; her own pictures appear in the conversation as
  `[picture]`, and the same wish does not get a second picture.
- Images cost money: `NEROKA_IMAGE_DAILY_CAP_USD` (default 5.00) stops
  generation for the UTC day, with a line that says so. Every call is
  logged with its cost. The other variables are `NEROKA_NANOGPT_BASE_URL`,
  `NEROKA_KIMI_MODEL`, `NEROKA_IMAGE_MODEL` and `NEROKA_ASSETS_DIR`.

    make build                              # bin/neroka and bin/nerokatools
    make assets SRC=<photobooth-rs, loupe-rs, mimic checkouts>
    nerokatools refs check                  # the references against their lock
    nerokatools photobooth "me at a beach"  # one wish, one picture
    nerokatools ledger                      # what the day cost

The contract, the rules, the configuration and the live verification are in
[docs/tools.md](docs/tools.md). The reference images and the explicit
prompts are private data in `<data dir>/assets`: never in this repository,
never in the binary.
