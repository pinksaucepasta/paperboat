#!/usr/bin/env python3
"""Tests for alerts_relay.run: each alert is sent once and in order; a failed send keeps the cursor for the next run."""
import sys, tempfile, unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import alerts_relay  # noqa: E402


def alert(seq, text="canary RED: x"):
    return {"seq": seq, "vantage": "region:eu", "id": f"id{seq}", "kind": "red", "step": "x", "text": text, "at": "2026-12-02T11:00:00Z", "received": 1}


class Relay(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(); self.addCleanup(tmp.cleanup)
        p = patch.object(alerts_relay, "CURSOR", Path(tmp.name) / "state" / "cursor"); p.start(); self.addCleanup(p.stop)

    def test_sends_new_alerts_once_in_order(self):
        sent, calls = [], []
        def fetch(url, token, after):
            calls.append(after)
            return {"alerts": [alert(s) for s in (2, 1, 3) if s > after]}
        with patch.object(alerts_relay, "fetch", fetch):
            self.assertEqual(alerts_relay.run("u", "t", "th", lambda t: sent.append(t) or True), 3)
            self.assertEqual(alerts_relay.run("u", "t", "th", lambda t: sent.append(t) or True), 0)
        self.assertEqual(len(sent), 3)
        self.assertIn("region:eu", sent[0])
        self.assertEqual(alerts_relay.CURSOR.read_text(), "3")

    def test_a_failed_send_is_retried_without_losing_the_rest(self):
        outcomes = iter([True, False])
        sent = []
        with patch.object(alerts_relay, "fetch", lambda u, t, after: {"alerts": [alert(s) for s in (1, 2) if s > after]}):
            self.assertEqual(alerts_relay.run("u", "t", "th", lambda t: next(outcomes)), 1)
            self.assertEqual(alerts_relay.CURSOR.read_text(), "1")
            self.assertEqual(alerts_relay.run("u", "t", "th", lambda t: sent.append(t) or True), 1)
        self.assertEqual(alerts_relay.CURSOR.read_text(), "2")


if __name__ == "__main__":
    unittest.main()
