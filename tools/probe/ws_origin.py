#!/usr/bin/env python3
"""The canary temporary's origin, run on a canary machine (stdlib only; probe.sh copies it there): serves DIR like
`python3 -m http.server` on a loopback port the kernel picks, and echoes WebSocket messages on /ws (probe_ws.py).

  ws_origin.py DIR      prints "Serving HTTP on 127.0.0.1 port N ..." once it listens"""
import base64, functools, hashlib, http.server, struct, sys

MESSAGE_MAX = 4096  # the probe's messages are tiny; anything larger is not the probe
IDLE = 60  # seconds without a frame before a connection is dropped; the probe sends every 10 s


class Handler(http.server.SimpleHTTPRequestHandler):
    def do_GET(self):
        if self.path != "/ws" or self.headers.get("Upgrade", "").lower() != "websocket":
            return super().do_GET()
        key = self.headers.get("Sec-WebSocket-Key", "")
        accept = base64.b64encode(hashlib.sha1((key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").encode()).digest()).decode()
        self.close_connection = True
        self.wfile.write(("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
                          f"Sec-WebSocket-Accept: {accept}\r\n\r\n").encode())
        self.wfile.flush()
        self.connection.settimeout(IDLE)
        try:
            self.echo()
        except OSError:
            pass

    def read(self, n):
        data = self.rfile.read(n)
        if len(data) != n:
            raise ConnectionError("closed")
        return data

    def send(self, opcode, payload):  # every payload is at most MESSAGE_MAX, so two length bytes are enough
        length = bytes([len(payload)]) if len(payload) < 126 else bytes([126]) + struct.pack("!H", len(payload))
        self.wfile.write(bytes([0x80 | opcode]) + length + payload)
        self.wfile.flush()

    def echo(self):
        while True:
            first, second = self.read(2)
            opcode, length = first & 0x0F, second & 0x7F
            if length == 126:
                length = struct.unpack("!H", self.read(2))[0]
            if length == 127 or length > MESSAGE_MAX or not second & 0x80:
                return self.send(8, struct.pack("!H", 1002))
            mask = self.read(4)
            payload = bytes(b ^ mask[i % 4] for i, b in enumerate(self.read(length)))
            if opcode == 8:
                return self.send(8, payload[:2])
            if opcode == 9:
                self.send(10, payload)
            elif opcode in (1, 2):
                self.send(opcode, payload)


def main(argv):
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), functools.partial(Handler, directory=argv[0]))
    print(f"Serving HTTP on 127.0.0.1 port {server.server_port} (with a WebSocket echo on /ws)", flush=True)
    server.serve_forever()


if __name__ == "__main__":
    main(sys.argv[1:])
