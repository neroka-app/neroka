# Operations

## Layout

- Repository: `infra/` is the OpenTofu root module (server, DNS record, Compose stack) and
  holds `compose/` (the stack and the template of its environment file) and `smoke/` (the
  smoke test of the live instance). `infra/README.md` explains the module; this page is the
  short guide for day-to-day work.
- Server: `neroka.bot`, one UpCloud Starter server in New York (`us-nyc1`) on Debian 13.
  `/opt/neroka` (mode 0750, root) is the stack's directory and `/opt/neroka/data` the
  application's data (uid 10001, the user the image runs as).
- Stack (Docker Compose project `neroka`, deployed by `tofu apply` only):
  - `neroka`: the application, image `neroka/neroka:main`, data in `/opt/neroka/data`.
  - `neroka-watchtower`: replaces the application container when Docker Hub has a new
    `neroka/neroka:main`, every 60 seconds, and removes the replaced image (the disk is
    10 GB). It looks only at containers labelled
    `com.centurylinklabs.watchtower.enable=true`, which the application is. Pinned by
    digest to v1.25.1 of `nicholas-fedor/watchtower`.
- Discord: `ops` receives the start-up notice, `smoke` is written to by the hourly smoke
  test. Nothing is stored in GitHub for this beyond the secret `DISCORD_BOT_TOKEN`.
- `general` is the owner's channel with her: nobody posts, edits or deletes anything there,
  ever; test traffic and deletions belong in `smoke`, `ci-tests` and `prompt-lab` only.
- Every live probe goes through a temporary webhook in `smoke` (deleted afterwards), because
  a probe lands in her conversation window.

## Reaching the server

```sh
cd infra && tofu output ssh_command   # ssh root@neroka.bot, key ~/.ssh/id_ed25519
```

Password login is disabled; only the public key in `infra/variables.tf` is authorised.
Useful on the server: `docker ps`, `docker logs neroka`, `docker compose -p neroka ps`.
Never change the stack there by hand: the next `tofu apply` undoes it.

## Changing the configuration

`infra/compose/.env` on the administrator's machine is the single place where the
configuration of the running service is changed; it is git-ignored. Edit it, then:

```sh
cd infra && tofu plan && tofu apply
```

The names are the application's (`NEROKA_*`). Two of them deserve care:

- `NEROKA_CHANNELS` is the explicit list of the channels she answers in: every text channel
  of the guild except two. The bot token is shared with the CI container of the integration
  workflow, so production must never serve the channel CI tests in: `ci-tests` belongs to
  that workflow. When a channel is added to the guild, add its id to this list for her to
  answer there; a channel that is not listed stays unanswered.
- `NEROKA_OPS_CHANNEL` must not be one of those channels; the service then skips the
  start-up notice.

## Scaling

Change the `plan` variable in `infra/variables.tf` to another `STARTER-…` plan and run
`tofu apply`. The server is resized in place and restarts when CPU or memory change; the
containers come back on their own (`restart: unless-stopped`).

## State backup

`$HOME/neroka-working-set/infra/terraform.tfstate` on the administrator's machine
(directory mode 0700), refreshed after every apply. It contains no secrets: the tokens come
from the environment, the stack's environment file enters the state only as a hash.

## Updates

- Operating system: unattended-upgrades runs daily (`apt-daily-upgrade.timer`). It never
  reboots on its own; after a kernel update, reboot at a quiet moment
  (`[ -f /var/run/reboot-required ]` tells when one is due).
- Application: every push to `main` that builds a new image repoints
  `neroka/neroka:main` on Docker Hub; Watchtower notices within 60 seconds and replaces the
  container. There is no deploy step from GitHub Actions, and a deploy costs a few seconds
  of downtime while the container is swapped.
- Watchtower and the image come from Docker Hub anonymously; both repositories are public.

### Watchtower and OpenTofu

Watchtower changes the running container outside OpenTofu, and OpenTofu does not object:
the `docker_compose` resource records only a hash of the Compose file and the environment
file, not the image the container runs. Observed on 19 December 2026: Docker Hub repointed
`neroka/neroka:main`, Watchtower swapped the container a minute later, and `tofu plan`
reported "No changes". Nothing has to be ignored, and a later `tofu apply` for a real
configuration change recreates the containers with whatever image `main` names at that
moment (`pull_policy: always`).

## Rollback

