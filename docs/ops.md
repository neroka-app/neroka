# Operations

## Layout

- Repository: `infra/` is the OpenTofu root module (server, DNS record) and holds `compose/`,
  the Docker Compose stack with the template of its environment file. `infra/README.md`
  explains the module; this page is the short guide for day-to-day work.
- Server: `bot.neroka.bot`, one UpCloud Starter server on Debian 13. `/opt/neroka` (mode
  0750, root) is the stack's directory and `/opt/neroka/data` the application's data.

## Reaching the server

```sh
cd infra && tofu output ssh_command   # ssh root@<IPv4>, key ~/.ssh/id_ed25519
```

Password login is disabled; only the public key in `infra/variables.tf` is authorised.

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
- The Docker provider (`kreuzwerker/docker`) in the root module: the stack (application and
  Watchtower) is deployed by a `docker_compose` resource over SSH. There is no SSH deploy
  step in GitHub Actions; the deploy workflow only builds and pushes the image.
- Discord channels `ops` and `smoke`, and a webhook in `smoke` (repository secret
  `SMOKE_WEBHOOK_URL`; the channel ids as repository variables `OPS_CHANNEL_ID` and
  `SMOKE_CHANNEL_ID`). At every start the service posts `neroka <version> (<commit>) online`
  into `ops`.
- `.github/workflows/smoke.yml`: every hour and on demand it posts a message through the
  webhook and waits up to 90 seconds for the bot's answer.
- Branch protection and auto-merge only once the service responds reliably.
