import hashlib
import hmac
import json
import os
import re
import sys
import tempfile
import unittest
import urllib.error
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).parent))
import host_report as hr  # noqa: E402

KEY = "k" * 40


class PostTest(unittest.TestCase):
    def setUp(self):
        self.file = tempfile.NamedTemporaryFile("w")
        self.file.write(KEY + "\n")
        self.file.flush()
        self.addCleanup(self.file.close)

    def send(self, answer, url="https://status.example.test"):
        sent = []

        def open_(_, request, timeout):
            sent.append(request)
            if isinstance(answer, Exception):
                raise answer
            return type("Response", (), {"status": answer, "__enter__": lambda s: s, "__exit__": lambda *a: None})()
        with patch.object(hr.urllib.request.OpenerDirector, "open", open_):
            hr.post(url, self.file.name, "db", {"usage": {"memory": 1}})
        return sent

    def test_the_report_is_signed_over_its_name_its_time_and_its_body(self):
        request, = self.send(200)
        body = json.loads(request.data)
        self.assertEqual((request.full_url, body["host"], body["usage"]), ("https://status.example.test/api/report", "db", {"memory": 1}))
        want = hmac.new(KEY.encode(), f"db\n{body['ts']}\n".encode() + request.data, hashlib.sha256).hexdigest()
        self.assertEqual(request.get_header("X-status-signature"), want)

    def test_a_refusal_or_no_answer_says_so_without_the_key(self):
        for answer, said in ((urllib.error.HTTPError("https://x", 401, "no", {}, None), "HTTP 401"), (OSError("no route"), "no route")):
            with self.assertRaisesRegex(RuntimeError, said) as raised:
                self.send(answer)
            self.assertNotIn(KEY, str(raised.exception))

    def test_the_key_is_only_used_for_a_bare_https_origin(self):
        for url in ("http://status.example.test", "https://a@status.example.test", "https://status.example.test/x", "https://status.example.test?x"):
            with self.assertRaisesRegex(RuntimeError, "bare https"):
                self.send(AssertionError("must not send"), url)
        self.file.truncate(5)
        with self.assertRaisesRegex(RuntimeError, "32 characters"):
            self.send(AssertionError("must not send"))


class DeployTest(unittest.TestCase):
    def test_a_deploy_says_how_it_ended_and_a_lost_report_never_fails_it(self):
        cfg = {"status": {"url": "https://status.example.test", "key_file": "/k"}}
        with patch.object(hr, "post") as post, patch("sys.stderr"):
            hr.report_deploy(cfg, "kept", "w" * 300)
            self.assertEqual(post.call_args.args[2:], ("deploy", {"deploy": {"result": "kept", "what": "w" * 200, "reason": ""}}))
            post.side_effect = RuntimeError("HTTP 401")
            hr.report_deploy(cfg, "kept", "w")
            hr.report_deploy({}, "kept", "w")
            self.assertEqual(post.call_count, 2)


class UsageTest(unittest.TestCase):
    def test_cpu_is_the_change_since_the_last_reading(self):
        self.assertIsNone(hr.cpu_percent(None, (100, 50)))
        self.assertEqual(hr.cpu_percent((100, 50), (200, 100)), 50)
        self.assertIsNone(hr.cpu_percent((100, 50), (10, 5)))  # the host restarted

    def test_each_disk_counts_once(self):
        self.assertEqual(hr.mounts("\n".join([
            "30 1 8:1 /srv /var/lib/app rw - ext4 /dev/sda1 rw", "22 1 8:1 / / rw shared:1 - ext4 /dev/sda1 rw",
            "23 22 8:15 / /boot/efi rw - vfat /dev/sda15 rw", "24 22 0:5 / /proc rw - proc proc rw", "26 22 8:16 / /mnt/data rw - xfs /dev/sdb rw"])), ["/", "/mnt/data"])

    @unittest.skipUnless(sys.platform == "linux", "needs Linux")
    def test_this_machine_gives_what_the_worker_accepts(self):
        first, cpu = hr.usage(None)
        self.assertNotIn("cpu", first)
        for value in (first["memory"], first["files"], *first["disks"].values()):
            self.assertTrue(0 <= value <= 100)
        self.assertEqual(len(cpu), 2)


class LoopTest(unittest.TestCase):
    def run_minutes(self, name, minutes, backups):
        sent, naps = [], []

        def sleep(_):
            naps.append(1)
            if len(naps) == minutes:
                raise KeyboardInterrupt
        env = {"STATUS_URL": "https://status.example.test", "HOST_NAME": name, "KEY_FILE": "/k"}
        with patch.dict(os.environ, env), patch.object(hr, "usage", return_value=({"memory": 1}, (1, 1))), patch.object(hr, "backups", backups), \
                patch.object(hr, "post", lambda url, key, host, fields: sent.append(fields)), patch.object(hr.time, "sleep", sleep), self.assertRaises(KeyboardInterrupt):
            hr.main()
        return sent

    def test_only_the_database_reports_backups_and_every_five_minutes(self):
        sent = self.run_minutes("db", 6, lambda before: ({"last": 5, "problems": {}}, {}))
        self.assertEqual([i for i, fields in enumerate(sent) if "backup" in fields], [0, 5])
        self.assertFalse(any("backup" in fields for fields in self.run_minutes("server", 6, None)))

    def test_backups_that_cannot_be_read_do_not_stop_the_rest(self):
        def broken(before):
            raise ValueError("x")
        self.assertEqual(self.run_minutes("db", 1, broken), [{"usage": {"memory": 1}}])


class InstallTest(unittest.TestCase):
    def test_the_installer_names_the_command_the_check_runs(self):
        here = Path(__file__).parent
        command = "/usr/bin/pgbackrest --stanza=paperboat info --output=json"
        self.assertIn(f"NOPASSWD: {command}\"", (here / "host-report-install.sh").read_text())
        self.assertIn('"/usr/bin/pgbackrest", f"--stanza={STANZA}", "info", "--output=json"', (here / "backup_check.py").read_text())
        self.assertTrue(re.search(r'^STANZA = "paperboat"$', (here / "backup_check.py").read_text(), re.M))


if __name__ == "__main__":
    unittest.main()
