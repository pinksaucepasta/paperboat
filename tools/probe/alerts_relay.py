#!/usr/bin/env python3
"""Dev tooling, not a canary: sends two kinds of alert to the coordinator thread with `t3 thread send`, all new ones of a run in ONE message.
1. Canary alerts: GET <status origin>/api/alerts?after=<seq> (bearer ALERTS_TOKEN from a file). The node canaries post them to the status
   Worker (canary.py), so they survive this host being down.
2. "flaky test: <test>" issues (tools/flaky_issues.py: a test that failed and passed on retry) and "main is red: <workflow>" issues: test.yml (its `CI` job also fails when a CircleCI job did), nightly.yml and tuf-refresh.yml open one when a run on main fails (notify-main-red job) and close it when
   the workflow is green again; this lists the open ones of both kinds with `gh api` and sends each newly opened issue once (a green-again close is not an alert).
Run every minute by a user timer. Environment: ALERTS_URL (the .../api/alerts URL), ALERTS_TOKEN_FILE, CANARY_ALERT_THREAD, ALERTS_GH_REPO (owner/name;
unset = no issue check), ALERTS_RELAY_STATE (canary cursor file, default ~/.local/state/paperboat-alerts-relay/cursor; the issue cursor sits beside it).
Both cursors move only after the message was sent. With no canary cursor it starts at the newest alert instead of replaying history; with no issue
cursor it sends the red issues open now (main is red until someone fixes it)."""
import json, os, subprocess, sys, urllib.request
from pathlib import Path

CURSOR = Path(os.environ.get("ALERTS_RELAY_STATE", Path.home() / ".local/state/paperboat-alerts-relay/cursor"))
ISSUE_PREFIXES = ("main is red: ", "flaky test: ")  # CI opens the first when a workflow fails on main, tools/flaky_issues.py the second
SHOWN = 20  # lines in one message; the rest is counted in its head


def fetch(url, token, after):
    request = urllib.request.Request(f"{url}?after={after}&limit=100", headers={"authorization": f"Bearer {token}", "user-agent": "paperboat-alerts-relay/1"})
    with urllib.request.urlopen(request, timeout=15) as res:
        return json.loads(res.read())


def open_issues(repo):
    """The open issues of the repository (newest first, up to 100): `gh api` uses the host's own gh login."""
    out = subprocess.run(["gh", "api", f"repos/{repo}/issues?state=open&sort=created&direction=desc&per_page=100"], capture_output=True, text=True, timeout=30)
    if out.returncode != 0:
        raise RuntimeError(f"gh api exited {out.returncode}")
    return json.loads(out.stdout)


def line(alert):
    return f"canary alert from {alert['vantage']} ({alert['at']}): {alert['text']}"


def issue_line(issue):
    return f"{issue['title']}: {issue['html_url']}"


def canary_alerts(url, token):
    """(new alerts oldest first, newest seq or None, whether there was no cursor yet)."""
    try:
        after, fresh_start = int(CURSOR.read_text()), False
    except (OSError, ValueError):
        after, fresh_start = 0, True
    new = []
    while True:
        alerts = [a for a in fetch(url, token, after).get("alerts", []) if isinstance(a.get("seq"), int)]
        alerts.sort(key=lambda a: a["seq"])
        new += alerts
        if alerts:
            after = alerts[-1]["seq"]
        if len(alerts) < 100:
            return new, after, fresh_start


def new_red_issues(repo):
    """(issues newly opened since the cursor, oldest first; highest issue number seen)."""
    cursor_file = CURSOR.with_name("issues_cursor")
    try:
        seen = int(cursor_file.read_text())
    except (OSError, ValueError):
        seen = 0
    red = [i for i in open_issues(repo) if "pull_request" not in i and str(i.get("title", "")).startswith(ISSUE_PREFIXES) and isinstance(i.get("number"), int)]
    new = sorted((i for i in red if i["number"] > seen), key=lambda i: i["number"])
    return new, max([seen] + [i["number"] for i in new])


def write_cursor(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(str(value))


def run(url, token, thread, send=None, repo=None):
    """Sends everything new in ONE message per run (one wake for the reader, never a flood); returns how many alerts it carried.
    A cursor moves only after the send succeeded, so a failed send is retried by the next run."""
    send = send or (lambda text: subprocess.run(["t3", "thread", "send", thread, text], timeout=30, capture_output=True).returncode == 0)
    canary, after, fresh_start = canary_alerts(url, token)
    issues, seen = [], 0
    if repo:
        try:
            issues, seen = new_red_issues(repo)
        except (OSError, RuntimeError, ValueError, subprocess.SubprocessError) as err:  # the canary alerts still go out
            print(f"alerts relay: the main-red issue check failed: {err}", file=sys.stderr)
    carried = ([] if fresh_start else [line(a) for a in canary]) + [issue_line(i) for i in issues]
    if carried:
        head = f"{len(carried)} new alerts" + (f" (oldest {len(carried) - SHOWN} not shown)" if len(carried) > SHOWN else "")
        if not send(head + ":\n" + "\n".join(carried[-SHOWN:])):
            return 0
    if canary or fresh_start:
        write_cursor(CURSOR, after)
    if issues:
        write_cursor(CURSOR.with_name("issues_cursor"), seen)
    return len(carried)


def main():
    url, thread = os.environ["ALERTS_URL"], os.environ["CANARY_ALERT_THREAD"]
    token = Path(os.environ["ALERTS_TOKEN_FILE"]).read_text().strip()
    print(f"alerts relay: sent {run(url, token, thread, repo=os.environ.get('ALERTS_GH_REPO'))}")


if __name__ == "__main__":
    sys.exit(main())
