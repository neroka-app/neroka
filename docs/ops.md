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

## Smoke test

`.github/workflows/smoke.yml` runs `infra/smoke/smoke.sh` every hour and on demand: it finds
or creates the channel `smoke`, posts a unique message through a webhook that exists only for
that run, polls the channel until the bot has answered (90 seconds) and deletes the webhook
in an `always` step. It needs only the repository secret `DISCORD_BOT_TOKEN`. By hand:
`DISCORD_BOT_TOKEN=... infra/smoke/smoke.sh run`.

## Not switched on yet

Branch protection and auto-merge come only once the service responds reliably.
