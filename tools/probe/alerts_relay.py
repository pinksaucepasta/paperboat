#!/usr/bin/env python3
"""Dev tooling, not a canary: pulls the canary alerts the status Worker stored (GET <status origin>/api/alerts?after=<seq>, bearer ALERTS_TOKEN
from a file) and sends each new one to the coordinator thread with `t3 thread send`. The node canaries post their alerts to the Worker
(canary.py), so they survive this host being down; this only delivers them to the thread. Run every minute by a user timer.
Environment: ALERTS_URL (the .../api/alerts URL), ALERTS_TOKEN_FILE, CANARY_ALERT_THREAD, ALERTS_RELAY_STATE (cursor file, default
~/.local/state/paperboat-alerts-relay/cursor). A line is sent once: the cursor moves only past lines that were sent."""
import json, os, subprocess, sys, urllib.request
from pathlib import Path

CURSOR = Path(os.environ.get("ALERTS_RELAY_STATE", Path.home() / ".local/state/paperboat-alerts-relay/cursor"))


def fetch(url, token, after):
    request = urllib.request.Request(f"{url}?after={after}&limit=100", headers={"authorization": f"Bearer {token}", "user-agent": "paperboat-alerts-relay/1"})
    with urllib.request.urlopen(request, timeout=15) as res:
        return json.loads(res.read())


def line(alert):
    return f"canary alert from {alert['vantage']} ({alert['at']}): {alert['text']}"


def run(url, token, thread, send=None):
    """Sends the new alerts in order; returns how many. The cursor is written after every sent line, so a failed send is retried next run."""
    send = send or (lambda text: subprocess.run(["t3", "thread", "send", thread, text], timeout=30, capture_output=True).returncode == 0)
    try:
        after = int(CURSOR.read_text())
    except (OSError, ValueError):
        after = 0
    sent = 0
    while True:
        answer = fetch(url, token, after)
        alerts = [a for a in answer.get("alerts", []) if isinstance(a.get("seq"), int)]
        for alert in sorted(alerts, key=lambda a: a["seq"]):
            if not send(line(alert)):
                return sent
            after = alert["seq"]
            CURSOR.parent.mkdir(parents=True, exist_ok=True)
            CURSOR.write_text(str(after))
            sent += 1
        if len(alerts) < 100:
            return sent


def main():
    url, thread = os.environ["ALERTS_URL"], os.environ["CANARY_ALERT_THREAD"]
    token = Path(os.environ["ALERTS_TOKEN_FILE"]).read_text().strip()
    print(f"alerts relay: sent {run(url, token, thread)}")


if __name__ == "__main__":
    sys.exit(main())