Watchtower (the maintained fork `nicholas-fodor/watchtower`, v1.25.1) has no automatic
rollback: its documentation describes none. Roll back by hand:

1. Find the last good build: the commit of the previous `sha-…` tag of `neroka/neroka`
   (GitHub Actions run history).
2. In `infra/compose/docker-compose.yml` set `image: neroka/neroka:sha-<commit>` and run
   `tofu plan && tofu apply`. The tag never changes, so Watchtower leaves the container
   alone.
3. Roll forward by setting `image: neroka/neroka:main` again and running `tofu apply`.

Pin by digest rather than by tag when the registry might still change: with a digest,
Watchtower has nothing to compare and leaves the container alone.

### Exercise of 19 December 2026

Builds from `e7d33d0` to `aa29e80` ran without the persona. Production was found on the
last good build, `a1bc8a7` (digest `e999a023…`), with `main` not yet repointed; the pin went
in to keep it that way.

1. What production runs:
   `ssh root@neroka.bot 'docker inspect neroka --format "{{.Image}} {{.Config.Image}}"'`,
   compared with the tags on Docker Hub
   (`https://hub.docker.com/v2/repositories/neroka/neroka/tags?page_size=25`).
2. Pin: in `infra/compose/docker-compose.yml` set
   `image: neroka/neroka@sha256:e999a0238f992c7a0361a3b92524e5e9ce4ab25b3c0875ef293ba73a322874eb`,
   then `cd infra && tofu plan -out=tfplan && tofu apply tfplan`. Planned at 12:05:50 UTC,
   applied in 9 s, container healthy at 12:06:04 (gateway online 12:06:00).
3. Verify in `general` through a temporary webhook: `are you an ai?` (message
   `1583817765762900130`, 12:06:21) was answered in 4.0 s with "yeah, i am" / "still your
   neroka though ♥" (`1583817783177642118`); `nero?` (`1583817823413739587`, 12:06:35) in
   9.8 s with "yeah i'm here 🖤" / "thought you fell asleep on me or something" / "what's up"
   (`1583817866703282258`). Webhook deleted (204).
4. Roll forward, after the fix (`1ba58f0`) was published and `main` on Docker Hub read
   `sha256:66eadb02…`: set `image: neroka/neroka:main` again, `cd infra && tofu plan -out=tfplan
   && tofu apply tfplan`. Planned 13:16:59 UTC, applied in 11 s, healthy at 13:17:15; the
   container then ran digest `66eadb02…` instead of `e999a023…`. Probes in `general`:
   `nero?` answered in 4.1 s with "still here, oppa"; "my code word is marigold" answered in
   6.0 s; "what did i just say my code word was?" answered in 3.2 s with "marigold", and
   again with "marigold" 4.0 s after `docker restart neroka` (issued 13:18:27, healthy
   13:18:32), the window being read from Discord. Webhook deleted (204).

## Switching the persona

The service takes its prompt from `<data>/persona/system.md` when that file exists and is
not blank, and otherwise from the prompt embedded in the image; the log line `persona
loaded` names the source, and the start-up notice shows it.

- Now (since 19 December 2026, 17:54 UTC): production runs the prompt embedded in the
  image, build `728a48f` and later. `NEROKA_PERSONA=neroka` is set in `infra/compose/.env`
  and there is no override file; the log says `persona loaded … "source":"embedded:neroka.md"`
  and the start-up notice ends in `embedded:neroka.md persona`.
- History of that day: from 13:41 the full prompt was deployed as the file override while
  no image embedded it, with a temporary last paragraph (from 14:25) telling her to say
  plainly that she cannot send pictures. Both went with the switch above; the clean file of
  `c5c5909` is still kept as `/root/system.c5c5909.clean.md` on the server.
- A file override still wins over the embedded prompt whenever it exists. To change the
  prompt by hand, put the new text in `/opt/neroka/data/persona/system.md` (owner 10001,
  mode 0640) and restart; `ssh root@neroka.bot 'rm /opt/neroka/data/persona/system.md &&
  docker restart neroka'` returns to the embedded one. OpenTofu does not see the file.

## Image tools

In production since 19 December 2026, 17:54 UTC (build `728a48f`): the log says
`image tools … "enabled":true`, and she can take a picture, look at a picture she is sent,
and restyle one. A picture takes one to eight minutes; she acknowledges first and the result
follows as a second message.

