"""The TLS probe of ip_rules_rows (RAW) tells an origin's answer from an edge's refusal by error class (P7)."""
import socket
import subprocess
import sys
import threading
import unittest

import ip_rules_rows


def serve(reply):
    """A one-shot listener that answers a connection with `reply` (None: closes at once); returns its port."""
    listener = socket.socket()
    listener.bind(('127.0.0.1', 0))
    listener.listen(1)

    def run():
        conn, _ = listener.accept()
        conn.recv(4096)
        if reply is not None:
            conn.sendall(reply)
        conn.close()
        listener.close()
    threading.Thread(target=run, daemon=True).start()
    return listener.getsockname()[1]


def probe(port):
    done = subprocess.run([sys.executable, '-I', '-c', ip_rules_rows.RAW, 'x.example.test', str(port), 'tls', '127.0.0.1'],
                          capture_output=True, text=True, timeout=30)
    return done.stdout.strip()


class TLSProbe(unittest.TestCase):
    def test_plain_http_origin_answers(self):
        self.assertEqual(probe(serve(b'HTTP/1.1 400 Bad Request\r\n\r\n')), 'answered')

    def test_non_tls_bytes_whose_error_text_names_no_version_still_answer(self):
        # OpenSSL 3.5 words a plain-HTTP reply as RECORD_LAYER_FAILURE; a record header with a huge length gives
        # such a text on any OpenSSL ("packet length too long"), never WRONG_VERSION_NUMBER.
        self.assertEqual(probe(serve(b'\x16\x03\x03\xff\xff' + b'\x00' * 64)), 'answered')

    def test_edge_closing_first_is_refused(self):
        self.assertEqual(probe(serve(None)), 'refused')


if __name__ == '__main__':
    unittest.main()
