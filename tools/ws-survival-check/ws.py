#!/usr/bin/env python3
"""WebSocket echo server and survival client for check.py (RFC 6455 text frames, standard library only).

As a script it is the echo server on the machine: `ws.py PORT` serves on 127.0.0.1; a plain GET answers 200.
"""
import base64
import collections
import hashlib
import os
import select
import socket
import socketserver
import ssl
import struct
import sys
import time

GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
CONTINUATION, TEXT, CLOSE, PING, PONG = 0x0, 0x1, 0x8, 0x9, 0xA
MAX_FRAME = 1 << 20


def accept_key(key):
    return base64.b64encode(hashlib.sha1((key + GUID).encode()).digest()).decode()


def frame(opcode, payload, mask):
    head = bytearray([0x80 | opcode])
    bit = 0x80 if mask else 0
    if len(payload) < 126:
        head.append(bit | len(payload))
    elif len(payload) < 1 << 16:
        head.append(bit | 126)
        head += struct.pack(">H", len(payload))
    else:
        head.append(bit | 127)
        head += struct.pack(">Q", len(payload))
    if mask:
        key = os.urandom(4)
        head += key
        payload = bytes(b ^ key[i % 4] for i, b in enumerate(payload))
    return bytes(head) + payload


def parse(buffer):
    """Takes one frame off the front of buffer: (opcode, payload), or None while it is incomplete."""
    if len(buffer) < 2:
        return None
    opcode, masked, size, at = buffer[0] & 0x0F, buffer[1] & 0x80, buffer[1] & 0x7F, 2
    if size == 126:
        if len(buffer) < 4:
            return None
        size, at = struct.unpack(">H", buffer[2:4])[0], 4
    elif size == 127:
        if len(buffer) < 10:
            return None
        size, at = struct.unpack(">Q", buffer[2:10])[0], 10
    if size > MAX_FRAME:
        raise ConnectionError(f"frame of {size} bytes")
    key = None
    if masked:
        if len(buffer) < at + 4:
            return None
        key, at = bytes(buffer[at:at + 4]), at + 4
    if len(buffer) < at + size:
        return None
    payload = bytes(buffer[at:at + size])
    if key:
        payload = bytes(b ^ key[i % 4] for i, b in enumerate(payload))
    del buffer[:at + size]
    return opcode, payload


def read_head(sock):
    """Reads an HTTP head; returns (first line, lowercased headers, bytes read past it)."""
    data = bytearray()
    while b"\r\n\r\n" not in data:
        chunk = sock.recv(4096)
        if not chunk or len(data) > 65536:
            raise ConnectionError(f"no HTTP head: {bytes(data[:200])!r}")
        data += chunk
    head, rest = bytes(data).split(b"\r\n\r\n", 1)
    lines = head.decode("latin-1").split("\r\n")
    headers = {k.strip().lower(): v.strip() for k, _, v in (line.partition(":") for line in lines[1:])}
    return lines[0], headers, bytearray(rest)


class Echo(socketserver.BaseRequestHandler):
    def handle(self):
        try:
            _, headers, buffer = read_head(self.request)
            if headers.get("upgrade", "").lower() != "websocket":
                self.request.sendall(b"HTTP/1.1 200 OK\r\nContent-Length: 10\r\nConnection: close\r\n\r\nws-echo-ok")
                return
            self.request.sendall(("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
                                  f"Sec-WebSocket-Accept: {accept_key(headers['sec-websocket-key'])}\r\n\r\n").encode())
            print("echo: websocket open", flush=True)
            while True:
                got = parse(buffer)
                if got is None:
                    chunk = self.request.recv(4096)
                    if not chunk:
                        break
                    buffer += chunk
                    continue
                opcode, payload = got
                if opcode == CLOSE:
                    self.request.sendall(frame(CLOSE, payload, False))
                    break
                if opcode == PING:
                    self.request.sendall(frame(PONG, payload, False))
                elif opcode != PONG:
                    self.request.sendall(frame(opcode, payload, False))
        except (OSError, ConnectionError) as error:
            print(f"echo: {error}", flush=True)
        print("echo: connection ended", flush=True)


class Server(socketserver.ThreadingTCPServer):
    daemon_threads = True
    allow_reuse_address = True


def connect(address, hostname, cafile, timeout=10):
    """TLS to address with the name hostname, as a browser reaching the edge."""
    raw = socket.create_connection(address, timeout=timeout)
    return ssl.create_default_context(cafile=cafile).wrap_socket(raw, server_hostname=hostname)


def upgrade(address, hostname, cafile):
    sock = connect(address, hostname, cafile)
    key = base64.b64encode(os.urandom(16)).decode()
    sock.sendall((f"GET /ws HTTP/1.1\r\nHost: {hostname}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
                  f"Origin: https://{hostname}\r\nSec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n").encode())
    status, headers, rest = read_head(sock)
    if " 101 " not in status + " " or headers.get("sec-websocket-accept") != accept_key(key):
        body = bytes(rest[:300])
        sock.close()
        raise ConnectionError(f"upgrade refused: {status} {body!r}")
    sock.setblocking(False)
    return sock, rest


