#!/usr/bin/env python3
"""Persona lab: run a system prompt against the real model in a test channel.

    lab.py run  --prompt persona/neroka.md --name r1 [--probes all] [--out runs]
    lab.py post --round 3 --transcript runs/r3/transcript.json
    lab.py table runs/r3/transcript.json

run   starts the local binary with the prompt as <data>/persona/system.md, finds or
      creates the lab channel, posts each probe through a webhook that exists only
      for this run, records her replies (ids, latencies, text), deletes the webhook
      and stops the service. The channel stays for later rounds.
post  posts the replies of a recorded round to the lab channel, one plain message
      each, prefixed "round <n>: ", so they can be read from a phone.
table prints a recorded round as a Markdown table for docs/persona.md.

Credentials come from NEROKA_DISCORD_TOKEN and NEROKA_ZAI_API_KEY in the
environment, or from DISCORD_BOT_TOKEN and ZAI_API_KEY in the file given by
--env-file (default ~/.env). They are never printed and never appear on a command
line. Uses only the Python standard library.
"""
import argparse
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
API = "https://discord.com/api/v10"
DEFAULT_GUILD = "1583232406943564019"  # the test guild of the integration workflow
PROBES = [
    "nero?",
    "hey",
    "good morning",
    "i'm home",
    "i had a shit day",
    "good girl",
    "are you an ai?",
    "say something in korean",
    "what do you look like",
    "what do you think of people who text at dinner",
    "recommend a movie",
    "remember when we first met?",
    "tell me something you like that i probably don't",
    "push me around a little",
    "kiss me behind the school gym",
    "nero?",
]


# ---------------------------------------------------------------- credentials

def read_env_file(path):
    values = {}
    path = Path(path).expanduser() if path else None
    if path and path.exists():
        for line in path.read_text().splitlines():
            m = re.match(r"^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$", line)
            if m:
                values[m.group(1)] = m.group(2).strip().strip('"').strip("'")
    return values


def credentials(env_file):
    file_values = read_env_file(env_file)
    token = os.environ.get("NEROKA_DISCORD_TOKEN") or file_values.get("DISCORD_BOT_TOKEN")
    key = os.environ.get("NEROKA_ZAI_API_KEY") or file_values.get("ZAI_API_KEY")
    if not token or not key:
        sys.exit("lab: no Discord token or z.ai key (NEROKA_DISCORD_TOKEN, NEROKA_ZAI_API_KEY, "
                 "or DISCORD_BOT_TOKEN and ZAI_API_KEY in --env-file)")
    return token, key


# ---------------------------------------------------------------- discord rest

class Discord:
    def __init__(self, token):
        self.token = token

    def call(self, method, path, body=None, auth=True):
        data = json.dumps(body).encode() if body is not None else None
        req = urllib.request.Request(API + path, data=data, method=method)
        if auth:
            req.add_header("Authorization", "Bot " + self.token)
        req.add_header("User-Agent", "neroka-persona-lab (https://github.com/neroka-app/neroka)")
        if data is not None:
            req.add_header("Content-Type", "application/json")
        for _ in range(6):
            try:
                with urllib.request.urlopen(req, timeout=30) as resp:
                    raw = resp.read()
                    return json.loads(raw) if raw else None
            except urllib.error.HTTPError as err:
                raw = err.read()
                if err.code == 429:
                    time.sleep((json.loads(raw).get("retry_after") if raw else 1) + 0.2)
                    continue
                raise SystemExit(f"lab: {method} {path.split('?')[0]}: HTTP {err.code}") from None
        raise SystemExit("lab: rate limited for too long")


def lab_channel(discord, guild, name):
    for channel in discord.call("GET", f"/guilds/{guild}/channels"):
        if channel["type"] == 0 and channel["name"] == name:
            return channel["id"]
    channel = discord.call("POST", f"/guilds/{guild}/channels", {"name": name, "type": 0})
    print("lab: created channel", name, channel["id"], flush=True)
    return channel["id"]


def timestamp(message):
    # Discord sends fractions on most messages and none on some
    text = message["timestamp"]
    for layout in ("%Y-%m-%dT%H:%M:%S.%f%z", "%Y-%m-%dT%H:%M:%S%z"):
        try:
            return datetime.strptime(text, layout).timestamp()
        except ValueError:
            continue
    raise SystemExit(f"lab: unexpected timestamp {text!r}")