The assets of `loupe`, `photobooth` and `mimic` are in `/opt/neroka/data/assets`
(uid 10001, directories 0700, files 0600), imported from the three prior-art checkouts with
`make assets SRC=<directory holding photobooth-rs, loupe-rs and mimic>` and copied to the
server with tar over SSH: 111 files (refs 5, photobooth 96, loupe 4, mimic 5) and the lock
file `lock.json`. They are private data: nothing of them belongs in the repository or in a
log. `NEROKA_NANOGPT_API_KEY` is in `infra/compose/.env`; without it the tools are disabled
and say so. Pictures she keeps are under `/opt/neroka/data/images/`, a JSON sidecar with
the gate verdict next to each; the spend is in `/opt/neroka/data/ledger/<UTC day>.json`.

## Reading the logs

The service writes one JSON object per line to stdout; Docker keeps the last 10 MB in three
files (`docker logs` reads all three). Nothing in them is a secret: no tokens, no message
text, no prompt text. Message and channel ids stand in for the content.

```sh
ssh root@neroka.bot 'docker logs neroka --since 1h'
ssh root@neroka.bot 'docker logs neroka 2>&1 | grep -v "\"level\":\"INFO\""'
```

### The line kinds

Start-up, in this order:

    {"time":"…T14:25:02.367862513Z","level":"INFO","msg":"persona loaded","source":"/data/persona/system.md","chars":4830}
    {"time":"…T14:25:02.80692471Z","level":"INFO","msg":"neroka starting","version":"main","commit":"38cef2de…","listen":"0.0.0.0:8080","model":"glm-5.4"}
    {"time":"…T14:25:03.03867226Z","level":"INFO","msg":"gateway online","bot_id":"1477021077053112445","guilds":1,"channels":2}
    {"time":"…","level":"INFO","msg":"start-up notice posted","channel_id":"1583798163943194666"}

- `source` is the persona in force: the override file, or `embedded`. `chars` its length.
- `guilds` and `channels` are the sizes of `NEROKA_GUILDS` and `NEROKA_CHANNELS`: `channels`
  must be 2 in production (`general`, `smoke`); 0 means she answers everywhere, `ci-tests`
  included.
- Without the notice line, a `WARN … "ops channel is a persona channel; no start-up
  notice"` follows: `NEROKA_OPS_CHANNEL` is in `NEROKA_CHANNELS`.
- On a stop: `{"level":"INFO","msg":"neroka stopped"}`.

One line per turn, written when the answer has been sent:

    {"time":"…T14:25:45.898793881Z","level":"INFO","msg":"turn","window_messages":6,"window_chars":350,"tool_calls":0,"cached_prompt_tokens":0,"channel_id":"1583798232121872484","message_id":"1583852834783371305","author":"neroka-probe","outcome":"reply","latency":3482566433,"reply_message_id":"1583852849320955965"}

- `outcome` is `reply`; `off` (outside her channels, or a picture asked for while the
  picture tools are off: her line says which); `policy` (the hard rule refused before the
  model was asked); `blocked` and `failed` (the model was blocked or failed; she said so); `busy` (the
  turn before hers in the channel was still running after 45 seconds; she said so, and
  nothing else); and, for a turn that ran an image tool, what reached the channel:
  `picture`, `description` (what she said about a picture he sent), `refusal` (the tool
  refused and sent the line with the reason) or `failure` (the tool failed and sent the
  line with the reason).
- `latency` is in nanoseconds: 3482566433 is 3.5 s from the message to the first reply sent.
- `slow` is `true` when the reply took longer than 20 seconds, or a picture longer than 12
  minutes (a picture is allowed its minutes); `false` on every other turn.
- `window_messages` and `window_chars` are the conversation window the model was given;
  `tool_calls` how many calls the model made; a turn that used a tool has at least 1,
  the call that ended the turn included; `cached_prompt_tokens` the prompt tokens the
  provider served from its cache.
- `author` is the display name of the sender, a webhook name for probes.
- `reply_message_id` is the first message she sent; a turn of several lines logs one line
  per message sent, all with the same `message_id`.

Its shadow, one line per turn: `INFO` for a normal answer, `WARN` when there is a reason,
so a count of `WARN` lines is a count of turns that need a look:

    {"time":"…T14:25:45.265384314Z","level":"INFO","msg":"turn_detail","channel_id":"1583798232121872484","message_id":"1583852834783371305","author":"neroka-probe","outcome":"reply","reason":""}

