#!/usr/bin/env python3
"""Tests for status_report.py: checks against a local server, step mapping, signing, and the 'my internet is down' rule."""
import base64, hashlib, json, os, socket, ssl, subprocess, sys, tempfile, threading, unittest
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import status_report as sr  # noqa: E402


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        code, body = {"/ok": (200, b"ready"), "/down": (503, b"no"), "/relay": (401, b"relay authorization required"),
                      "/tuf": (200, b'{"signed":{"expires":"2999-01-01T00:00:00Z"}}'),
                      "/tuf-nanos": (200, b'{"signed":{"expires":"2999-01-01T07:36:26.610746564+00:00"}}'),
                      "/tuf-naive": (200, b'{"signed":{"expires":"2999-01-01T00:00:00"}}'),
                      "/redirect": (302, b""),
                      "/tuf-old": (200, b'{"signed":{"expires":"2001-01-01T00:00:00Z"}}')}.get(self.path, (404, b""))
        # A length-delimited body: HTTP/1.0 without one ends at the TLS socket close, which OpenSSL 3.5 reports as a read error.
        self.send_response(code); self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)

    def log_message(self, *args):
        pass


class CheckOnly(unittest.TestCase):
    def test_api_checks_go_to_the_canary_host_and_nothing_else_runs(self):
        cfg = {"net_urls": ["a", "b"], "checks": [
            {"unit": "api", "kind": "http", "url": "https://api.example.test/readyz"},
            {"unit": "web", "kind": "http", "url": "https://www.example.test/"}]}
        ran = []
        with patch.object(sr, "internet_ok", return_value=True), \
                patch.object(sr, "run_checks", side_effect=lambda cs: ran.extend(cs) or [{"unit": "api", "ok": False}]):
            failed = sr.check_only(cfg, "api.example.test", "canary-api.example.test")
        self.assertEqual([c["url"] for c in ran], ["https://canary-api.example.test/readyz"])
        self.assertEqual(failed, [{"unit": "api", "ok": False}])

    def test_down_internet_or_no_matching_check_is_red(self):
        with patch.object(sr, "internet_ok", return_value=False):
            self.assertEqual(sr.check_only({"net_urls": []})[0]["unit"], "internet")
        with patch.object(sr, "internet_ok", return_value=True):
            self.assertEqual(sr.check_only({"net_urls": [], "checks": []}, "api.example.test", "x")[0]["unit"], "config")


