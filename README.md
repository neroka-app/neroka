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
6. Whatever breaks, she says so: a provider filter or an error that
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
| `NEROKA_OPS_CHANNEL`    | no       | none                             | Channel id for the one-line start-up notice, posted once per process start. Never a persona channel |
| `NEROKA_DATA_DIR`       | no       | `./data` (`/data` in the image)  | Data directory; `<data dir>/persona/system.md` overrides the embedded seed without a rebuild |
| `NEROKA_LISTEN_ADDR`    | no       | `127.0.0.1:8080` (`0.0.0.0:8080` in the image) | Health endpoint |
| `NEROKA_LOG_LEVEL`      | no       | `info`                           | `debug`, `info`, `warn`, `error` |

The service never sets presence, custom status, avatar or username: another
runtime shares the bot token and owns what it shows. Typing indicators are
fine, and only inside allowed channels.

## Persona

`internal/persona/seed.md` is embedded with `go:embed`. If
`<data dir>/persona/system.md` exists and is not blank, it replaces the
seed at start; the log line `persona loaded` says which one is active, and
`neroka version` prints it.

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

Work happens through pull requests. Every workflow runs on `pull_request`
as well as on pushes to `main`, with stable job names that become required
status checks: `ci` (gofmt, vet, golangci-lint, tests, build, Docker
build), `integration` (real Discord, against the image built in the
runner), and `image` (amd64 and arm64; on `main` it is pushed after CI as
`neroka/neroka:main`, `:latest` and `:sha-<short commit>`, with OCI
labels from docker/metadata-action; on pull requests it is only built as
`:pr-<number>`). With the checks green a pull request auto-merges; a
deploy follows the image on `main`.

Secrets and variables the workflows use: `DISCORD_BOT_TOKEN` and `ZAI_API_KEY` (secrets) and, for
the image push, `DOCKER_PASSWORD` (secret) and `DOCKER_USERNAME`
(variable). The integration job creates its own test setup per run
through the Discord API: the `ci-tests` channel is found or created and
a webhook is created for the run and deleted afterwards; nothing is
stored in the repository. The
integration job needs the repository secrets, so a pull request from a
fork fails with a clear message instead of running half a suite; nothing
uses `pull_request_target`.

## Known issues

[docs/known-issues.md](docs/known-issues.md) records the disgo data
races and how the service works around them.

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