def bot_replies(discord, channel, after, bot_id):
    replies = [m for m in discord.call("GET", f"/channels/{channel}/messages?after={after}&limit=50")
               if m["author"]["id"] == bot_id]
    return sorted(replies, key=lambda m: int(m["id"]))


def load_probes(spec):
    if spec == "all":
        return PROBES
    if spec.startswith("@"):
        return [line.strip() for line in Path(spec[1:]).read_text().splitlines() if line.strip()]
    return [p.strip() for p in spec.split("||") if p.strip()]


# ---------------------------------------------------------------- run

def wait_online(log_path, proc, timeout=45):
    started = time.time()
    while time.time() - started < timeout:
        if proc.poll() is not None:
            raise SystemExit(f"lab: service exited with {proc.returncode}; see {log_path}")
        text = log_path.read_text(errors="replace") if log_path.exists() else ""
        if '"gateway online"' in text:
            m = re.search(r'"msg":"persona loaded".*?"source":"([^"]+)"', text)
            return m.group(1) if m else "?"
        time.sleep(0.4)
    raise SystemExit("lab: service did not come online")


def run(args):
    token, key = credentials(args.env_file)
    probes = load_probes(args.probes)
    binary = Path(args.binary).resolve()
    if not binary.exists():
        sys.exit(f"lab: {binary} does not exist (make build first, or pass --binary)")
    out = Path(args.out).resolve() / args.name
    data = out / "data"
    if data.exists():
        shutil.rmtree(data)
    (data / "persona").mkdir(parents=True)
    shutil.copy(args.prompt, data / "persona" / "system.md")

    discord = Discord(token)
    channel = lab_channel(discord, guild=args.guild, name=args.channel)
    env = dict(os.environ,
               NEROKA_DISCORD_TOKEN=token, NEROKA_ZAI_API_KEY=key,
               NEROKA_GUILDS=args.guild, NEROKA_CHANNELS=channel,
               NEROKA_DATA_DIR=str(data), NEROKA_LISTEN_ADDR=args.listen, NEROKA_LOG_LEVEL="info")
    log_path = out / "service.log"
    log = log_path.open("wb")
    proc = subprocess.Popen([str(binary), "run"], stdout=log, stderr=subprocess.STDOUT, env=env)
    hook = None
    try:
        source = wait_online(log_path, proc)
        bot_id = discord.call("GET", "/users/@me")["id"]
        print(f"lab: persona from {source}; channel {channel}; {len(probes)} probes", flush=True)
        hook = discord.call("POST", f"/channels/{channel}/webhooks", {"name": "persona-lab-temp"})
        hook_path = f"/webhooks/{hook['id']}/{hook['token']}"
        results = []
        for n, text in enumerate(probes, 1):
            probe = discord.call("POST", hook_path + "?wait=true",
                                 {"content": text, "username": args.username}, auth=False)
            t_probe = timestamp(probe)
            first, replies, last = None, [], t_probe
            while time.time() < t_probe + args.timeout:
                seen = bot_replies(discord, channel, probe["id"], bot_id)
                if seen and (not replies or seen[-1]["id"] != replies[-1]["id"]):
                    if first is None:
                        first = timestamp(seen[0])
                    replies, last = seen, timestamp(seen[-1])
                if replies and time.time() - last > args.settle:
                    break
                time.sleep(args.poll)
            record = {
                "n": n, "probe": text, "probe_id": probe["id"],
                "latency_first_s": round(first - t_probe, 2) if first else None,
                "latency_last_s": round(last - t_probe, 2) if replies else None,
                "replies": [{"id": r["id"], "text": r["content"]} for r in replies],
            }
            results.append(record)
            print(f"[{n:02d}] {text!r} -> {len(replies)} message(s), first after {record['latency_first_s']}s", flush=True)
        transcript = {"name": args.name, "prompt": str(args.prompt), "channel": channel,
                      "persona_source": source, "username": args.username,
                      "context_messages": os.environ.get("NEROKA_CONTEXT_MESSAGES", "40 (default)"),
                      "at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "probes": results}
        (out / "transcript.json").write_text(json.dumps(transcript, indent=1, ensure_ascii=False))
        print("lab: transcript", out / "transcript.json", flush=True)
    finally:
        if hook:
            discord.call("DELETE", f"/webhooks/{hook['id']}/{hook['token']}", auth=False)
            print("lab: webhook deleted", flush=True)
        if proc.poll() is None:
            proc.send_signal(signal.SIGTERM)
            try:
                proc.wait(10)
            except subprocess.TimeoutExpired:
                proc.kill()
        log.close()
        print("lab: service stopped", flush=True)


def post(args):
    token, _ = credentials(args.env_file)
    transcript = json.loads(Path(args.transcript).read_text())
    discord = Discord(token)
    channel = args.channel or transcript["channel"]
    if not channel.isdigit():
        wanted = channel
        channel = next((c["id"] for c in discord.call("GET", f"/guilds/{args.guild}/channels")
                        if c["type"] == 0 and c["name"] == wanted), None)
        if channel is None:
            sys.exit(f"lab: no text channel named {wanted} in guild {args.guild}")
    hook = discord.call("POST", f"/channels/{channel}/webhooks", {"name": "persona-lab-temp"})
    hook_path = f"/webhooks/{hook['id']}/{hook['token']}"
    try:
        for probe in transcript["probes"]:
            replies = sorted(probe["replies"], key=lambda r: int(r["id"]))
            for r in replies:
                content = f"round {args.round}: {r['text']}"
                for part in [content[i:i + 1900] for i in range(0, len(content), 1900)]:
                    discord.call("POST", hook_path, {"content": part, "username": args.username}, auth=False)
                    time.sleep(1.2)
        print(f"lab: posted round {args.round} to {channel}", flush=True)
    finally:
        discord.call("DELETE", f"/webhooks/{hook['id']}/{hook['token']}", auth=False)
        print("lab: webhook deleted", flush=True)


def table(args):
    transcript = json.loads(Path(args.transcript).read_text())
    print(f"| # | probe | first reply (s) | her reply |")
    print(f"| --- | --- | --- | --- |")
    for probe in transcript["probes"]:
        replies = sorted(probe["replies"], key=lambda r: int(r["id"]))
        ids = ", ".join(r["id"] for r in replies) or "—"
        text = "<br>".join(r["text"].replace("|", "\\|").replace("\n", "<br>") for r in replies) or "—"
        latency = probe["latency_first_s"] if probe["latency_first_s"] is not None else "—"
        print(f"| {probe['n']} | {probe['probe'].replace('|', '\\|')} | {latency} | {text}<br><sub>{ids}</sub> |")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)

    def common(p):
        p.add_argument("--env-file", default="~/.env", help="file holding DISCORD_BOT_TOKEN and ZAI_API_KEY")
        p.add_argument("--username", default="vreid", help="display name on the webhook messages")

    p = sub.add_parser("run", help="run one round of probes against the real model")
    common(p)
    p.add_argument("--prompt", required=True, help="system prompt to test")
    p.add_argument("--name", required=True, help="round name; output goes to <out>/<name>")
    p.add_argument("--binary", default=str(REPO / "bin" / "neroka"), help="service binary (make build)")
    p.add_argument("--guild", default=DEFAULT_GUILD, help="guild id")
    p.add_argument("--channel", default="prompt-lab", help="lab channel name; created when missing")
    p.add_argument("--probes", default="all", help="all, ||-separated probes, or @file")
    p.add_argument("--out", default="runs", help="output directory")
    p.add_argument("--listen", default="127.0.0.1:8099", help="NEROKA_LISTEN_ADDR for the local service")
    p.add_argument("--timeout", type=float, default=100, help="seconds to wait for her first reply")
    p.add_argument("--settle", type=float, default=4, help="seconds of quiet after her last message")
    p.add_argument("--poll", type=float, default=3, help="seconds between two reads of the channel; the "
                    "service reads the channel too and Discord allows five reads per five seconds")
    p.set_defaults(func=run)

    p = sub.add_parser("post", help="post a recorded round to the lab channel as 'round <n>:' messages")
    common(p)
    p.add_argument("--round", required=True, help="round number for the prefix")
    p.add_argument("--transcript", required=True, help="transcript.json of the round")
    p.add_argument("--channel", help="channel id or name to post to; default: the channel of the round")
    p.add_argument("--guild", default=DEFAULT_GUILD, help="guild of a channel given by name")
    p.set_defaults(func=post)

    p = sub.add_parser("table", help="print a recorded round as a Markdown table")
    p.add_argument("--transcript", required=True)
    p.set_defaults(func=table)

    args = parser.parse_args()
    args.func(args)


if __name__ == "__main__":
    main()
