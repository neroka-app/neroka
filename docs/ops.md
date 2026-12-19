# Operations

## Layout

- Repository: `infra/` is the OpenTofu root module (server, DNS record) and holds `compose/`,
  the Docker Compose stack with the template of its environment file, and `smoke/`, the
  smoke test of the live instance. `infra/README.md` explains the module; this page is the
  short guide for day-to-day work.
- Server: `neroka.bot`, one UpCloud Starter server in New York (`us-nyc1`) on Debian 13.
  `/opt/neroka` (mode 0750, root) is the stack's directory and `/opt/neroka/data` the
  application's data (uid 10001, the user the image runs as).

## Reaching the server

```sh
cd infra && tofu output ssh_command   # ssh root@neroka.bot, key ~/.ssh/id_ed25519
```

Password login is disabled; only the public key in `infra/variables.tf` is authorised.
`ssh root@neroka.bot` works once the address is in `known_hosts`.

## Scaling

Change the `plan` variable in `infra/variables.tf` to another `STARTER-…` plan and run
`tofu apply`. The server is resized in place and restarts when CPU or memory change.

## Configuration changes

From the next turn on the stack is managed by OpenTofu as well: the environment file
`infra/compose/.env` on the administrator's machine is the single place where configuration
changes are made, followed by `tofu apply`.

## State backup

`$HOME/neroka-working-set/infra/terraform.tfstate` on the administrator's machine (directory
mode 0700), refreshed after every apply. It contains no secrets.

## Updates

- Operating system: unattended-upgrades runs daily (`apt-daily-upgrade.timer`). It never
  reboots on its own; after a kernel update, reboot at a quiet moment
  (`[ -f /var/run/reboot-required ]` tells when one is due).
- Application: Watchtower checks the registry every 60 seconds and replaces the application
  container when `neroka/neroka:main` has a new image. It removes the replaced image, because
  the system disk is only 10 GB.

## Rollback

Watchtower (the maintained fork `nicholas-fedor/watchtower`, v1.25.1) has no automatic
rollback: its documentation describes none. Roll back by hand:

1. Find the last good build: the commit of the previous `sha-…` tag of `neroka/neroka`
   (GitHub Actions run history).
2. In `infra/compose/docker-compose.yml` set `image: neroka/neroka:sha-<commit>` and run
   `tofu apply`. The tag never changes, so Watchtower leaves the container alone.
3. Roll forward by setting `image: neroka/neroka:main` again and running `tofu apply`.

## What the next turn adds

- `infra/compose/.env` on this machine, from the values in `~/.env`, with the names the
  application expects (git-ignored).
- The Docker provider (`kreuzwerker/docker`) in the root module with
  `host = "ssh://root@neroka.bot:22"`: the stack (application and Watchtower) is deployed by
  a `docker_compose` resource over SSH. There is no SSH deploy step in GitHub Actions; the
  deploy workflow only builds and pushes the image.
- The Discord channel `ops`, created once with the bot token; its id goes into
  `infra/compose/.env` as `NEROKA_OPS_CHANNEL`. At every start the service posts
  `neroka <version> (<commit>) online` into `ops`.
- `.github/workflows/smoke.yml`: every hour and on demand it runs `infra/smoke/smoke.sh`,
  which finds or creates the channel `smoke`, posts a unique message through a webhook that
  exists only for that run, polls the channel until the bot has answered (90 seconds) and
  deletes the webhook in an `always` step. It needs only the repository secret
  `DISCORD_BOT_TOKEN`. `smoke` must be one of the channels in `NEROKA_CHANNELS`. By hand:
  `DISCORD_BOT_TOKEN=... infra/smoke/smoke.sh run`.
- Branch protection and auto-merge only once the service responds reliably.
