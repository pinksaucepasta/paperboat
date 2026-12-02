#!/usr/bin/env python3
"""Tests for canary_nodes.merge: the gate and the progress page see the three node canaries as one."""
import sys, unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import canary_nodes  # noqa: E402


def node(started, ok=True, red=False):
    steps = [{"step": "exec_b_to_a", "ok": ok, "seconds": 1}]
    return {"updated": started, "red": red, "red_since": "2026-12-02T10:00:00Z" if red else None,
            "last": {"started": started, "finished": started, "ok": ok, "steps": steps}}


class Merge(unittest.TestCase):
    def test_green_when_every_node_is_green_and_the_run_starts_with_the_oldest_node(self):
        m = canary_nodes.merge({"a": node("2026-12-02T11:00:00Z"), "b": node("2026-12-02T11:02:00Z"), "c": node("2026-12-02T11:01:00Z")})
        self.assertFalse(m["red"]); self.assertTrue(m["last"]["ok"])
        self.assertEqual((m["last"]["started"], m["updated"]), ("2026-12-02T11:00:00Z",) * 2)
        self.assertEqual([s["step"] for s in m["last"]["steps"]], ["a:exec_b_to_a", "b:exec_b_to_a", "c:exec_b_to_a"])

    def test_one_red_node_is_red_and_names_its_host(self):
        m = canary_nodes.merge({"a": node("2026-12-02T11:00:00Z"), "b": node("2026-12-02T11:00:00Z", ok=False, red=True)})
        self.assertTrue(m["red"]); self.assertFalse(m["last"]["ok"])
        self.assertEqual(m["red_since"], "2026-12-02T10:00:00Z")
        self.assertEqual([s["step"] for s in m["last"]["steps"] if not s["ok"]], ["b:exec_b_to_a"])

    def test_an_unreadable_node_is_red(self):
        m = canary_nodes.merge({"a": node("2026-12-02T11:00:00Z"), "b": None})
        self.assertTrue(m["red"]); self.assertFalse(m["last"]["ok"])
        self.assertEqual([s["step"] for s in m["last"]["steps"] if not s["ok"]], ["b:status"])


if __name__ == "__main__":
    unittest.main()
