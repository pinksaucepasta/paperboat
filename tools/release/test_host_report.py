"""host_report.py: what a deploy posts, and how it is signed.
Run: python3 tools/release/test_host_report.py"""
import hashlib
import hmac
import json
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
            hr.post(url, self.file.name, "deploy", {"deploy": {"result": "kept"}})
        return sent

    def test_the_report_is_signed_over_its_name_its_time_and_its_body(self):
        request, = self.send(200)
        body = json.loads(request.data)
        self.assertEqual((request.full_url, body["host"], body["deploy"]), ("https://status.example.test/api/report", "deploy", {"result": "kept"}))
        want = hmac.new(KEY.encode(), f"deploy\n{body['ts']}\n".encode() + request.data, hashlib.sha256).hexdigest()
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


if __name__ == "__main__":
    unittest.main()
