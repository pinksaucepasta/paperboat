#!/usr/bin/env python3
"""Tests for status_run.canary_steps: a node posts the steps of the newest finished access run, or one failed step that says why not."""
import json, sys, tempfile, unittest
from datetime import datetime, timedelta, timezone
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import canary, status_run  # noqa: E402


class CanarySteps(unittest.TestCase):
    def state(self, finished_ago):
        tmp = tempfile.TemporaryDirectory(); self.addCleanup(tmp.cleanup)
        patcher = patch.object(canary, "STATE", Path(tmp.name)); patcher.start(); self.addCleanup(patcher.stop)
        if finished_ago is not None:
            at = (datetime.now(timezone.utc) - timedelta(seconds=finished_ago)).strftime("%Y-%m-%dT%H:%M:%SZ")
            (Path(tmp.name) / "status.json").write_text(json.dumps({"last": {"finished": at, "steps": [{"step": "exec_b_to_a", "ok": True}]}}))

    def test_a_fresh_run_is_posted_as_it_is(self):
        self.state(100)
        self.assertEqual(status_run.canary_steps(), [{"step": "exec_b_to_a", "ok": True}])

    def test_a_stale_or_missing_run_is_one_failed_step_with_the_reason(self):
        self.state(400)
        [step] = status_run.canary_steps()
        self.assertFalse(step["ok"]); self.assertIn("no access canary run finished", step["error"])
        self.state(None)
        self.assertIn("no access canary run has finished", status_run.canary_steps()[0]["error"])

    def test_one_run_is_posted_at_most_twice_at_the_one_minute_cadence(self):
        self.state(119)
        self.assertTrue(status_run.canary_steps()[0]["ok"])
        self.state(121)  # a third post of the same run would make three failures in a row for the Worker
        self.assertFalse(status_run.canary_steps()[0]["ok"])

    def test_the_browser_canarys_fresh_steps_ride_with_the_access_steps(self):
        self.state(100)
        browser = tempfile.TemporaryDirectory(); self.addCleanup(browser.cleanup)
        started = (datetime.now(timezone.utc) - timedelta(minutes=2)).strftime("%Y-%m-%dT%H:%M:%SZ")
        (Path(browser.name) / "status.json").write_text(json.dumps({"browser_last": {"started": started, "steps": [{"step": "browser_status_temporary", "ok": True}]}}))
        with patch.dict("os.environ", {"BROWSER_CANARY_STATE": browser.name}):
            self.assertEqual([s["step"] for s in status_run.canary_steps()], ["exec_b_to_a", "browser_status_temporary"])


if __name__ == "__main__":
    unittest.main()
