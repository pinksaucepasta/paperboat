#!/usr/bin/env python3
"""probe.sh's WebSocket hold: one connection to URL/ws through one edge address, held open while a message goes out
every interval and each must come back unchanged. One attempt, no reconnect: any drop or missed echo fails.

  probe_ws.py IP URL MARKER   exit 0 when the connection held and every message was echoed, else print one JSON
                              evidence line (probe_http.py's fields plus close_code, last_echo_utc, sent, echoed,
                              held_seconds) and exit 1
  CANARY_WS_HOLD (90)          seconds from the first message to the last
  CANARY_WS_INTERVAL (10)      seconds between messages
  CANARY_WS_ECHO_TIMEOUT (10)  seconds an echo may take

close_code is the peer's close frame's code (1005 when it has none), 1006 when the connection ended without one, and
null when it was still open (a missed or wrong echo) or never upgraded."""
import base64, hashlib, json, os, socket, ssl, struct, sys, time

from probe_http import BODY_MAX, REFERENCE, headers_of, redact, utc

OPEN_TIMEOUT = 10
FRAME_MAX = 65536


class Failed(Exception):
    def __init__(self, result, detail="", close_code=None):
        super().__init__(result)
        self.result, self.detail, self.close_code = result, detail, close_code


def frame(opcode, payload, mask=None):
    """One final, masked client frame (payloads here are far below 64 KiB)."""
    mask = os.urandom(4) if mask is None else mask
    length = bytes([0x80 | len(payload)]) if len(payload) < 126 else bytes([0x80 | 126]) + struct.pack("!H", len(payload))
    return bytes([0x80 | opcode]) + length + mask + bytes(b ^ mask[i % 4] for i, b in enumerate(payload))


def take_frame(buffer):
    """(opcode, payload) cut off the front of the bytearray, or None until a whole server frame is there."""
    if len(buffer) < 2:
        return None
    first, second = buffer[0], buffer[1]
    length, at = second & 0x7F, 2
    if length >= 126:
        size = 2 if length == 126 else 8
        if len(buffer) < at + size:
            return None
        length, at = int.from_bytes(buffer[at:at + size], "big"), at + size
    if second & 0x80 or not first & 0x80 or length > FRAME_MAX:
        raise Failed("ws-protocol-error", "masked, fragmented or oversized frame from the server")
    if len(buffer) < at + length:
        return None
    payload = bytes(buffer[at:at + length])
    del buffer[:at + length]
    return first & 0x0F, payload


