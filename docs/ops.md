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

- Now: the full prompt is deployed as the file override, installed from the repository
  (`git show <commit>:internal/persona/neroka.md`), on 19 December 2026 at 13:41 UTC:

  ```sh
  scp system.md root@neroka.bot:/tmp/system.md
  ssh root@neroka.bot 'install -d -o 10001 -g 10001 -m 0750 /opt/neroka/data/persona &&
    install -o 10001 -g 10001 -m 0640 /tmp/system.md /opt/neroka/data/persona/system.md &&
    rm /tmp/system.md && docker restart neroka'
  ```

  Log: `persona loaded … "source":"/data/persona/system.md"`; container healthy 6 s after
  the restart.
- Later, once an image with the prompt embedded is published: set `NEROKA_PERSONA=neroka` in
  `infra/compose/.env`, `tofu apply`, then delete the override file.
- Rollback: `ssh root@neroka.bot 'rm /opt/neroka/data/persona/system.md && docker restart
  neroka'`. The next start falls back to the embedded prompt.
- Temporary, since 19 December 2026 14:25 UTC: one final paragraph tells her that she
  cannot make or send pictures and must say so plainly when asked, until the picture tools
  are connected. The clean file of `c5c5909` is kept as `/root/system.c5c5909.clean.md` on
  the server; installing it over `system.md` and restarting removes the paragraph.

A change to the prompt file is not seen by OpenTofu; it goes in by hand, as above.

## Image tools (not deployed yet)

The assets of `loupe`, `photobooth` and `mimic` are in `/opt/neroka/data/assets`
(uid 10001, directories 0700, files 0600), imported from the three prior-art checkouts with
`make assets SRC=<directory holding photobooth-rs, loupe-rs and mimic>` and copied to the
server with tar over SSH: 111 files (refs 5, photobooth 96, loupe 4, mimic 5) and the lock
file `lock.json`. They are private data: nothing of them belongs in the repository or in a
log. `infra/compose/.env` already holds `NEROKA_NANOGPT_API_KEY`; it is applied together
with the image that knows the variable (`tofu plan` shows that pending change until then).

## Smoke test

`.github/workflows/smoke.yml` runs `infra/smoke/smoke.sh` every hour and on demand: it finds
or creates the channel `smoke`, posts a unique message through a webhook that exists only for
that run, polls the channel until the bot has answered (90 seconds) and deletes the webhook
in an `always` step. It needs only the repository secret `DISCORD_BOT_TOKEN`. By hand:
`DISCORD_BOT_TOKEN=... infra/smoke/smoke.sh run`.

## Not switched on yet

Branch protection and auto-merge come only once the service responds reliably.
