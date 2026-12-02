"""Push one host-health report (hosts, canary, deploy) to the admin panel with a write-only service token.

PAPERBOAT_HEALTH_REPORT_URL (the server's origin) and PAPERBOAT_HEALTH_REPORT_TOKEN_FILE (a mode-0600 file holding the token)
are optional; without them nothing is sent. The token (the server's PAPERBOAT_HEALTH_REPORT_TOKEN) can post these three reports
and do nothing else: a machine that reports health is not an operator with a password and an authenticator code (the old
operator login spent a code per report; the server refuses a code step it has seen, so concurrent callers locked the
reporter out for hours on 12-02). Edges never report here: each edge's certificate renewal rides in its own heartbeat.
Best effort: a failed push never fails the caller.
"""
import json
import os
import re
import sys
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

PATH = "/v1/operations/host-health/reports"
TOKEN = re.compile(r"[\x21-\x7e]{32,512}")  # printable ASCII, no space or control character: what the server accepts, minus what could break a header


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def send(url, token_file, source, payload):
    parts = urllib.parse.urlsplit(url)
    if parts.scheme != "https" or not parts.hostname or parts.username is not None or parts.password is not None or parts.path not in ("", "/") or parts.query or parts.fragment:
        raise RuntimeError("PAPERBOAT_HEALTH_REPORT_URL must be a bare https:// origin: the token is sent to it")
    token = Path(token_file).read_text().strip()
    if not TOKEN.fullmatch(token):  # one printable line: a malformed file must not put its content into an error message or a header
        raise RuntimeError("the health report token file must hold one token (32 to 512 printable characters, no spaces)")
    request = urllib.request.Request(url.rstrip("/") + PATH, method="POST", data=json.dumps({"source": source, "payload": payload}).encode(),
                                     headers={"content-type": "application/json", "authorization": f"Bearer {token}"})
    try:
        # No redirects: the token never leaves the configured HTTPS origin.
        with urllib.request.build_opener(NoRedirect()).open(request, timeout=10) as response:
            status = response.status
    except urllib.error.HTTPError as error:
        status = error.code
    if status != 200:
        raise RuntimeError(f"host health report refused (HTTP {status})")


def push(source, payload):
    """None when the report arrived or nothing is configured; otherwise the error text. Never raises."""
    url, token_file = os.environ.get("PAPERBOAT_HEALTH_REPORT_URL"), os.environ.get("PAPERBOAT_HEALTH_REPORT_TOKEN_FILE")
    if not url or not token_file:
        return None
    try:
        send(url, token_file, source, payload)
        return None
    except Exception as error:  # never mask the caller's own result
        message = str(error) or type(error).__name__
        print(f"health report failed: {message}", file=sys.stderr)
        return message