class Checks(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = HTTPServer(("127.0.0.1", 0), Handler)
        cls.base = f"http://127.0.0.1:{cls.server.server_port}"
        threading.Thread(target=cls.server.serve_forever, daemon=True).start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()

    def run_one(self, **check):
        return sr.run_checks([{"unit": "u", **check}])[0]

    def test_http(self):
        self.assertTrue(self.run_one(kind="http", url=self.base + "/ok", expect="ready")["ok"])
        self.assertFalse(self.run_one(kind="http", url=self.base + "/ok", expect="other")["ok"])
        self.assertEqual(self.run_one(kind="http", url=self.base + "/down")["error"], "status 503")

    def test_a_check_that_names_its_status_passes_on_that_one_only(self):
        self.assertTrue(self.run_one(kind="http", url=self.base + "/down", status=503)["ok"])
        self.assertEqual(self.run_one(kind="http", url=self.base + "/ok", status=404)["error"], "status 200")

    def test_release_metadata_must_not_be_expired(self):
        self.assertTrue(self.run_one(kind="tuf", url=self.base + "/tuf")["ok"])
        self.assertFalse(self.run_one(kind="tuf", url=self.base + "/tuf-old")["ok"])

    def test_naive_expiry_is_read_as_utc_not_a_crash(self):
        self.assertTrue(self.run_one(kind="tuf", url=self.base + "/tuf-naive")["ok"])

    def test_nanosecond_expiry_parses_on_any_python(self):
        self.assertTrue(self.run_one(kind="tuf", url=self.base + "/tuf-nanos")["ok"])

    def test_redirect_is_a_pass_only_when_the_check_says_so(self):
        self.assertFalse(self.run_one(kind="http", url=self.base + "/redirect")["ok"])
        self.assertTrue(self.run_one(kind="http", url=self.base + "/redirect", redirect=True)["ok"])

    def test_dns_failure_is_a_failed_result(self):
        r = self.run_one(kind="http", url="http://no-such-host.invalid/", resolve_all=True)
        self.assertFalse(r["ok"])

    def test_internet_ok_with_two_answers(self):
        self.assertTrue(sr.internet_ok([self.base + "/ok", self.base + "/ok"]))

    def test_tcp(self):
        self.assertTrue(self.run_one(kind="tcp", host="127.0.0.1", port=self.server.server_port)["ok"])
        s = socket.socket(); s.bind(("127.0.0.1", 0)); port = s.getsockname()[1]; s.close()
        self.assertFalse(self.run_one(kind="tcp", host="127.0.0.1", port=port)["ok"])

    def test_refused_connection_is_a_failed_result_not_an_exception(self):
        s = socket.socket(); s.bind(("127.0.0.1", 0)); port = s.getsockname()[1]; s.close()
        self.assertFalse(self.run_one(kind="http", url=f"http://127.0.0.1:{port}/")["ok"])


class TunnelHandler(BaseHTTPRequestHandler):
    """The edge's carrier tunnel endpoint as shared/carriertunnel.Handler answers: 403 for any Origin, 404 for another target, else 101."""
    protocol, allow_origin = sr.TUNNEL_PROTOCOL, False

    def do_GET(self):
        path, _, query = self.path.partition("?")
        if path != sr.TUNNEL_PATH or query not in ("to=edge", "to=relay"):
            return self.send_error(404)
        if "Origin" in self.headers and not self.allow_origin:
            return self.send_error(403)
        accept = base64.b64encode(hashlib.sha1((self.headers["Sec-WebSocket-Key"] + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").encode()).digest()).decode()
        self.send_response(101)
        for name, value in (("Upgrade", "websocket"), ("Connection", "Upgrade"), ("Sec-WebSocket-Accept", accept), ("Sec-WebSocket-Protocol", self.protocol)):
            if value:
                self.send_header(name, value)
        self.end_headers()

    def log_message(self, *args):
        pass


class CarrierTunnel(unittest.TestCase):
    """The carrier tunnel check: a strict URL, TLS verified for the tunnel name, a 101 with the subprotocol, and a 403 for a browser."""
    host = "eu-1.runtime.example.test"

    @classmethod
    def setUpClass(cls):
        cls.dir = tempfile.mkdtemp()
        key, crt = f"{cls.dir}/k.pem", f"{cls.dir}/c.pem"
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", key, "-out", crt, "-days", "2", "-subj", f"/CN={cls.host}",
                        "-addext", f"subjectAltName=DNS:{cls.host}"], check=True, capture_output=True)
        cls.crt = crt
        cls.server = HTTPServer(("127.0.0.1", 0), TunnelHandler)
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); context.load_cert_chain(crt, key)
        cls.server.socket = context.wrap_socket(cls.server.socket, server_side=True)
        threading.Thread(target=cls.server.serve_forever, daemon=True).start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()

    def tearDown(self):
        TunnelHandler.protocol, TunnelHandler.allow_origin = sr.TUNNEL_PROTOCOL, False

    def check(self, url, trusted=True):
        dial, trust = socket.create_connection, ssl.create_default_context  # the originals: the patches below replace them module-wide
        port = self.server.server_port
        with patch.object(sr.socket, "create_connection", side_effect=lambda address, timeout=None: dial(("127.0.0.1", port), timeout)), \
                patch.object(sr.ssl, "create_default_context", side_effect=lambda: trust(cafile=self.crt if trusted else None)):
            return sr.run_checks([{"unit": "edge:eu-1", "kind": "carrier_tunnel", "url": url}])[0]

    def test_the_strict_parser_takes_only_the_exact_shape(self):
        self.assertEqual(sr.parse_tunnel_url(f"wss://{self.host}/_paperboat/carrier-tunnel?to=edge"), (self.host, "edge"))
        self.assertEqual(sr.parse_tunnel_url(f"wss://{self.host}:443/_paperboat/carrier-tunnel?to=relay"), (self.host, "relay"))
        for bad in [f"https://{self.host}/_paperboat/carrier-tunnel?to=edge", "wss://127.0.0.1/_paperboat/carrier-tunnel?to=edge",
                    "wss://EU-1.runtime.example.test/_paperboat/carrier-tunnel?to=edge", f"wss://u@{self.host}/_paperboat/carrier-tunnel?to=edge",
                    f"wss://{self.host}:8443/_paperboat/carrier-tunnel?to=edge", f"wss://{self.host}/_paperboat/carrier-tunnel?to=edge&x=1",
                    f"wss://{self.host}/_paperboat/carrier-tunnel?to=edge#f", f"wss://{self.host}/_paperboat/carrier-tunnel/?to=edge",
                    f"wss://{self.host}/_paperboat/carrier-tunnel?to=other", "wss://localhost/_paperboat/carrier-tunnel?to=edge",
                    f"wss://{self.host}/_paperboat/carrier-tunnel?to=edge\n", None]:
            with self.assertRaises(ValueError, msg=bad):
                sr.parse_tunnel_url(bad)

    def test_a_working_tunnel_upgrades_for_each_target_and_refuses_a_browser(self):
        for target in ("edge", "relay"):
            got = self.check(f"wss://{self.host}/_paperboat/carrier-tunnel?to={target}")
            self.assertTrue(got["ok"], got)

    def test_unknown_target_must_return_404(self):
        dial, trust = socket.create_connection, ssl.create_default_context
        port = self.server.server_port
        with patch.object(sr.socket, "create_connection", side_effect=lambda address, timeout=None: dial(("127.0.0.1", port), timeout)), \
                patch.object(sr.ssl, "create_default_context", side_effect=lambda: trust(cafile=self.crt)), \
                patch.object(sr, "tunnel_answer", side_effect=[101, 403, 500]):
            got = sr.run_checks([{"unit": "edge:eu-1", "kind": "carrier_tunnel", "url": f"wss://{self.host}/_paperboat/carrier-tunnel?to=edge"}])[0]
        self.assertFalse(got["ok"]); self.assertEqual(got["error"], "unknown tunnel target answered 500")

    def test_also_relay_checks_both_edge_and_relay_targets(self):
        dial, trust = socket.create_connection, ssl.create_default_context
        port = self.server.server_port
        with patch.object(sr.socket, "create_connection", side_effect=lambda address, timeout=None: dial(("127.0.0.1", port), timeout)), \
                patch.object(sr.ssl, "create_default_context", side_effect=lambda: trust(cafile=self.crt)):
            got = sr.run_checks([{"unit": "edge:eu-1", "kind": "carrier_tunnel", "url": f"wss://{self.host}/_paperboat/carrier-tunnel?to=edge", "also_relay": True}])[0]
            self.assertTrue(got["ok"], got)
        with patch.object(sr, "tunnel_answer", side_effect=[101, 403, 404, 404]):
            got = sr.run_checks([{"unit": "edge:eu-1", "kind": "carrier_tunnel", "url": f"wss://{self.host}/_paperboat/carrier-tunnel?to=edge", "also_relay": True}])[0]
            self.assertFalse(got["ok"]); self.assertEqual(got["error"], "relay tunnel answered 404")

    def test_an_upgrade_without_the_subprotocol_fails(self):
        TunnelHandler.protocol = ""
        got = self.check(f"wss://{self.host}/_paperboat/carrier-tunnel?to=edge")
        self.assertFalse(got["ok"]); self.assertIn("subprotocol", got["error"])

    def test_a_tunnel_that_lets_a_browser_in_fails(self):
        TunnelHandler.allow_origin = True
        got = self.check(f"wss://{self.host}/_paperboat/carrier-tunnel?to=edge")
        self.assertFalse(got["ok"]); self.assertEqual(got["error"], "tunnel answered 101, with an Origin 101")

    def test_a_certificate_the_public_roots_do_not_trust_fails(self):
        got = self.check(f"wss://{self.host}/_paperboat/carrier-tunnel?to=edge", trusted=False)
        self.assertFalse(got["ok"]); self.assertIn("CERTIFICATE_VERIFY_FAILED", got["error"])

    def test_a_malformed_url_fails_before_the_network(self):
        with patch.object(sr.socket, "create_connection", side_effect=AssertionError("dialed")):
            got = sr.run_checks([{"unit": "u", "kind": "carrier_tunnel", "url": "wss://10.0.0.1/_paperboat/carrier-tunnel?to=edge"}])[0]
        self.assertFalse(got["ok"]); self.assertIn("tunnel URL is not exactly", got["error"])


class PinnedRelay(unittest.TestCase):
    """A relay's certificate is private: the check must trust exactly its key, and fail closed otherwise."""

    @classmethod
    def setUpClass(cls):
        cls.dir = tempfile.mkdtemp()
        key, crt = f"{cls.dir}/k.pem", f"{cls.dir}/c.pem"
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", key, "-out", crt, "-days", "2", "-subj", "/CN=relay.example.test"], check=True, capture_output=True)
        der = subprocess.run(f"openssl x509 -in {crt} -pubkey -noout | openssl pkey -pubin -outform der", shell=True, check=True, capture_output=True).stdout
        cls.pin = "sha256//" + base64.b64encode(hashlib.sha256(der).digest()).decode()
        cls.server = HTTPServer(("127.0.0.1", 0), Handler)
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); context.load_cert_chain(crt, key)
        cls.server.socket = context.wrap_socket(cls.server.socket, server_side=True)
        cls.url = f"https://127.0.0.1:{cls.server.server_port}/relay"
        threading.Thread(target=cls.server.serve_forever, daemon=True).start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()

    def check(self, **extra):
        return sr.run_checks([{"unit": "relay_x", "kind": "relay", "url": self.url, **extra}])[0]

    def test_the_right_key_passes(self):
        got = self.check(pin=self.pin)
        self.assertTrue(got["ok"], got)

    def test_another_key_fails(self):
        self.assertFalse(self.check(pin="sha256//" + base64.b64encode(b"x" * 32).decode())["ok"])

    def test_a_relay_the_set_does_not_name_is_judged_on_validity_and_its_answer_only(self):
        got = self.check()
        self.assertTrue(got["ok"], got)

    def relay_file(self, spki_b64std, exp=4102444800):
        """A relay file like the daemon keeps: a signed candidate set (the signature is not read here) naming this relay's key."""
        raw = base64.b64decode(spki_b64std.removeprefix("sha256//"))  # not split("//"): the base64 itself can contain "//"
        claims = {"exp": exp, "nodes": [{"endpoint_host": "127.0.0.1", "endpoint_tcp_port": self.server.server_port, "tls_spki_sha256": base64.urlsafe_b64encode(raw).decode().rstrip("="), "roles": ["relay"]}]}
        payload = base64.urlsafe_b64encode(json.dumps(claims).encode()).decode().rstrip("=")
        return json.dumps({"candidate_set": f"h.{payload}.s", "relay_grants": []})

    def checked(self, file_text):
        checks = sr.with_identities([{"unit": "relay_x", "kind": "relay", "url": self.url}], sr.relay_pins(file_text))
        return sr.run_checks(checks)[0]

    def test_identity_comes_from_the_signed_set_not_from_config(self):
        got = self.checked(self.relay_file(self.pin))
        self.assertTrue(got["ok"], got)

    def test_a_rotation_follows_the_set_with_no_config_change(self):
        stale = self.relay_file("sha256//" + base64.b64encode(b"o" * 32).decode())  # the set still names the old key: the relay is not who the set says
        self.assertFalse(self.checked(stale)["ok"])
        got = self.checked(self.relay_file(self.pin))
        self.assertTrue(got["ok"], got)  # the set was refreshed with the rotated key: green again, same config

    def test_a_pin_whose_base64_contains_slashes_survives_the_relay_file(self):
        pin = "sha256//" + base64.b64encode(b"\xff\xff\xff" + b"x" * 29).decode()  # starts "////": a random key hits this about 1 in 16
        self.assertIn("//", pin.removeprefix("sha256//"))
        self.assertEqual(list(sr.relay_pins(self.relay_file(pin)).values()), [pin])

    def test_an_expired_or_unreadable_set_is_an_error_not_a_missing_pin(self):
        for text in (self.relay_file(self.pin, exp=1), "not json", '{"candidate_set": "x"}', ""):
            with self.assertRaisesRegex(ValueError, "^relay set unreadable"):
                sr.relay_pins(text)

    def relay_cmd_result(self, files):
        """What a probe with `relay_set_cmd: cat <dir>/peer-network-relays-v1-*.json` does when the directory holds `files` (name -> text)."""
        with tempfile.TemporaryDirectory() as d:
            for name, text in files.items():
                open(os.path.join(d, name), "w").write(text)
            cfg = {"relay_set_cmd": f"cat {d}/peer-network-relays-v1-*.json"}
            try:
                pins, why = sr.load_relay_pins(cfg), ""
            except ValueError as error:
                pins, why = {}, str(error)
            return sr.run_checks(sr.with_identities([{"unit": "relay_x", "kind": "relay", "url": self.url}], pins, why))[0]

    def test_zero_or_two_relay_files_fail_the_relay_check_with_the_reason_never_unpinned(self):
        one = self.relay_file(self.pin)
        got = self.relay_cmd_result({"peer-network-relays-v1-a.json": one})
        self.assertTrue(got["ok"], got)
        for files in ({}, {"peer-network-relays-v1-a.json": one, "peer-network-relays-v1-b.json": one}):
            got = self.relay_cmd_result(files)
            self.assertFalse(got["ok"], got)  # the relay itself is healthy: only the unreadable set fails it
            self.assertTrue(got["error"].startswith("relay set unreadable"), got)

    def test_a_set_that_names_no_key_for_the_checked_relay_fails_it(self):
        claims = {"exp": 4102444800, "nodes": [{"endpoint_host": "other.example.test", "endpoint_tcp_port": 443, "tls_spki_sha256": "AAAA"}]}
        text = json.dumps({"candidate_set": "h." + base64.urlsafe_b64encode(json.dumps(claims).encode()).decode().rstrip("=") + ".s"})
        got = sr.run_checks(sr.with_identities([{"unit": "relay_x", "kind": "relay", "url": self.url}], sr.relay_pins(text)))[0]
        self.assertFalse(got["ok"], got)
        self.assertIn("names no key", got["error"])

    def test_no_relay_set_command_means_validity_only(self):
        self.assertIsNone(sr.load_relay_pins({}))
        got = sr.run_checks(sr.with_identities([{"unit": "relay_x", "kind": "relay", "url": self.url}], None))[0]
        self.assertTrue(got["ok"], got)

    def test_a_relay_not_in_the_set_is_still_checked_for_an_expired_certificate(self):
        self.assertTrue(sr.cert_valid_now("127.0.0.1", self.server.server_port))
        self.assertFalse(sr.cert_valid_now("127.0.0.1", self.server.server_port, now=4102444800 + 10 * 365 * 86400))


