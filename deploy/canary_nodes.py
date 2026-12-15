"""The production canaries live on the probe device (tools/probe/device): one controller per host listed (one today). The deploy gate and the
progress page read all of them over ssh and see one status: red when any is red, and a run counts as started only when every host's
last run started. Hosts are ssh targets (root on the probe host); the controller is the container pb-canary, its state /var/lib/paperboat-probe/canary."""
import json, subprocess
from concurrent.futures import ThreadPoolExecutor

STATE = "/var/lib/paperboat-probe/canary"
BROWSER_STATE = "/var/lib/paperboat-probe/browser-canary"  # only the nodes that run a browser canary have it
RUN = "docker exec pb-canary /opt/probe/with-edges.sh python3 /opt/probe/canary.py"  # with-edges.sh: CANARY_EDGES from the Worker's node list, as the controller's own loop


def ssh(host, command, timeout):
    try:
        done = subprocess.run(["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", host, command],
                              capture_output=True, text=True, timeout=timeout)
        return done.stdout if done.returncode == 0 else ""
    except (OSError, subprocess.TimeoutExpired):
        return ""


def read(host, state=STATE):
    try:
        return json.loads(ssh(host, f"cat {state}/status.json", 30))
    except ValueError:
        return None


def merge(statuses, browsers=()):
    """One status in the shape of a single canary's: {"updated", "red", "red_since", "last": {started, finished, ok, steps}}.
    A node with no readable status is red. Its step names carry the host."""
    runs = {host: (s or {}).get("last") or {} for host, s in statuses.items()}
    steps = [{**step, "step": f"{host}:{step['step']}"} for host, run in runs.items() for step in run.get("steps", [])]
    missing = [{"step": f"{host}:status", "ok": False, "seconds": 0, "error": "no canary status could be read"}
               for host, s in statuses.items() if not s]
    since = [s["red_since"] for s in statuses.values() if s and s.get("red_since")]
    return {"updated": min((s.get("updated") or "" for s in statuses.values() if s), default=""),
            "red": any(not s or s.get("red") is not False for s in statuses.values()),
            "red_since": min(since, default=None),
            "browser_red": any(b and b.get("browser_red") for b in browsers),
            "consecutive_failures": {f"{h}:{n}": c for h, b in zip(statuses, browsers) if b for n, c in b.get("consecutive_failures", {}).items() if n.startswith("browser")},
            "last": {"started": min((r.get("started", "") for r in runs.values()), default=""),
                     "finished": max((r.get("finished", "") for r in runs.values()), default=""),
                     "ok": bool(runs) and all(r.get("ok") is True for r in runs.values()), "steps": steps + missing}}


def status(hosts):
    with ThreadPoolExecutor(len(hosts)) as pool:
        return merge(dict(zip(hosts, pool.map(read, hosts))), list(pool.map(lambda h: read(h, BROWSER_STATE), hosts)))


def run_all(hosts):
    """One run on every node at once (about 100 s with the WebSocket holds), then the merged status."""
    with ThreadPoolExecutor(len(hosts)) as pool:
        list(pool.map(lambda h: ssh(h, RUN, 420), hosts))
    return status(hosts)


def history(hosts, limit=60):
    """The newest runs of all nodes, oldest first, each marked with its host."""
    def one(host):
        out = ssh(host, f"tail -n {int(limit)} {STATE}/history.jsonl", 30)
        return [{**json.loads(line), "host": host} for line in out.splitlines() if line.startswith("{")]
    with ThreadPoolExecutor(len(hosts)) as pool:
        runs = [r for rows in pool.map(one, hosts) for r in rows]
    return sorted(runs, key=lambda r: r.get("started", ""))[-limit:]
