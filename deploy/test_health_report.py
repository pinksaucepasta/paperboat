"""push() posts a report with the write-only bearer token to the operations route; without configuration it sends nothing, the
token only goes to an https origin and never follows a redirect, and a failure never raises."""
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).parent))
import health_report  # noqa: E402


class Response:
    status = 200

    def __enter__(self):
        return self

    def __exit__(self, *a):
        return False


class PushTest(unittest.TestCase):
    def env(self, d, url="https://api.example.test/", token="secret-token-secret-token-secret-token\n"):
        token_file = Path(d) / "token"
        token_file.write_text(token)
        return {"PAPERBOAT_HEALTH_REPORT_URL": url, "PAPERBOAT_HEALTH_REPORT_TOKEN_FILE": str(token_file)}

    def test_one_request_with_the_bearer_token(self):
        sent = []
        with tempfile.TemporaryDirectory() as d, mock.patch.dict(os.environ, self.env(d), clear=True), \
                mock.patch.object(health_report.urllib.request.OpenerDirector, "open", lambda self, r, timeout: sent.append(r) or Response()):
            self.assertIsNone(health_report.push("deploy", {"rolled_back": True}))
        (request,) = sent
        self.assertEqual(request.full_url, "https://api.example.test/v1/operations/host-health/reports")
        self.assertEqual(json.loads(request.data), {"source": "deploy", "payload": {"rolled_back": True}})
        self.assertEqual(request.get_header("Authorization"), "Bearer secret-token-secret-token-secret-token")

    def test_a_refusal_is_returned_not_raised(self):
        def refuse(self, request, timeout):
            raise health_report.urllib.error.HTTPError(request.full_url, 401, "no", {}, None)
        with tempfile.TemporaryDirectory() as d, mock.patch.dict(os.environ, self.env(d), clear=True), \
                mock.patch.object(health_report.urllib.request.OpenerDirector, "open", refuse):
            self.assertEqual(health_report.push("hosts", {}), "host health report refused (HTTP 401)")

    def test_off_without_config_and_never_raises(self):
        with mock.patch.dict(os.environ, {}, clear=True), mock.patch.object(health_report, "send") as send:
            self.assertIsNone(health_report.push("hosts", {}))
        send.assert_not_called()
        env = {"PAPERBOAT_HEALTH_REPORT_URL": "https://127.0.0.1:1", "PAPERBOAT_HEALTH_REPORT_TOKEN_FILE": "/nonexistent"}
        with mock.patch.dict(os.environ, env, clear=True):
            self.assertIn("nonexistent", health_report.push("hosts", {}))

    def test_the_token_never_goes_to_a_plaintext_origin_or_an_empty_file(self):
        with tempfile.TemporaryDirectory() as d:
            with mock.patch.dict(os.environ, self.env(d, url="http://api.example.test"), clear=True), \
                    mock.patch.object(health_report.urllib.request.OpenerDirector, "open", side_effect=AssertionError("must not send")):
                self.assertIn("https://", health_report.push("hosts", {}))
            for bad in ("\n", "short", "two\nlines-two-lines-two-lines-two-lines-xx", "has space has space has space has space"):
                with mock.patch.dict(os.environ, self.env(d, token=bad), clear=True), \
                        mock.patch.object(health_report.urllib.request.OpenerDirector, "open", side_effect=AssertionError("must not send")):
                    error = health_report.push("hosts", {})
                    self.assertIn("one token", error)
                    self.assertNotIn("lines-two", error)  # the file's content is never echoed
            for bad_url in ("https://user@api.example.test", "https://api.example.test/path", "https://api.example.test/?x=1"):
                with mock.patch.dict(os.environ, self.env(d, url=bad_url), clear=True), \
                        mock.patch.object(health_report.urllib.request.OpenerDirector, "open", side_effect=AssertionError("must not send")):
                    self.assertIn("bare https", health_report.push("hosts", {}))

    def test_a_redirect_is_not_followed(self):
        self.assertIsNone(health_report.NoRedirect().redirect_request(None, None, 302, "", {}, "https://elsewhere.example.test/"))


if __name__ == "__main__":
    unittest.main()