class Nodes(unittest.TestCase):
    BAD = [{"id": "a", "role": "relay", "host": "h/x", "tcp_port": 443}, {"id": "b", "role": "relay", "host": "h.example.test"},
           {"id": "c", "role": "relay", "host": "h.example.test", "tcp_port": 70000}, {"id": "d", "role": "edge", "host": "u@h.example.test", "tcp_port": 443}, "junk", None]
    NODES = [{"id": "eu-1", "role": "relay", "host": "relay.node.example.test", "tcp_port": 443},
             {"id": "eu-1", "role": "edge", "host": "127.0.0.1", "tcp_port": 443},
             {"id": "x", "role": "database", "host": "h", "tcp_port": 1}]

    def test_each_managed_node_role_becomes_the_unit_the_worker_names(self):
        cfg = {"edge_check_url": "https://tunnel.example.test/", "edge_expect": "hello"}
        got = sr.node_checks([n for n in self.NODES if n["role"] != "database"], cfg)
        self.assertEqual([(c["unit"], c["kind"]) for c in got], [("device:relay:eu-1", "relay"), ("device:edge:eu-1", "http")])
        self.assertEqual(got[0]["url"], "https://relay.node.example.test:443/")
        self.assertEqual(sr.node_checks(self.NODES, {}), [c for c in got if c["kind"] == "relay"])  # no tunnel URL: no edge check, never a wrong one

    def test_nodes_the_caller_read_are_used_as_they_are_with_their_key_and_status(self):
        nodes = [{**self.NODES[0], "pin": "sha256//abc="}, self.NODES[1]]
        cfg = {"nodes": nodes, "edge_check_url": "https://nobody.example.test/", "edge_status": 404}
        relay, edge = sr.node_checks(sr.fetch_nodes(cfg), cfg)
        self.assertEqual((relay["pin"], edge["status"]), ("sha256//abc=", 404))

    def test_runtime_base_domain_wires_carrier_tunnel_for_dns_edges_and_shared_relays(self):
        nodes = [
            {"id": "anvit", "role": "relay", "host": "anvit.node.example.test", "tcp_port": 443},
            {"id": "anvit", "role": "edge", "host": "anvit.node.example.test", "tcp_port": 443},
            {"id": "eu-1", "role": "edge", "host": "eu-1.node.example.test", "tcp_port": 443},
            {"id": "ip-only", "role": "edge", "host": "127.0.0.1", "tcp_port": 443},
        ]
        cfg = {"edge_check_url": "https://tunnel.example.test/", "edge_expect": "hello", "runtime_base_domain": "runtime.example.test"}
        got = {c["unit"]: c for c in sr.node_checks(nodes, cfg)}
        self.assertEqual(got["device:edge:anvit"]["carrier_tunnel"], {"url": "wss://anvit.runtime.example.test/_paperboat/carrier-tunnel?to=edge", "also_relay": True})
        self.assertEqual(got["device:edge:eu-1"]["carrier_tunnel"], {"url": "wss://eu-1.runtime.example.test/_paperboat/carrier-tunnel?to=edge", "also_relay": False})
        self.assertNotIn("carrier_tunnel", got["device:edge:ip-only"])
        only_tunnel = {c["unit"]: c for c in sr.node_checks(nodes, {"runtime_base_domain": "runtime.example.test"})}
        self.assertEqual(only_tunnel["device:edge:anvit"]["kind"], "carrier_tunnel")
        self.assertNotIn("device:edge:ip-only", only_tunnel)

    def test_an_edge_is_asked_at_its_own_address(self):
        r = sr.run_checks([{"unit": "edge:e", "kind": "http", "url": "http://nothing.invalid/", "connect_host": "no-such-host.invalid"}])[0]
        self.assertFalse(r["ok"])
        self.assertIn("dns for no-such-host.invalid", r["error"])

    def test_edge_addresses_are_every_ipv4_of_every_edge_node_and_nothing_else(self):
        nodes = [{"role": "edge", "id": "eu-1", "host": "eu.node.example.test", "tcp_port": 443},
                 {"role": "edge", "id": "us-1", "host": "us.node.example.test", "tcp_port": 443},
                 {"role": "edge", "id": "gone", "host": "gone.node.example.test", "tcp_port": 443},
                 {"role": "relay", "id": "eu-1", "host": "relay.node.example.test", "tcp_port": 443}]
        answers = {"eu.node.example.test": ["10.0.0.2", "10.0.0.1"], "us.node.example.test": ["10.0.1.1", "10.0.0.1"]}
        def resolve(host, port, family):
            if host not in answers:
                raise OSError("Name or service not known")
            return [(family, 1, 6, "", (ip, port)) for ip in answers[host]]
        with patch.object(sr, "fetch_nodes", return_value=nodes), patch.object(sr.socket, "getaddrinfo", side_effect=resolve):
            self.assertEqual(sr.edge_addresses({}), ["10.0.0.1", "10.0.0.2", "10.0.1.1"])  # the relay is no edge, a name that does not resolve is left out
        with patch.object(sr, "fetch_nodes", return_value=[]):
            self.assertEqual(sr.edge_addresses({}), [])  # with-edges.sh turns an empty list into a failed run

    def test_the_node_list_request_is_signed_and_a_bad_answer_is_an_empty_list(self):
        import hashlib, hmac
        key = tempfile.NamedTemporaryFile("w", delete=False); key.write("secret\n"); key.close()
        cfg = {"nodes_url": "https://status.example.test/api/probe/nodes", "vantage": "vantage-a", "key_file": key.name}
        seen = {}

        class Answer:
            def __init__(self, body): self.body = body
            def __enter__(self): return self
            def __exit__(self, *a): return False
            def read(self): return self.body

        def fake(request, timeout):
            seen.update({k.lower(): v for k, v in request.header_items()})
            return Answer(json.dumps({"nodes": self.NODES + self.BAD}).encode())
        with patch.object(sr.urllib.request, "urlopen", side_effect=fake):
            got = sr.fetch_nodes(cfg, now=1700000000)
        self.assertEqual([n["id"] for n in got], ["eu-1", "eu-1"])  # the unknown role and every malformed entry are dropped, the rest still checked
        want = hmac.new(b"secret", b"vantage-a\n1700000000000\nnodes", hashlib.sha256).hexdigest()
        self.assertEqual((seen["x-status-signature"], seen["x-status-ts"], seen["x-status-vantage"]), (want, "1700000000000", "vantage-a"))
        with patch.object(sr.urllib.request, "urlopen", side_effect=lambda r, timeout: Answer(b"not json")):
            self.assertEqual([n["id"] for n in sr.fetch_nodes(cfg)], ["eu-1", "eu-1"])  # the Worker's answer is unusable: the last good list, so the nodes stay probed
        with patch.object(sr.urllib.request, "urlopen", side_effect=OSError("worker down")):
            self.assertEqual(len(sr.fetch_nodes(cfg)), 2)
        for junk in (b'{"nodes": {}}', b'{"nodes": "unavailable"}', b'{"nodes": null}'):  # not a list: the cached list stays
            with patch.object(sr.urllib.request, "urlopen", side_effect=lambda r, timeout, junk=junk: Answer(junk)):
                self.assertEqual(len(sr.fetch_nodes(cfg)), 2)
        with patch.object(sr.urllib.request, "urlopen", side_effect=lambda r, timeout: Answer(b'{"nodes": []}')):
            self.assertEqual(sr.fetch_nodes(cfg), [])  # an empty list from the Worker is real: the removed nodes are not probed any more
        with patch.object(sr.urllib.request, "urlopen", side_effect=OSError("worker down")):
            self.assertEqual(sr.fetch_nodes(cfg), [])
        sr.write_cache(key.name + ".nodes.json", self.NODES[:2])
        self.assertEqual(sr.fetch_nodes({"vantage": "vantage-a"}), [])  # a host without nodes_url checks no nodes
        cfg2 = {**cfg, "key_file": key.name + ".other"}
        Path(cfg2["key_file"]).write_text("secret\n")
        with patch.object(sr.urllib.request, "urlopen", side_effect=OSError("worker down")):
            self.assertEqual(sr.fetch_nodes(cfg2), [])  # never had a list: nothing to check

    def test_with_the_worker_down_the_known_nodes_are_still_checked_and_reported(self):
        import hashlib, hmac
        key = tempfile.NamedTemporaryFile("w", delete=False); key.write("secret\n"); key.close()
        cfg = {"url": "https://status.example.test/api/probe", "nodes_url": "https://status.example.test/api/probe/nodes", "vantage": "vantage-a", "key_file": key.name,
               "net_urls": ["http://a.test", "http://b.test"], "checks": [{"unit": "api_health", "kind": "http", "url": "http://x.test"}], "edge_check_url": "https://tunnel.example.test/"}
        sr.write_cache(key.name + ".nodes.json", [n for n in self.NODES if n["role"] != "database"])
        posted, ran = [], []
        with patch.object(sr.urllib.request, "urlopen", side_effect=OSError("worker down")), patch.object(sr, "internet_ok", return_value=True), \
                patch.object(sr, "run_checks", side_effect=lambda checks: ran.extend(c["unit"] for c in checks) or [{"unit": c["unit"], "ok": True, "ms": 1, "error": ""} for c in checks]), \
                patch.object(sr, "post", side_effect=lambda cfg, results, net_ok: posted.append([r["unit"] for r in results])):
            sr.report(cfg)
        self.assertEqual(ran, ["api_health", "vantage-a:relay:eu-1", "vantage-a:edge:eu-1"])  # the fixed check and both node units, from the cached list
        self.assertEqual(posted, [ran])

    def test_an_unreadable_relay_set_fails_only_the_relay_units_and_the_report_still_goes_out(self):
        key = tempfile.NamedTemporaryFile("w", delete=False); key.write("secret\n"); key.close()
        cfg = {"url": "https://status.example.test/api/probe", "vantage": "region:eu", "key_file": key.name, "net_urls": ["http://a.test", "http://b.test"],
               "checks": [{"unit": "api_health", "kind": "http", "url": "http://x.test"}], "relay_set_cmd": "echo not-a-relay-set"}
        sr.write_cache(key.name + ".nodes.json", [n for n in self.NODES if n["role"] == "relay"])
        cfg["nodes_url"] = "https://status.example.test/api/probe/nodes"
        posted = []
        with patch.object(sr.urllib.request, "urlopen", side_effect=OSError("worker down")), patch.object(sr, "internet_ok", return_value=True), \
                patch.object(sr, "curl", return_value=(200, 0.01, "")), patch.object(sr, "post", side_effect=lambda cfg, results, net_ok: posted.append((results, net_ok))):
            sr.report(cfg)
        results, net_ok = posted[0]
        self.assertTrue(net_ok)
        by = {r["unit"]: r for r in results}
        self.assertTrue(by["api_health"]["ok"])
        self.assertFalse(by["region:eu:relay:eu-1"]["ok"])
        self.assertTrue(by["region:eu:relay:eu-1"]["error"].startswith("relay set unreadable"), by["region:eu:relay:eu-1"])


