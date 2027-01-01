#!/usr/bin/env python3
"""How a deploy of ours ended, posted to the status Worker (status/README.md "Problems"): tools/release/release.py and gated-deploy.py
call report_deploy. It is signed with the deploy key, which can write this one row and nothing else."""
import hashlib
import hmac
import json
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def post(url, key_file, name, fields):
    """Raises RuntimeError with what went wrong; the key never leaves this process."""
    parts = urllib.parse.urlsplit(url)
    if parts.scheme != "https" or not parts.hostname or "@" in parts.netloc or parts.path not in ("", "/") or parts.query or parts.fragment:
        raise RuntimeError("the status address must be a bare https:// origin")
    key = Path(key_file).read_text().strip()
    if len(key) < 32:
        raise RuntimeError(f"{key_file} must hold a key of 32 characters or more")
    ts = int(time.time() * 1000)
    body = json.dumps({"host": name, "ts": ts, **fields})
    signature = hmac.new(key.encode(), f"{name}\n{ts}\n{body}".encode(), hashlib.sha256).hexdigest()
    request = urllib.request.Request(url.rstrip("/") + "/api/report", method="POST", data=body.encode(), headers={
        "content-type": "application/json", "x-status-signature": signature,
        "user-agent": "paperboat-deploy-report/1"})  # Cloudflare refuses the default Python agent (error 1010)
    try:
        with urllib.request.build_opener(NoRedirect()).open(request, timeout=10) as response:
            status = response.status
    except urllib.error.HTTPError as error:
        status = error.code
    except OSError as error:
        raise RuntimeError(f"the status Worker did not answer: {error}") from None
    if status != 200:
        raise RuntimeError(f"the status Worker refused the report (HTTP {status})")


def report_deploy(cfg, result, what, reason=""):
    """Tell the Problems page how a deploy ended: kept, rolled_back, not_rolled_back or held (release.json "status"). A report that
    does not arrive is said and never changes the deploy's own result."""
    try:
        status = cfg["status"]
        post(status["url"], Path(status["key_file"]).expanduser(), "deploy", {"deploy": {"result": result, "what": what[:200], "reason": reason[:300]}})
    except KeyError as missing:
        print(f"the Problems page was not told: release.json has no {missing} (tools/release/release.example.json)", file=sys.stderr)
    except (RuntimeError, OSError) as error:
        print(f"the Problems page was not told: {error}", file=sys.stderr)

