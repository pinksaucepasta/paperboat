#!/usr/bin/env python3
"""Tests for probe_http.py: nothing recorded carries a credential, and a failed step stays small."""
import json, os, sys, threading, unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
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


class Fetch(unittest.TestCase):
    """A 404 page made by another node than the one dialed (an edge forwards a visitor to the node holding the name)."""

    @staticmethod
    def server(node, ref):
        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(404)
                self.send_header("X-Paperboat-Edge-Node", node)
                self.send_header("X-Paperboat-Reference", ref)
                self.end_headers()
                self.wfile.write(b"Page not found")

            def log_message(self, *args):
                pass

        httpd = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=httpd.serve_forever, daemon=True).start()
        return httpd

    def test_evidence_names_the_node_that_answered_next_to_the_dialed_address_from_one_exchange(self):
        refs = {"india-mumbai-1": "support_aaaaaaaa-2222-4333-8444-555555555555",
                "eu-1": "support_bbbbbbbb-2222-4333-8444-555555555555"}
        servers = {n: self.server(n, r) for n, r in refs.items()}
        self.addCleanup(lambda: [s.shutdown() for s in servers.values()])
        got = {}

        def run(node, n):  # concurrent fetches dial the same address; each must report only its own exchange
            url = f"http://probe.test:{servers[node].server_address[1]}"
            got[node, n] = probe_http.fetch("127.0.0.1", url, "marker")

        threads = [threading.Thread(target=run, args=(node, n)) for node in refs for n in range(8)]
        [t.start() for t in threads]
        [t.join() for t in threads]
        self.assertEqual(len(got), 16)
        for (node, _), e in got.items():
            self.assertEqual((e["edge"], e["node"], e["reference"]), ("127.0.0.1", node, refs[node]))
            self.assertIn(f"X-Paperboat-Edge-Node: {node}", e["headers"])


class Failed(unittest.TestCase):
    def test_only_the_first_and_last_failure_of_an_edge_keep_the_body(self):
        lines = [json.dumps({"utc": str(i), "edge": "e", "served_by": "e", "result": "404", "reference": "", "body": "b",
                             "headers": []}) for i in range(4)]
        step = probe_http.failed("temporary", 3, "x", lines, True)
        self.assertEqual(["body" in e for e in step["evidence"]], [True, False, False, True])
        self.assertTrue(step["recovered"])


if __name__ == "__main__":
    unittest.main()