class Alerts(unittest.TestCase):
    """A unit that goes down or comes back is one line in the Worker's alert log (the canary's path: relay, then watcher), state changes only."""
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(); self.addCleanup(self.tmp.cleanup)
        key = Path(self.tmp.name) / "key"; key.write_text("secret\n")
        self.cfg = {"vantage": "vantage-a", "key_file": str(key), "alert_url": "http://example.test/api/probe/alert"}
        self.posted = []

    def run_at(self, now, **units):
        """One probe run at `now` seconds: each keyword is a unit that is ok (True) or failed with that text."""
        checked = [{"unit": u.replace("__", ":"), "ok": v is True, "ms": 1, "error": "" if v is True else v} for u, v in units.items()]
        def post(cfg, lines):
            self.posted += lines
            return [l["id"] for l in lines], []
        with patch.object(sr, "post_alerts", post):
            sr.alert_on_changes(self.cfg, checked, now)

    def test_one_failed_run_is_not_an_alert_two_in_a_row_are_and_the_outage_is_one_line(self):
        self.run_at(1000, relay__eu="down")
        self.assertEqual(self.posted, [])
        self.run_at(1060, relay__eu="status 502")
        self.assertEqual([(l["kind"], l["step"]) for l in self.posted], [("red", "relay:eu")])
        self.assertIn("relay:eu is down: status 502", self.posted[0]["text"])
        for t in (1120, 1180, 1240):  # still down: nothing more
            self.run_at(t, relay__eu="status 502")
        self.assertEqual(len(self.posted), 1)

    def test_recovery_is_one_line_with_the_same_incident_in_its_id_and_a_one_run_blip_sends_nothing(self):
        self.run_at(1000, edge__x="down"); self.run_at(1060, edge__x="down")
        self.run_at(2000, edge__x=True)
        self.assertEqual([l["kind"] for l in self.posted], ["red", "recovered"])
        self.assertNotEqual(self.posted[0]["id"], self.posted[1]["id"])
        self.assertIn("edge:x is back up", self.posted[1]["text"])
        self.run_at(2060, edge__x=True)
        self.assertEqual(len(self.posted), 2)
        self.run_at(3000, edge__x="blip"); self.run_at(3060, edge__x=True)  # one dropped probe, then fine
        self.assertEqual(len(self.posted), 2)

    def test_a_refused_post_keeps_the_state_and_the_retry_sends_the_same_id(self):
        def down(cfg, lines):
            raise OSError("HTTP Error 429")
        self.run_at(1000, relay__eu="down")
        with patch.object(sr, "post_alerts", down):
            sr.alert_on_changes(self.cfg, [{"unit": "relay:eu", "ok": False, "ms": 1, "error": "down"}], 1060)
        self.assertEqual(self.posted, [])
        self.run_at(1120, relay__eu="down")
        self.assertEqual(len(self.posted), 1)
        refused = [l for l in self.posted]
        self.run_at(1180, relay__eu="down")
        self.assertEqual(self.posted, refused)

    def test_a_flapping_unit_is_held_to_one_line_per_cooldown(self):
        self.run_at(1000, edge__x="down"); self.run_at(1060, edge__x="down")  # red
        self.run_at(1120, edge__x=True)  # back inside the cooldown: not sent yet
        self.assertEqual(len(self.posted), 1)
        self.run_at(1700, edge__x=True)  # cooldown over, still up: the recovery goes out
        self.assertEqual([l["kind"] for l in self.posted], ["red", "recovered"])

    def test_many_units_down_at_once_are_one_summary_line(self):
        down = {f"relay__n{i}": "down" for i in range(12)}
        self.run_at(1000, **down); self.run_at(1060, **down)
        self.assertEqual(len(self.posted), 1)
        self.assertIn("12 units are down", self.posted[0]["text"])
        self.assertLessEqual(len(self.posted[0]["text"]), 300)
        self.assertEqual(self.posted[0]["step"], "units")

    def test_without_an_alert_url_or_with_no_internet_nothing_is_posted(self):
        self.cfg.pop("alert_url")
        self.run_at(1000, relay__eu="down"); self.run_at(1060, relay__eu="down")
        self.assertEqual(self.posted, [])
        self.cfg["alert_url"] = "http://example.test/api/probe/alert"
        sent = []
        with patch.object(sr, "internet_ok", return_value=False), patch.object(sr, "post", return_value=True), \
                patch.object(sr, "alert_on_changes", lambda cfg, checked: sent.append(checked)):
            sr.report({**self.cfg, "url": "u", "net_urls": ["a", "b"], "checks": [{"unit": "x", "kind": "tcp", "host": "h", "port": 1}]})
        self.assertEqual(sent, [])

    def test_a_line_fits_the_workers_rules(self):
        import re
        self.run_at(1000, relay__eu="x" * 500); self.run_at(1060, relay__eu="x" * 500)
        line = self.posted[0]
        self.assertTrue(re.fullmatch(r"[A-Za-z0-9_-]{8,64}", line["id"]))
        self.assertTrue(re.fullmatch(r"[\w.:>-]{1,64}", line["step"]))
        self.assertLessEqual(len(line["text"]), 300)
        self.assertNotIn("\n", line["text"])


