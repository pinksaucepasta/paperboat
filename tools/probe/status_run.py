#!/usr/bin/env python3
"""One status probe pass of a vantage point, posted to the status Worker: its checks, plus probe.sh steps. A host without a canary of its own
(database test host, staging) runs the steps in its config's "probe" block ({"env": {...}, "steps": "step names"}); a node runs the canary
(canary.py, its own loop) and posts the steps of the newest finished run in its state, so one post carries both. Run every minute (the
unit's EnvironmentFile or the container sets STATUS_PROBE_CONFIG)."""
import json, os, subprocess, sys, time
from datetime import datetime
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import canary, status_report  # noqa: E402


def probe_steps(block):
    env = {**os.environ, **block.get("env", {}), "PROBE_STEPS": block["steps"]}
    try:
        done = subprocess.run([str(HERE / "probe.sh")], capture_output=True, text=True, timeout=120, env=env)
        return canary.parse(done.stdout, done.returncode)
    except subprocess.TimeoutExpired:
        return [{"step": "probe", "ok": False, "seconds": 120, "error": "probe.sh did not finish in 120 seconds"}]


STEPS_FRESH = 120  # seconds a canary run counts as current: posted once a minute, a run is posted at most twice, so one failed run never reaches the Worker's three failures in a row


def canary_steps():
    """The steps of the newest finished access run in the canary state, or one failed step that says why there is none."""
    try:
        last = json.loads((canary.STATE / "status.json").read_text())["last"]
        age = time.time() - datetime.fromisoformat(last["finished"].replace("Z", "+00:00")).timestamp()
    except (OSError, ValueError, KeyError, TypeError):
        return [{"step": "probe", "ok": False, "seconds": 0, "error": "no access canary run has finished yet"}]
    if age > STEPS_FRESH:
        return [{"step": "probe", "ok": False, "seconds": 0, "error": f"no access canary run finished in the last {int(age)} s"}]
    return last["steps"] + canary.fresh_browser_steps()  # the browser canary's newest run keeps the units it feeds (Temporary tunnels) fresh


def main():
    cfg = status_report.load_config()
    if not cfg:
        sys.exit("STATUS_PROBE_CONFIG is not set")
    steps = probe_steps(cfg["probe"]) if cfg.get("probe") else canary_steps() if cfg.get("steps") else []
    for step in steps:  # this host keeps no canary state: the unit's journal is the failure record, evidence included
        if not step["ok"]:
            print(json.dumps(step), file=sys.stderr)
    status_report.report(cfg, status_report.step_results(steps, cfg.get("steps", {})))


if __name__ == "__main__":
    main()
