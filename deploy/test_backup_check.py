import json
import subprocess
import sys
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import backup_check as bc  # noqa: E402

NOW = 1_800_000_000
H, D = 3600, 86400
GB = 2**30


def good(**over):
    """A healthy sample: archived a minute ago, 1 GiB of WAL on a 40 GiB disk, diff 5 h and full 3 days old."""
    s = {"failed_count": 0, "last_failed": None, "last_archived": NOW - 60, "stats_reset": 1, "wal_bytes": GB, "fs_bytes": 40 * GB,
         "now": NOW, "status": {"code": 0, "message": "ok"},
         "backups": [{"type": "full", "stop": NOW - 3 * D}, {"type": "diff", "stop": NOW - 5 * H}]}
    return {**s, **over}


class ProblemsTest(unittest.TestCase):
    def test_a_healthy_host_has_no_problem(self):
        self.assertEqual(bc.problems(good(), {"failed_count": 0, "stats_reset": 1}), {})

    def test_archiver_alerts(self):
        old = {"failed_count": 2, "stats_reset": 1}
        cases = {
            "never archived": (good(last_archived=None), "no WAL has been archived yet"),
            "stale": (good(last_archived=NOW - 61 * 60), "last WAL archived 1.0 h ago"),
            "last failure newer than last success": (good(last_failed=NOW - 30, failed_count=2, last_archived=NOW - 90), "failing since"),
            "failure with no success ever": (good(last_failed=NOW - 30, last_archived=None), "failing since"),
            "failed_count grew": (good(failed_count=5), "failed_count grew from 2 to 5"),
        }
        for name, (s, want) in cases.items():
            with self.subTest(name):
                self.assertIn(want, bc.problems(s, old)["backup_archiver"])

    def test_archiver_edges_pass(self):
        old = {"failed_count": 2, "stats_reset": 1}
        self.assertEqual(bc.problems(good(last_archived=NOW - 60 * 60), old), {})  # exactly at the bound
        self.assertEqual(bc.problems(good(failed_count=4), old), {})  # one growth short of the bound: a healed blip
        self.assertEqual(bc.problems(good(failed_count=2, last_failed=NOW - 600), old), {})  # an old failure, archived since
        self.assertEqual(bc.problems(good(failed_count=1, stats_reset=2), old), {})  # stats reset: lower count is not growth
        self.assertEqual(bc.problems(good(failed_count=9, stats_reset=2), old), {})  # nor is a bigger one after a reset
        self.assertEqual(bc.problems(good(failed_count=9), {}), {})  # no baseline yet

    def test_wal_size(self):
        self.assertEqual(bc.problems(good(wal_bytes=8 * GB), {}), {})  # exactly 20%
        self.assertIn("8.1 GiB, 20%", bc.problems(good(wal_bytes=int(8.1 * GB)), {})["backup_wal"])
        self.assertEqual(bc.problems(good(wal_bytes=GB, fs_bytes=0), {}), {})  # unknown disk size: nothing to compare

    def test_backup_freshness(self):
        full, diff = {"type": "full", "stop": NOW - 3 * D}, {"type": "diff", "stop": NOW - 5 * H}
        cases = {
            "info unhealthy": (good(status={"code": 2, "message": "no valid backups"}), "pgbackrest info: no valid backups"),
            "empty repo": (good(backups=[]), "no backup in the repository"),
            "diff and full too old": (good(backups=[{"type": "full", "stop": NOW - 9 * D}]), "newest backup is 216.0 h old"),
            "newest backup too old": (good(backups=[full, {"type": "diff", "stop": NOW - 30 * H - 1}]), "newest backup is 30.0 h old"),
            "full too old, diffs fresh": (good(backups=[{"type": "full", "stop": NOW - 8 * D - 1}, diff]), "newest full backup is 192.0 h old"),
            "no full at all": (good(backups=[diff]), "no full backup"),
        }
        for name, (s, want) in cases.items():
            with self.subTest(name):
                self.assertIn(want, bc.problems(s, {})["backup_fresh"])
        for name, backups in {"exactly at the bounds": [{"type": "full", "stop": NOW - 8 * D}, {"type": "diff", "stop": NOW - 30 * H}],
                              "fresh full only": [{"type": "full", "stop": NOW - 60}]}.items():
            with self.subTest(name):
                self.assertEqual(bc.problems(good(backups=backups), {}), {})

    def test_a_full_that_ran_late_is_still_fine_when_a_diff_is_fresh(self):
        s = good(backups=[{"type": "full", "stop": NOW - 7 * D - 5 * H}, {"type": "diff", "stop": NOW - 4 * H}])
        self.assertEqual(bc.problems(s, {}), {})


class SampleTest(unittest.TestCase):
    def sample(self, info):
        row = {"failed_count": 7, "last_failed": 1.0, "last_archived": 2.0, "stats_reset": 3.0, "data_dir": "/nonexistent/pg/main", "wal_bytes": 5}

        def run(cmd, **_):
            if cmd[0] == "psql":
                return subprocess.CompletedProcess(cmd, 0, json.dumps(row), "")
            if isinstance(info, Exception):
                raise info
            return subprocess.CompletedProcess(cmd, 0, json.dumps(info), "")
        with patch.object(bc.subprocess, "run", run), patch.object(bc.os, "statvfs", return_value=type("V", (), {"f_blocks": 10, "f_frsize": 4})()):
            return bc.sample()

    def test_a_dead_repository_still_returns_the_archiver_and_wal_numbers(self):
        s = self.sample(subprocess.CalledProcessError(1, "pgbackrest"))
        self.assertEqual((s["failed_count"], s["wal_bytes"], s["fs_bytes"], s["status"]["code"]), (7, 5, 40, 98))
        self.assertIn("pgbackrest info", bc.problems({**s, "now": 3.0}, {})["backup_fresh"])

    def test_info_json_is_reduced_to_type_and_stop_time(self):
        info = [{"status": {"code": 0, "message": "ok"}, "backup": [{"type": "diff", "label": "x", "timestamp": {"start": 1, "stop": 9}, "database": {"id": 1}}]}]
        self.assertEqual(self.sample(info)["backups"], [{"type": "diff", "stop": 9}])
        self.assertEqual(self.sample([])["status"]["code"], 99)  # no such stanza


if __name__ == "__main__":
    unittest.main()
