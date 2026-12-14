"""probe.sh's console_reads, run on a canary machine (stdlib and curl; probe.sh copies it there): every GET the
console's dashboard cards load (console/lib/server/prefetch.ts, components/usage-limits.tsx), with this machine's own
sign-in. Each has 5 s and must answer 2xx with a body. All run at once, as the dashboard loads them, and every failure
is reported. /v1/announcements is not here: it accepts only a browser session.

The access token goes to curl on its stdin, only to the server that issued it, and is never printed. Redirects are not
followed. Answers are discarded: only status, size and support reference are read.
"""
import concurrent.futures
import datetime
import glob
import json
import os
import re
import subprocess
import sys
import tempfile
import urllib.parse

LIMIT = 5


def paths(now):
    stamp = "%Y-%m-%dT%H:%M:%SZ"
    usage = urllib.parse.urlencode({"start": (now - datetime.timedelta(days=30)).strftime(stamp),
                                    "end": now.strftime(stamp), "limit": 200, "workspace": "personal"})
    return ["/v1/me", "/v1/workspaces", "/v1/client-configuration",
            "/v1/billing/workspaces/personal", "/v1/billing/workspaces/personal/products",
            "/v1/machines?workspace=personal&limit=50", "/v1/machines/overview?workspace=personal",
            "/v1/machines/summary?workspace=personal", "/v1/usage?" + usage]


def credential():
    """The server this machine is signed in to, and its access token, from the CLI's file credential store.
    The one-service pb keeps it under the system state's user/config (statedir.ConfigDir) and names the profile
    directory in credentials-location.json there; no pb command prints that, so the file is read as pb writes it
    (cli/internal/config/auth.go publishCredentialLocation). User mode keeps it under ~/.config/paperboat."""
    system = os.environ.get("PROBE_PB_CONFIG_DIR") or "/var/lib/paperboat/user/config"
    user = os.path.join(os.environ.get("XDG_CONFIG_HOME") or os.path.expanduser("~/.config"), "paperboat")
    directory = None
    for config in (system, user):
        try:
            with open(os.path.join(config, "credentials-location.json")) as location:
                directory = json.load(location)["profile_dir"]
            break
        except FileNotFoundError:
            continue
    directory = directory or os.path.join(user, "credentials")
    profiles = []
    for path in glob.glob(os.path.join(directory, "profiles", "*.json")):
        with open(path) as profile:
            profiles.append(json.load(profile))
    if not profiles:
        sys.exit("this machine has no sign-in profile")
    profile = max(profiles, key=lambda item: item.get("updated_at", ""))
    try:
        with open(os.path.join(directory, "secrets", profile["access_secret_ref"] + ".secret")) as secret:
            token = secret.read().strip()
    except OSError:
        sys.exit("the access token is not in the file credential store")
    issuer = profile["issuer"].rstrip("/")
    address = urllib.parse.urlsplit(issuer)
    if address.scheme != "https" and address.hostname not in ("127.0.0.1", "localhost"):
        sys.exit("the sign-in's server is not HTTPS")
    if not re.fullmatch(r"[A-Za-z0-9._~+/=-]+", token):
        sys.exit("the stored access token is not a bearer token")
    return issuer, token


def read(issuer, token, path):
    """"" when the GET passed, else one line naming the route and what happened."""
    route = "GET " + path.partition("?")[0]
    with tempfile.TemporaryDirectory() as scratch:
        headers = os.path.join(scratch, "headers")
        done = subprocess.run(
            ["curl", "-q", "-sS", "--max-time", str(LIMIT), "--config", "-", "--dump-header", headers,
             "--output", os.devnull, "--write-out", "%{http_code} %{size_download}", issuer + path],
            input='header = "Authorization: Bearer %s"\n' % token, capture_output=True, text=True)
        reference = ""
        if os.path.exists(headers):
            with open(headers, errors="replace") as received:
                found = re.search(r"(?im)^support-reference:\s*(support_[0-9a-f-]{36})\s*$", received.read())
            reference = " ref=" + found.group(1) if found else ""
    if done.returncode == 28:
        return "%s: timed out after %d s%s" % (route, LIMIT, reference)
    if done.returncode != 0:
        return "%s: request failed (curl exit %d)" % (route, done.returncode)
    status, size = done.stdout.split()
    if not status.startswith("2"):
        return "%s: HTTP %s%s" % (route, status, reference)
    if int(float(size)) == 0:
        return "%s: HTTP %s with an empty body%s" % (route, status, reference)
    return ""


def main():
    issuer, token = credential()
    wanted = paths(datetime.datetime.now(datetime.timezone.utc))
    with concurrent.futures.ThreadPoolExecutor(len(wanted)) as pool:
        failures = [line for line in pool.map(lambda path: read(issuer, token, path), wanted) if line]
    if failures:
        sys.exit("; ".join(failures))


main()
