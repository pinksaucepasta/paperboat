#!/usr/bin/env python3
"""Tests for probe_http.py: nothing recorded carries a credential, and a failed step stays small."""
import json, os, sys, unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import probe_http  # noqa: E402

REF = "support_11111111-2222-4333-8444-555555555555"


class Redact(unittest.TestCase):
    def test_secrets_are_removed(self):
        for text in ["Authorization: Bearer SECRETVALUE1", "Cookie: a=SECRETVALUE1; b=SECRETVALUE2",
                     "set-cookie: sid=SECRETVALUE1", "Bearer SECRETVALUE1", '{"refresh_token": "SECRETVALUE1"}',
                     r'{\"client_secret\":\"SECRETVALUE1"}', "password=SECRETVALUE1&x=1", "?code=SECRETVALUE1",
                     "postgres://user:SECRETVALUE1@db/x", "https://a.test/cb?x=SECRETVALUE1", "token: SECRETVALUE1",
                     "eyJhbGciOiJIUzI1NiJ9.SECRETVALUE1.sig", "k " + "SECRETVALUE1" * 4]:
            with self.subTest(text=text):
                self.assertNotIn("SECRETVALUE", probe_http.redact(text))

    def test_what_traces_a_failure_stays(self):
        for text in [f"Support reference: {REF}.", f"ref={REF}", "machine unreachable", '{"code":"operation_failed"}',
                     "error code: route_not_found", "edge 10.0.0.1: 404"]:
            with self.subTest(text=text):
                self.assertEqual(probe_http.redact(text), text)

    def test_the_managed_env_value_is_removed(self):
        with patch.dict(os.environ, {"CANARY_ENV_VALUE": "fixture-value"}):
            self.assertNotIn("fixture-value", probe_http.redact("got fixture-value"))

    def test_headers_drop_credentials_and_location_queries(self):
        got = probe_http.headers_of("HTTP/1.1 100 Continue\r\n\r\nHTTP/2 302\r\nSet-Cookie: a=S1\r\nCookie: S2\r\n"
                                    "Authorization: S3\r\nX-Auth-Token: S4\r\nLocation: /cb?code=S5\r\n"
                                    f"X-Paperboat-Reference: {REF}\r\n\r\n")
        self.assertEqual(got, ["HTTP/2 302", "Location: /cb?[redacted]", f"X-Paperboat-Reference: {REF}"])


class Failed(unittest.TestCase):
    def test_only_the_first_and_last_failure_of_an_edge_keep_the_body(self):
        lines = [json.dumps({"utc": str(i), "edge": "e", "served_by": "e", "result": "404", "reference": "", "body": "b",
                             "headers": []}) for i in range(4)]
        step = probe_http.failed("preview", 3, "x", lines, True)
        self.assertEqual(["body" in e for e in step["evidence"]], [True, False, False, True])
        self.assertTrue(step["recovered"])


if __name__ == "__main__":
    unittest.main()