def echo_once(sock, buffer, payload):
    """Sends payload on an upgraded socket and returns once it comes back (the socket's timeout bounds each step)."""
    sock.sendall(frame(TEXT, payload, True))
    while True:
        got = parse(buffer)
        if got is None:
            chunk = sock.recv(65536)
            if not chunk:
                raise ConnectionError("end of stream before the echo")
            buffer += chunk
            continue
        if got[0] == CLOSE:
            raise ConnectionError(f"closed before the echo: {got[1]!r}")
        if got[0] == TEXT:
            if got[1] != payload:
                raise ConnectionError(f"echoed {got[1][:40]!r}, sent {payload[:40]!r}")
            return


class Closed(ConnectionError):
    """The peer sent a close frame with this status code."""

    def __init__(self, code, text):
        super().__init__(f"close frame code={code} text={text!r}")
        self.code = code


class Client:
    """The held websocket: seq=N once a second, every echo required in order on the one connection."""

    def __init__(self, address, hostname, cafile, log):
        self.target, self.log = (address, hostname, cafile), log
        self.sock, self.buffer = None, bytearray()
        self.pending = collections.deque()  # sequence numbers awaiting their echo
        self.payload, self.sent_at, self.rtt, self.violations = {}, {}, {}, []
        self.closed = None  # (seconds, reason, close code) once the connection is gone; 1006 is no close frame
        self.pad = 0  # extra bytes per message, so check.py can see which carrier holds this connection
        self.start = None

    def open(self):
        self.sock, self.buffer = upgrade(*self.target)

    def elapsed(self):
        return time.monotonic() - self.start if self.start else 0.0

    def drop(self, reason, code=1006):
        self.closed = (self.elapsed(), reason, code)
        self.log(f"t={self.closed[0]:6.1f}s held websocket CLOSED unechoed={list(self.pending)[:8]} reason={reason}")
        self.sock.close()
        self.sock = None

    def receive(self, wait):
        if not (self.sock.pending() or select.select([self.sock], [], [], wait)[0]):
            return
        try:
            chunk = self.sock.recv(65536)
        except ssl.SSLWantReadError:
            return
        if not chunk:
            raise ConnectionError("end of stream without a close frame")
        self.buffer += chunk
        while (got := parse(self.buffer)) is not None:
            opcode, payload = got
            if opcode == CLOSE:
                code = struct.unpack(">H", payload[:2])[0] if len(payload) >= 2 else 1005
                if len(payload) >= 2:
                    try:
                        self.send(CLOSE, payload[:2])
                    except (OSError, ConnectionError):
                        pass
                raise Closed(code, payload[2:])
            if opcode == PING:
                self.send(PONG, payload)
            elif opcode == TEXT:
                self.echoed(payload)

    def echoed(self, payload):
        want = self.pending[0] if self.pending else None
        if want is None or payload != self.payload[want]:
            self.violations.append((self.elapsed(), f"got {payload[:20]!r}, want seq={want}"))
            self.log(f"t={self.elapsed():6.1f}s ORDER got {payload[:20]!r}, want seq={want}")
            if payload not in (self.payload[s] for s in self.pending):
                return
            while self.payload[self.pending[0]] != payload:
                self.pending.popleft()
        seq = self.pending.popleft()
        self.rtt[seq] = time.monotonic() - self.sent_at[seq]

    def send(self, opcode, payload):
        self.sock.setblocking(True)
        self.sock.settimeout(10)
        try:
            self.sock.sendall(frame(opcode, payload, True))
        finally:
            self.sock.setblocking(False)

    def run(self, duration, grace, on_second):
        self.start = time.monotonic()
        seq, last_rtt = 0, 0.0
        while seq < duration or (self.pending and self.sock and self.elapsed() < duration + grace):
            if seq < duration and self.elapsed() >= seq:
                on_second(seq)
                seq += 1
                if self.sock:
                    pad = self.pad
                    self.payload[seq] = f"seq={seq}".encode() + (b" " + b"x" * pad if pad else b"")
                    self.sent_at[seq] = time.monotonic()
                    self.pending.append(seq)
                    try:
                        self.send(TEXT, self.payload[seq])
                    except (OSError, ConnectionError) as error:
                        self.drop(f"send: {error}")
                if self.rtt:
                    last_rtt = self.rtt[max(self.rtt)]
                oldest = time.monotonic() - self.sent_at[self.pending[0]] if self.pending else 0.0
                self.log(f"t={self.elapsed():6.1f}s second={seq} echoed={len(self.rtt)} waiting={len(self.pending)} "
                         f"oldest_wait={oldest:.1f}s last_rtt_ms={last_rtt * 1000:.0f} "
                         f"held={'open' if self.sock else 'DOWN'}")
            wait = max(0.0, min(seq - self.elapsed(), 0.5)) if seq < duration else 0.5
            if self.sock is None:
                time.sleep(wait)
                continue
            try:
                self.receive(wait)
            except Closed as closed:
                self.drop(str(closed), closed.code)
            except (OSError, ConnectionError) as error:
                self.drop(str(error))
        self.duration = seq

    def close(self):
        """Ends the held websocket cleanly, so a draining edge has nothing left to keep."""
        if self.sock:
            try:
                self.send(CLOSE, struct.pack(">H", 1000))
            except (OSError, ConnectionError):
                pass
            self.sock.close()
            self.sock = None


if __name__ == "__main__":
    with Server(("127.0.0.1", int(sys.argv[1])), Echo) as server:
        server.serve_forever()