class Reporting(unittest.TestCase):
    def cfg(self):
        key = tempfile.NamedTemporaryFile("w", delete=False); key.write("secret\n"); key.close()
        return {"url": "http://example.test/api/probe", "vantage": "vantage-a", "key_file": key.name,
                "net_urls": ["http://a.test", "http://b.test"], "checks": [{"unit": "api_health", "kind": "http", "url": "http://x.test"}]}

    def test_a_temporary_that_a_retry_served_does_not_count_against_the_public_page(self):
        steps = [{"step": "temporary", "ok": False, "recovered": True, "error": "first_attempt=404, ok after 2.1 s"},
                 {"step": "edge_x", "ok": False, "error": "first_attempt=404, still failing after 20.0 s"}]
        got = sr.step_results(steps, {"temporary": "temporary", "edge_x": "edge"})
        self.assertEqual([(r["unit"], r["ok"]) for r in got], [("temporary", True), ("edge", False)])
        self.assertEqual(got[0]["error"], "")

    def test_steps_map_to_units_and_unknown_steps_are_dropped(self):
        steps = [{"step": "exec_a_to_b", "ok": True, "seconds": 2}, {"step": "origin", "ok": True, "seconds": 0},
                 {"step": "ssh_a_to_b", "ok": False, "seconds": 45, "error": "boom"}]
        got = sr.step_results(steps, {"exec_a_to_b": "exec", "ssh_a_to_b": "ssh"})
        self.assertEqual([(r["unit"], r["ok"], r["ms"]) for r in got], [("exec", True, 2000), ("ssh", False, 45000)])

    def test_a_failed_or_timed_out_runner_reports_only_the_steps_that_ran_never_a_failure_for_the_rest(self):
        steps = [{"step": "exec_a_to_b", "ok": True, "seconds": 1}, {"step": "probe", "ok": False, "seconds": 120, "error": "probe.sh did not finish"}]
        got = {r["unit"]: r["ok"] for r in sr.step_results(steps, {"exec_a_to_b": "exec", "ssh_a_to_b": "ssh", "send_a_to_b": "send"})}
        self.assertEqual(got, {"exec": True})  # ssh and send are silent: the page shows them delayed, not down
        self.assertEqual(sr.step_results([{"step": "probe", "ok": False, "seconds": 0, "error": "no access canary run has finished yet"}], {"exec_a_to_b": "exec"}), [])

    def test_a_malformed_curl_answer_is_unreachable_not_a_crash(self):
        with patch.object(sr, "curl", side_effect=ValueError("not enough values to unpack")):
            self.assertFalse(sr.internet_ok(["http://a.test", "http://b.test"]))

    def test_a_bug_in_checking_sends_a_heartbeat_that_vouches_for_nothing(self):
        sent = []
        with patch.object(sr, "internet_ok", side_effect=RuntimeError("boom")), \
                patch.object(sr, "post", side_effect=lambda cfg, results, net_ok: sent.append((results, net_ok))):
            self.assertIsNone(sr.report(self.cfg()))
        self.assertEqual(sent, [([], False)])

    def test_signature_matches_the_worker_formula(self):
        import hashlib, hmac
        body, sig = sr.body_and_signature(self.cfg(), [{"unit": "u", "ok": True, "ms": 1}], True, now=1700000000)
        self.assertEqual(sig, hmac.new(b"secret", f"vantage-a\n1700000000000\n{body}".encode(), hashlib.sha256).hexdigest())

    def test_no_internet_sends_a_heartbeat_with_no_results(self):
        sent = []
        with patch.object(sr, "internet_ok", return_value=False), patch.object(sr, "run_checks", side_effect=AssertionError("must not run")), \
                patch.object(sr, "post", side_effect=lambda cfg, results, net_ok: sent.append((results, net_ok))):
            self.assertIsNone(sr.report(self.cfg()))
        self.assertEqual(sent, [([], False)])

    def test_internet_lost_during_the_run_discards_the_failures(self):
        sent = []
        with patch.object(sr, "internet_ok", side_effect=[True, False]), \
                patch.object(sr, "run_checks", return_value=[{"unit": "api_health", "ok": False, "ms": 10, "error": "x"}]), \
                patch.object(sr, "post", side_effect=lambda cfg, results, net_ok: sent.append((results, net_ok))):
            self.assertIsNone(sr.report(self.cfg()))
        self.assertEqual(sent, [([], False)])

    def test_results_are_posted_when_the_internet_works(self):
        sent = []
        with patch.object(sr, "internet_ok", return_value=True), \
                patch.object(sr, "run_checks", return_value=[{"unit": "api_health", "ok": True, "ms": 10, "error": ""}]), \
                patch.object(sr, "post", side_effect=lambda cfg, results, net_ok: sent.append((results, net_ok))):
            sr.report(self.cfg(), [{"unit": "exec", "ok": True, "ms": 5, "error": ""}])
        self.assertEqual([r["unit"] for r in sent[0][0]], ["api_health", "exec"])
        self.assertTrue(sent[0][1])

    def test_internet_needs_two_urls_configured_and_two_answers(self):
        self.assertFalse(sr.internet_ok(["http://127.0.0.1:9"]))
        self.assertFalse(sr.internet_ok(["http://127.0.0.1:9", "http://127.0.0.1:9"]))

    def test_unreadable_key_file_does_not_raise(self):
        cfg = self.cfg(); cfg["key_file"] = "/nonexistent/key"
        self.assertFalse(sr.post(cfg, [], False))


if __name__ == "__main__":
    unittest.main()
