#!/usr/bin/env bash
# Smoke test of the live Neroka instance, run hourly by .github/workflows/smoke.yml and by hand.
#
#   smoke.sh run      posts one unique message into the guild's `smoke` channel through a
#                     webhook that exists only for this run, then polls the channel until the
#                     bot has answered (TIMEOUT seconds, default 90).
#   smoke.sh cleanup  deletes the webhook that `run` recorded in SMOKE_WEBHOOK_FILE.
#
# Without SMOKE_WEBHOOK_FILE, `run` deletes the webhook itself before exiting.
# Reads DISCORD_BOT_TOKEN from the environment and never prints it.
# Exit codes: 0 answered, 1 no answer, 2 Discord API error.
set -euo pipefail

guild_id=${GUILD_ID:-1583232406943564019}
channel_name=${CHANNEL_NAME:-smoke}
bot_id=${BOT_USER_ID:-1477021077053112445}
timeout=${TIMEOUT:-90}
api=https://discord.com/api/v10

die() { echo "smoke: $*" >&2; exit 2; }
finish() {
  if [ -n "${hook_id:-}" ] && [ -z "${SMOKE_WEBHOOK_FILE:-}" ]; then webhook DELETE >/dev/null || true; fi
  rm -rf "$work"
}

work=$(mktemp -d)
trap finish EXIT
# The token travels in files, never on a command line.
auth="$work/auth"; printf 'Authorization: Bot %s\n' "${DISCORD_BOT_TOKEN:-}" > "$auth"; chmod 600 "$auth"

# api METHOD PATH [JSON]: prints the response body; waits out a rate limit, fails otherwise.
api() {
  local method=$1 path=$2 body=${3:-} code
  [ -n "${DISCORD_BOT_TOKEN:-}" ] || die "DISCORD_BOT_TOKEN is not set"
  for _ in 1 2 3; do
    code=$(curl -sS --max-time 20 -o "$work/body" -w '%{http_code}' -X "$method" \
      -H @"$auth" -H 'Content-Type: application/json' ${body:+--data-binary "$body"} "$api$path") || code=000
    [ "$code" != 429 ] || { sleep "$(jq -r '.retry_after // 1' "$work/body")"; continue; }
    break
  done
  [ "$code" -lt 300 ] || die "$method $path: HTTP $code $(jq -r '.message // ""' "$work/body" 2>/dev/null | head -c 120)"
  cat "$work/body"
}

# webhook METHOD [QUERY] [JSON]: HTTP status of the call to the webhook of this run, its
# token kept in a curl config file.
webhook() {
  local cfg="$work/webhook.cfg"
  printf 'url = "%s/webhooks/%s/%s%s"\n' "$api" "$hook_id" "$hook_token" "${2:-}" > "$cfg"
  curl -sS --max-time 20 -o "$work/body" -w '%{http_code}' -K "$cfg" -X "$1" \
    -H 'Content-Type: application/json' ${3:+--data-binary "$3"}
}

case "${1:-run}" in
run)
  channel_id=$(jq -r --arg name "$channel_name" \
    '[.[] | select(.type == 0 and .name == $name) | .id] | first // empty' \
    <<<"$(api GET "/guilds/$guild_id/channels")")
  [ -n "$channel_id" ] || channel_id=$(jq -r .id <<<"$(api POST "/guilds/$guild_id/channels" "{\"name\":\"$channel_name\",\"type\":0}")")

  hook=$(api POST "/channels/$channel_id/webhooks" "{\"name\":\"neroka-smoke-$(date +%s)\"}")
  hook_id=$(jq -r .id <<<"$hook"); hook_token=$(jq -r .token <<<"$hook")
  if [ -n "${SMOKE_WEBHOOK_FILE:-}" ]; then
    printf 'hook_id=%s\nhook_token=%s\n' "$hook_id" "$hook_token" > "$SMOKE_WEBHOOK_FILE"
  fi

  text="smoke check $(date -u +%Y-%m-%dT%H:%M:%SZ) $(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  code=$(webhook POST '?wait=true' "{\"content\":\"$text\"}")
  [ "$code" -lt 300 ] || die "post: HTTP $code $(jq -r '.message // ""' "$work/body" | head -c 120)"
  probe_id=$(jq -r .id "$work/body")

  # The answer is a later message (Discord ids grow with time) whose author is the bot.
  waited=0
  while :; do
    page=$(api GET "/channels/$channel_id/messages?limit=20")
    replies=$(jq --arg bot "$bot_id" --arg probe "$probe_id" '
      def newer_than($id): (length > ($id | length)) or ((length == ($id | length)) and . > $id);
      [.[] | select(.author.id == $bot and (.id | newer_than($probe)))] | length' <<<"$page")
    if [ "$replies" -gt 0 ]; then echo "answered after ${waited}s"; exit 0; fi
    [ "$waited" -lt "$timeout" ] || break
    sleep 3; waited=$((waited + 3))
  done

  state=$(jq -r --arg probe "$probe_id" '[.[-3:][] | "\(.timestamp) author=\(.author.id)\(
    if .webhook_id then " webhook" else "" end)\(if .id == $probe then " (probe)" else "" end)"] | join("; ")' <<<"$page")
  echo "no answer from bot $bot_id in channel $channel_id within ${waited}s; last messages: ${state:-none}" >&2
  exit 1
  ;;
cleanup)
  [ -n "${SMOKE_WEBHOOK_FILE:-}" ] && [ -f "$SMOKE_WEBHOOK_FILE" ] || exit 0
  hook_id=$(sed -n 's/^hook_id=//p' "$SMOKE_WEBHOOK_FILE")
  hook_token=$(sed -n 's/^hook_token=//p' "$SMOKE_WEBHOOK_FILE")
  [ -n "$hook_id" ] && [ -n "$hook_token" ] || exit 0
  webhook DELETE >/dev/null || { echo "smoke: could not delete the webhook" >&2; exit 1; }
  rm -f "$SMOKE_WEBHOOK_FILE"
  ;;
*)
  die "usage: smoke.sh [run|cleanup]"
  ;;
esac
