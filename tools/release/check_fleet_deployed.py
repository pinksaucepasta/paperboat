#!/usr/bin/env python3
"""Fails unless every public endpoint of the fleet reports the release's source commit.

  tools/release/check_fleet_deployed.py --release SHA [--fleet JSON | @FILE] [--attempts N] [--interval SECONDS]

Run by the publish run of .github/workflows/release.yml after tools/release/release.py has put the tag's build on the
server, every region's relay and edge, and the console. It reads only public, unauthenticated version endpoints, never
a host: a runner needs no access to ours. The fleet (default: the PAPERBOAT_FLEET environment variable, from the
repository variable of the same name) is a JSON list of {"name", "kind", "url"[, "insecure"]}:

  kind    path read                              commit read from
  server  /v1/server-version                     data.commit
  edge    /version (the infrastructure host)     commit
  relay   /version (the WSS port)                commit
  console /api/version                           commit

All endpoints are checked in every round; a round that finds any wrong or unreachable endpoint is repeated after
--interval seconds, up to --attempts rounds (default 12 x 30 s), because a node may still be restarting. Every
endpoint's state is printed in every round (a failure never hides another one); exit 0 only if the last round is
all green. "insecure": true skips certificate verification for an endpoint that serves a private certificate (the
commit is not a secret; this gate catches a forgotten node, it does not authenticate one)."""
import argparse, http.client, json, os, re, ssl, sys, time, urllib.error, urllib.request
from urllib.parse import urlsplit

PATHS = {"server": "/v1/server-version", "edge": "/version", "relay": "/version", "console": "/api/version"}
HEX40 = re.compile(r"[0-9a-f]{40}")


def parse_fleet(text):
    """The validated fleet: a non-empty list of endpoints with a known kind, an https origin and a unique name."""
    try:
        fleet = json.loads(text)
    except ValueError as error:
        raise SystemExit(f"the fleet is not JSON: {error}")
    if not isinstance(fleet, list) or not fleet:
        raise SystemExit("the fleet must be a non-empty JSON list")
    seen = set()
    for entry in fleet:
        if not isinstance(entry, dict) or set(entry) - {"name", "kind", "url", "insecure"}:
            raise SystemExit(f"bad fleet entry: {entry!r}")
        name, kind, url = entry.get("name"), entry.get("kind"), entry.get("url")
        if not isinstance(name, str) or not name or name in seen:
            raise SystemExit(f"fleet names must be unique non-empty strings: {name!r}")
        seen.add(name)
        if kind not in PATHS:
            raise SystemExit(f"{name}: kind must be one of {sorted(PATHS)}")
        parts = urlsplit(url) if isinstance(url, str) else None
        if not parts or parts.scheme != "https" or not parts.hostname or parts.username or parts.password or parts.query or parts.fragment or parts.path not in ("", "/"):
            raise SystemExit(f"{name}: url must be an https origin without credentials, path or query")
        if not isinstance(entry.get("insecure", False), bool):
            raise SystemExit(f"{name}: insecure must be a boolean")
    # A release that forgets a component must not pass: the three regions' relay and edge, the server and the console.
    kinds = [entry["kind"] for entry in fleet]
    for needed in PATHS:
        if needed not in kinds:
            raise SystemExit(f"the fleet names no {needed} endpoint")
    return fleet


def read_commit(entry, opener=urllib.request.urlopen):
    """(commit or None, message) of one endpoint."""
    url = entry["url"].rstrip("/") + PATHS[entry["kind"]]
    context = ssl._create_unverified_context() if entry.get("insecure") else None  # noqa: S323 (see the module doc)
    try:
        with opener(urllib.request.Request(url, headers={"Accept": "application/json", "User-Agent": "paperboat-fleet-check"}), timeout=15, context=context) as response:
            body = json.loads(response.read(65536))
    except (urllib.error.URLError, http.client.HTTPException, OSError, ValueError) as error:
        return None, f"unreachable or not JSON: {error}"
    data = body.get("data") if entry["kind"] == "server" and isinstance(body, dict) else body
    commit = data.get("commit") if isinstance(data, dict) else None
    if not isinstance(commit, str) or not HEX40.fullmatch(commit):
        return None, f"no 40-hex commit in the answer from {url}"
    return commit, url


def check(fleet, release, opener=urllib.request.urlopen):
    """(all green, one report line per endpoint)."""
    lines, green = [], True
    for entry in fleet:
        commit, detail = read_commit(entry, opener)
        ok = commit == release
        green &= ok
        lines.append(f"{'ok  ' if ok else 'FAIL'} {entry['name']:<14} {entry['kind']:<8} " + (f"{commit}" if commit else detail) + ("" if ok or not commit else f"  (want {release})"))
    return green, lines


def main(argv=None, opener=urllib.request.urlopen, sleep=time.sleep):
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--release", required=True, help="the 40-hex source commit of the release")
    parser.add_argument("--fleet", help="the fleet JSON, or @FILE; default: $PAPERBOAT_FLEET")
    parser.add_argument("--attempts", type=int, default=12)
    parser.add_argument("--interval", type=float, default=30)
    args = parser.parse_args(argv)
    if not HEX40.fullmatch(args.release):
        raise SystemExit("--release must be a 40-hex commit")
    text = args.fleet if args.fleet is not None else os.environ.get("PAPERBOAT_FLEET", "")
    if text.startswith("@"):
        text = open(text[1:]).read()
    if not text.strip():
        raise SystemExit("no fleet: set the repository variable PAPERBOAT_FLEET (see tools/release/check_fleet_deployed.py)")
    fleet = parse_fleet(text)
    for attempt in range(1, max(args.attempts, 1) + 1):
        green, lines = check(fleet, args.release, opener)
        print(f"round {attempt}/{args.attempts}: {'all endpoints report ' + args.release if green else 'not yet'}")
        print("\n".join("  " + line for line in lines), flush=True)
        if green:
            return 0
        if attempt < args.attempts:
            sleep(args.interval)
    print(f"the fleet does not report {args.release}: run tools/release/release.py for this tag, then dispatch the publish run again", file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