def open_socket(ip, url):
    """(socket upgraded to a WebSocket, bytes already read past the answer, the answer's head)."""
    scheme, _, rest = url.partition("://")
    authority = rest.split("/", 1)[0]
    host, _, port = authority.partition(":")
    port = int(port or (80 if scheme == "http" else 443))
    sock = socket.create_connection((ip, port), timeout=OPEN_TIMEOUT)
    try:
        if scheme != "http":
            sock = ssl.create_default_context().wrap_socket(sock, server_hostname=host)
        key = base64.b64encode(os.urandom(16)).decode()
        sock.sendall((f"GET /ws HTTP/1.1\r\nHost: {authority}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
                      f"Sec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\nUser-Agent: paperboat-canary\r\n\r\n").encode())
        data, deadline = b"", time.monotonic() + OPEN_TIMEOUT
        while b"\r\n\r\n" not in data:
            sock.settimeout(max(0.001, deadline - time.monotonic()))
            chunk = sock.recv(4096)
            if not chunk or len(data) > FRAME_MAX:
                raise Failed("ws-upgrade-no-answer", "the connection ended before the upgrade answer")
            data += chunk
        head, _, early = data.partition(b"\r\n\r\n")
        head = head.decode(errors="replace")
        words = head.split("\r\n", 1)[0].split()
        status = int(words[1]) if len(words) > 1 and words[1].isdigit() else 0
        accept = base64.b64encode(hashlib.sha1((key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").encode()).digest()).decode()
        if status != 101 or accept not in head:
            body = early
            try:  # a refusal's page names the support reference
                sock.settimeout(2)
                while len(body) < 8192 and (chunk := sock.recv(4096)):
                    body += chunk
            except OSError:
                pass
            error = Failed(f"ws-upgrade-{status}", body[:8192].decode(errors="replace"))
            error.head, error.status = head, status
            raise error
        return sock, bytearray(early), head
    except BaseException:
        sock.close()
        raise


def exchange(sock, buffer, marker, hold, interval, echo_timeout, state):
    """Sends a message at 0, interval, ... up to hold seconds; returns when every one of them came back in time."""
    total = int(hold / interval + 1e-9) + 1
    start = state["start"] = time.monotonic()
    waiting = []  # (payload, deadline), oldest first
    while True:
        now = time.monotonic()
        if state["sent"] < total and now >= start + state["sent"] * interval:
            payload = f"{marker} {state['sent'] + 1}".encode()
            sock.settimeout(echo_timeout)
            sock.sendall(frame(1, payload))
            state["sent"] += 1
            waiting.append((payload, time.monotonic() + echo_timeout))
            continue
        while (got := take_frame(buffer)) is not None:
            opcode, payload = got
            if opcode == 8:
                code = int.from_bytes(payload[:2], "big") if len(payload) >= 2 else 1005
                raise Failed(f"ws-close-{code}", payload[2:].decode(errors="replace"), code)
            if opcode == 9:
                sock.sendall(frame(10, payload))
            elif opcode in (1, 2):
                if not waiting or payload != waiting[0][0]:
                    raise Failed("ws-wrong-echo", payload[:200].decode(errors="replace"))
                waiting.pop(0)
                state["echoed"] += 1
                state["last_echo_utc"] = utc()
        if state["echoed"] == total:
            return
        if waiting and time.monotonic() >= waiting[0][1]:
            raise Failed("ws-missed-echo", f"message {state['echoed'] + 1} was not echoed within {echo_timeout:g} s")
        due = [waiting[0][1]] if waiting else []
        if state["sent"] < total:
            due.append(start + state["sent"] * interval)
        sock.settimeout(max(0.001, min(due) - time.monotonic()))
        try:
            chunk = sock.recv(4096)
        except TimeoutError:
            continue
        if not chunk:
            raise Failed("ws-eof", "the connection ended without a close frame", 1006)
        buffer += chunk


def probe(ip, url, marker, hold=90.0, interval=10.0, echo_timeout=10.0):
    """None when the connection held and echoed everything, else the evidence of what ended it."""
    url = url.split("?", 1)[0].split("#", 1)[0].rstrip("/")
    state = {"sent": 0, "echoed": 0, "last_echo_utc": None, "start": None}
    sock, head, status = None, "", 0
    try:
        try:
            sock, buffer, head = open_socket(ip, url)
            status = 101
            exchange(sock, buffer, marker, hold, interval, echo_timeout, state)
            try:
                sock.sendall(frame(8, struct.pack("!H", 1000)))
            except OSError:
                pass  # every echo arrived and the hold is over
            return None
        except Failed as error:
            head, status = getattr(error, "head", head), getattr(error, "status", status)
            failure = error
        except OSError as error:  # reset, TLS error, refused, timed out
            what = f"{type(error).__name__}: {error}"
            failure = Failed("ws-connection-lost", what, 1006) if sock else Failed("ws-connect-failed", what)
    finally:
        if sock:
            sock.close()
    reference = reference_header(head) or next(iter(REFERENCE.findall(failure.detail)), "")
    # Redact before cutting, so a secret that straddles the cut cannot escape its pattern.
    return {"utc": utc(), "url": redact(url) + "/ws", "edge": ip, "served_by": ip if status else "",
            "result": failure.result, "status": status, "close_code": failure.close_code,
            "last_echo_utc": state["last_echo_utc"], "sent": state["sent"], "echoed": state["echoed"],
            "held_seconds": round(time.monotonic() - state["start"], 1) if state["start"] else 0,
            "reference": reference, "headers": headers_of(head + "\r\n\r\n"),
            "body": redact(failure.detail).encode()[:BODY_MAX].decode(errors="ignore")}


def reference_header(head):
    for line in head.split("\r\n"):
        name, _, value = line.partition(":")
        if name.strip().lower() == "x-paperboat-reference" and REFERENCE.fullmatch(value.strip()):
            return value.strip()
    return ""


def line_of(e):
    """The step's error text: what an alert line shows."""
    return (f"edge {e['edge']}: {e['result']} close_code={e['close_code'] if e['close_code'] is not None else 'none'} "
            f"after {e['held_seconds']} s, echoed {e['echoed']}/{e['sent']}, last_echo={e['last_echo_utc'] or 'never'} "
            f"ref={e['reference'] or 'none'}")


def main(argv):
    ip, url, marker = argv[:3]
    seconds = [float(os.environ.get(name) or default) for name, default in
               (("CANARY_WS_HOLD", 90), ("CANARY_WS_INTERVAL", 10), ("CANARY_WS_ECHO_TIMEOUT", 10))]
    evidence = probe(ip, url, marker, *seconds)
    if evidence is None:
        return 0
    print(json.dumps(evidence, separators=(",", ":")))
    print(line_of(evidence), file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