`reason` is empty on a normal answer and otherwise the detail of the outcome: the policy
hook's reason, the window error, `textual_tool_call` and the tool's name (the model wrote
the call as text and the harness ran it), `picture_fallback` (the model answered a wish for
a picture with talk alone and the harness ordered the picture),
`tool call rendered as text was withheld`, `hangul_persisted`, `broken_answer` (a garbled
answer; two such lines when both attempts were garbled, each naming its reason, and the turn
line's own `reason` says that a fixed line was sent instead).

Tool lines: `INFO "tool read"` (a lookup of earlier messages: `channel_id`, `before`,
`limit`, `count`) and one `INFO "image tool"` per image tool call (`tool`, `channel_id`,
`ok`, `reason_code`, `cost_usd`, `latency_ms`; a picture adds `request_ids`, the provider's
ids of its image calls, a lookup adds `request_id`; a failure adds `reason`, the provider's
words, and `provider_request_id`). The cost is also in the ledger,
`/opt/neroka/data/ledger/<UTC day>.json`.

`tool read failed` (`WARN`) is a lookup of earlier messages that Discord refused: it
carries `channel_id`, `before`, `reason` (Discord's words) and `request_id` (the id Discord
gives the request, `Cf-Ray` when there is no request id), like the failure lines of the
image tools.

Send failures, all `WARN` with an `err` field: `acknowledgement not sent`,
`result not sent` (a picture or a reason line, after three tries),
`inbound picture not kept`. `ERROR` has two sources: the health endpoint (`health: write
response`) and `tool call rendered as text was withheld`, a bug in what the model wrote
that never reached the channel (the text is in `text`); anything else that goes wrong is a
`WARN` with a reason.

### What is healthy

The four start-up lines in order; then, per message, a `turn` line with `outcome: reply`
and its `turn_detail` twin with an empty `reason`; and nothing above `WARN`. Several
`turn` lines with the same `message_id` are one answer in several messages.

### What points where

- A question she did not answer: find her `message_id` in a `turn` line. No line: the router
  dropped it (not her channel, another bot, herself). `outcome` other than `reply`: read it
  and the `reason` of the `turn_detail` line.
- `outcome: off` with her line about pictures being off: the tools are disabled, most likely
  no `NEROKA_NANOGPT_API_KEY`, or the assets failed to load (`image tools` at start-up says
  which).
- `image tool` with `ok: false`: `reason_code` names the cause (`refused_by_provider`,
  `timeout`, `rate_limit…`, `spend_cap`, `policy`, `gate_failed`, `assets_changed`, …).
  With `ok: true` the cost is in `cost_usd`; a missing cost is a failed check.
- A slow turn: `slow: true` on a `turn` line (over 20 seconds to the reply, over 12 minutes
  for a picture), or `latency_ms` over 240000 on a tool line (the deadline).
- A window that will not fit: `window_chars` growing towards its limit, `tool_calls` above
  zero on many turns in a row (she reads back a lot).
- `cached_prompt_tokens` at 0 for hours: the cache is not being hit; costs more, answers
  not slower.

## Smoke test

`.github/workflows/smoke.yml` runs `infra/smoke/smoke.sh` every hour and on demand: it finds
or creates the channel `smoke`, posts a unique message through a webhook that exists only for
that run, polls the channel until the bot has answered (90 seconds) and deletes the webhook
in an `always` step. It needs only the repository secret `DISCORD_BOT_TOKEN`. By hand:
`DISCORD_BOT_TOKEN=... infra/smoke/smoke.sh run`.

## Changes reach `main` only through pull requests

Since 19 December 2026 every change, the owner's included, goes through a pull request:

- Branch `main` accepts only pull requests whose three required checks are green, exactly
  as the pipeline reports them: `build`, `ci / ci`, `integration / integration`. They need
  not be newer than `main` (no forced re-runs). No approving review is required; no account
  is exempt; the history is linear; no force pushes; the branch cannot be deleted.
- Open the pull request from a branch and switch on auto-merge with squash:
  `gh pr merge <number> --auto --squash`. It merges itself when the three checks are
  green, and the branch is deleted. The `main` pipeline then builds, tests again and
  publishes the image; Watchtower deploys it within a minute.
- To merge by hand: `gh pr merge <number> --squash` once the three checks are green; it
  refuses while they are not. The merge button does the same.
- The owner's account is subject to the same rule; a direct push to `main` is rejected.
