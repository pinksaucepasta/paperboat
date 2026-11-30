#!/usr/bin/env python3
"""Tests for probe_ws.py and ws_origin.py: a held connection passes; every way of losing it or an echo fails."""
import base64, hashlib, socket, struct, sys, tempfile, threading, time, unittest
from functools import partial
from http.server import ThreadingHTTPServer
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import probe_ws, ws_origin  # noqa: E402

REF = "support_11111111-2222-4333-8444-555555555555"


class Quiet(ws_origin.Handler):
    def log_message(self, *a):
        pass


class Origin(unittest.TestCase):
    def test_the_echo_origin_holds_a_connection_and_serves_the_page(self):
        with tempfile.TemporaryDirectory() as tmp:
            Path(tmp, "index.html").write_text("marker\n")
            server = ThreadingHTTPServer(("127.0.0.1", 0), partial(Quiet, directory=tmp))
            threading.Thread(target=server.serve_forever, daemon=True).start()
            self.addCleanup(server.server_close)
            self.addCleanup(server.shutdown)
            url = f"http://127.0.0.1:{server.server_port}"
            started = time.monotonic()
            self.assertIsNone(probe_ws.probe("127.0.0.1", url, "m" * 200, 0.6, 0.2, 2))  # over 125 bytes: long length form
            self.assertGreaterEqual(time.monotonic() - started, 0.6)
            with socket.create_connection(("127.0.0.1", server.server_port), timeout=2) as plain:
                plain.sendall(b"GET / HTTP/1.0\r\n\r\n")
                self.assertIn(b"marker", b"".join(iter(lambda: plain.recv(4096), b"")))


class Fake:
    """One-connection edge: upgrades (or answers `refuse`), echoes `echoes` messages, then does `then`."""

    def __init__(self, echoes=0, then="eof", refuse=None, change=False):
        self.echoes, self.then, self.refuse, self.change = echoes, then, refuse, change
        self.pongs = []
        self.listener = socket.create_server(("127.0.0.1", 0))
        self.url = f"http://127.0.0.1:{self.listener.getsockname()[1]}"
        self.thread = threading.Thread(target=self.serve, daemon=True)
        self.thread.start()

    def serve(self):
        c = self.listener.accept()[0]
        c.settimeout(5)
        try:
            request = b""
            while b"\r\n\r\n" not in request:
                request += c.recv(4096)
            if self.refuse:
                return c.sendall(self.refuse)
            key = next(l.split(b": ")[1] for l in request.split(b"\r\n") if l.startswith(b"Sec-WebSocket-Key"))
            accept = base64.b64encode(hashlib.sha1(key + b"258EAFA5-E914-47DA-95CA-C5AB0DC85B11").digest())
            c.sendall(b"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
                      b"Set-Cookie: sid=COOKIESECRET\r\nX-Paperboat-Reference: " + REF.encode() +
                      b"\r\nSec-WebSocket-Accept: " + accept + b"\r\n\r\n")
            f = c.makefile("rb")

            def read():
                first, second = f.read(2)
                mask = f.read(4)
                return first & 15, bytes(b ^ mask[i % 4] for i, b in enumerate(f.read(second & 127)))

            def send(opcode, payload):
                c.sendall(bytes([0x80 | opcode, len(payload)]) + payload)

            for _ in range(self.echoes):
                opcode, payload = read()
                send(9, b"hi")  # a ping must be answered while the probe waits
                send(opcode, payload + (b"x" if self.change else b""))
                self.pongs.append(read())
            if self.then == "close":
                send(8, struct.pack("!H", 1001) + b"token=CLOSESECRET " + REF.encode())
            elif self.then == "silent":
                while c.recv(4096):
                    pass
            elif self.then == "reset":
                read()
                c.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
                f.close()
        except (OSError, ValueError):
            pass
        finally:
            c.close()


class Probe(unittest.TestCase):
    def run_probe(self, fake, echo_timeout=0.5):
        self.addCleanup(fake.listener.close)
        return probe_ws.probe("127.0.0.1", fake.url, "mark", 1.0, 0.2, echo_timeout)

    def check(self, e, result, close_code, echoed):
        self.assertEqual((e["result"], e["close_code"], e["echoed"], e["edge"]), (result, close_code, echoed, "127.0.0.1"), e)
        self.assertTrue(e["utc"].endswith("Z"))
        self.assertEqual(bool(e["last_echo_utc"]), echoed > 0)
        self.assertNotIn("SECRET", str(e))
        line = probe_ws.line_of(e)
        self.assertIn(f"echoed {echoed}/", line)
        self.assertIn(f"close_code={'none' if close_code is None else close_code}", line)

    def test_a_close_frame_records_its_code_reference_and_last_echo(self):
        fake = Fake(echoes=2, then="close")
        e = self.run_probe(fake)
        self.check(e, "ws-close-1001", 1001, 2)
        self.assertEqual(e["reference"], REF)
        self.assertEqual(fake.pongs[0], (10, b"hi"))

    def test_a_connection_that_ends_without_a_close_frame(self):
        self.check(self.run_probe(Fake(echoes=1, then="eof")), "ws-eof", 1006, 1)

    def test_a_reset(self):
        self.check(self.run_probe(Fake(echoes=1, then="reset")), "ws-connection-lost", 1006, 1)

    def test_a_missed_echo_on_a_connection_that_stays_open(self):
        e = self.run_probe(Fake(echoes=3, then="silent"))
        self.check(e, "ws-missed-echo", None, 3)
        self.assertGreater(e["sent"], 3)  # sending went on while the missing echo was still in time

    def test_a_changed_echo(self):
        self.check(self.run_probe(Fake(echoes=1, change=True, then="silent")), "ws-wrong-echo", None, 0)

    def test_losing_only_the_last_echo_fails(self):
        self.check(self.run_probe(Fake(echoes=5, then="silent")), "ws-missed-echo", None, 5)

    def test_every_echo_passes(self):
        self.assertIsNone(self.run_probe(Fake(echoes=6, then="silent")))

    def test_a_refused_upgrade_keeps_status_reference_and_redacted_page(self):
        e = self.run_probe(Fake(refuse=b"HTTP/1.1 404 Not Found\r\nSet-Cookie: a=COOKIESECRET\r\nContent-Type: text/plain\r\n"
                                       b"\r\nPage not found password=BODYSECRET " + REF.encode()))
        self.check(e, "ws-upgrade-404", None, 0)
        self.assertEqual((e["status"], e["reference"], e["served_by"]), (404, REF, "127.0.0.1"))
        self.assertEqual(e["headers"], ["HTTP/1.1 404 Not Found", "Content-Type: text/plain"])

    def test_nothing_listening(self):
        free = socket.create_server(("127.0.0.1", 0))
        port = free.getsockname()[1]
        free.close()
        self.check(probe_ws.probe("127.0.0.1", f"http://127.0.0.1:{port}", "m", 1, 0.2, 0.5), "ws-connect-failed", None, 0)


if __name__ == "__main__":
    unittest.main()
