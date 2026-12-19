# Neroka infrastructure

Everything the service runs on, as code: one UpCloud Starter server (Debian 13 with Docker
Engine, the Compose plugin and unattended-upgrades, prepared for the Compose stack in
`compose/`) and one Cloudflare DNS record, the apex `neroka.bot`, pointing at it.

## Files

| File | Purpose |
| --- | --- |
| `versions.tf` | OpenTofu and the pinned providers (`UpCloudLtd/upcloud`, `cloudflare/cloudflare`) |
| `variables.tf` | Zone, plan, hostname, template, public SSH key, DNS zone (`neroka.bot`) |
| `main.tf` | The server: one public IPv4, the smallest system storage the template allows, root login by SSH key only |
| `cloudinit.yaml` | User data applied on the first boot |
| `cloudflare.tf` | A record at the zone apex, `neroka.bot`, DNS only |
| `outputs.tf` | `public_ipv4`, `hostname`, `ssh_command` |
| `compose/` | The Compose stack and the template of its environment file |
| `smoke/smoke.sh` | Smoke test of the live instance through Discord (hourly workflow) |
| `../docs/ops.md` | Day-to-day operations |

## Usage

Requirements: OpenTofu 1.8 or newer (`brew install opentofu`) and the credentials as
environment variables:

```sh
export UPCLOUD_TOKEN=...         # UpCloud bearer token
export CLOUDFLARE_API_TOKEN=...  # token allowed to read the zone and edit its DNS records
```

They belong nowhere else: not in a `.tf` or `.tfvars` file and not on a command line. With the
values in `~/.env`:

```sh
set -a; . ~/.env; set +a; export UPCLOUD_TOKEN="$UPCLOUD_API_TOKEN"
```

```sh
cd infra
tofu init
tofu plan -out=tfplan
tofu apply tfplan
tofu output ssh_command
```

## Scaling

The plan is the one variable to change, in `variables.tf` or on the command line:

```sh
tofu apply -var=plan=STARTER-1xCPU-2GB
```

UpCloud resizes the running server in place; it restarts when CPU or memory change, so the
service is down for a minute. Storage is not resized: the system disk keeps the size of the
template (10 GB), which every Starter plan includes. Larger plans: `STARTER-2xCPU-2GB`,
`STARTER-2xCPU-4GB`, `STARTER-4xCPU-8GB` and so on (all listed at
<https://upcloud.com/pricing/>); the `plan` variable accepts Starter plans only.

## State

The state is local: `infra/terraform.tfstate`, ignored by Git.

- Not shared: apply from one machine at a time.
- Backup: after every apply, copy the state to `$HOME/neroka-working-set/infra/` on the
  administrator's machine (directory mode 0700):
  `tofu state pull > "$HOME/neroka-working-set/infra/terraform.tfstate"`.
- On another machine: copy the backup to `infra/terraform.tfstate`, run `tofu init`, and
  `tofu plan` reports no changes.
- The state holds no secrets: the tokens come from the environment and are never stored, the
  root login is by SSH key only (no password is generated), and the user data is public.

## Changing the user data

UpCloud cannot change the user data of an existing server, so a change to `cloudinit.yaml`
replaces the server (new IPv4 address unless an idle one is reused; the DNS record follows
automatically). Anything stored on the server is lost with it.
