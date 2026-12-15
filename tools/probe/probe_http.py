#!/usr/bin/env python3
"""probe.sh's helper: one HTTP request with evidence on failure, and the JSON line of a failed step.

  probe_http.py fetch IP URL MARKER   GET URL/ through IP; exit 0 when the answer serves MARKER as a line, else
                                      print one JSON evidence line (status, headers, body, support reference,
                                      edge address, UTC time) and exit 1
  probe_http.py failed NAME SECONDS WHY_FILE EVIDENCE_FILE RECOVERED   print the failed step's JSON line

Nothing recorded may carry a credential: Authorization/Cookie/Set-Cookie and other secret-looking headers are
dropped, and every recorded text goes through redact()."""
import json, os, re, subprocess, sys, tempfile
from datetime import datetime, timezone

BODY_MAX = 512
SECRET_HEADER = re.compile(r"cookie|auth|token|secret|passw|session|signature|credential|api-?key|-key$|proof|nonce|grant", re.I)
REFERENCE = re.compile(r"support_[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}")
SECRET_WORD = (r"token|secret|passw(?:or)?d|passwd|cookie|authorization|api[_-]?key|private[_-]?key|session|signature|"
               r"credential|grant|dsn|code|state|ticket|jwt")
REDACTIONS = [
    (re.compile(r"(?i)\b((?:set-)?cookie|(?:proxy-)?authorization)\s*:[^\r\n]*"), r"\1: [redacted]"),
    (re.compile(r"(?i)\b([a-z][a-z0-9+.-]*://)[^/\s\"'<>]*@"), r"\1[redacted]@"),
    (re.compile(r"(?i)\b((?:https?|wss?)://[^\s\"'<>?#]*)[?#][^\s\"'<>]*"), r"\1?[redacted]"),
    (re.compile(r"eyJ[A-Za-z0-9_-]{8,}(?:\.[A-Za-z0-9_-]*)*"), "[redacted]"),
    (re.compile(r"(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{6,}"), r"\1 [redacted]"),
    (re.compile(r"(?i)((?:[\w-]*(?:token|secret|passw(?:or)?d|cookie|authorization|api[_-]?key|private[_-]?key|session|"
                r"signature|credential|dsn)[\w-]*|(?<![\w-])(?:" + SECRET_WORD + r"))\\?[\"']?\s*=\s*|"
                r"[\w-]*(?:" + SECRET_WORD.replace("|code|state", "") + r")[\w-]*\\?[\"']\s*:\s*|"
                r"(?<![\w-])(?:token|secret|password|api[_-]?key)\s*:\s*)"
                r"(\\?\"[^\"]*\"?|'[^']*'?|[^\s&;,<>\"']+)"), r"\1[redacted]"),
    # Any other long opaque string; support references stay, they are what a failure is traced by.
    (re.compile(r"(?<![A-Za-z0-9_-])(?!support_)[A-Za-z0-9_-]{40,}"), "[redacted]"),
]


def redact(text):
    value = os.environ.get("CANARY_ENV_VALUE", "")
    if len(value) >= 6:
        text = text.replace(value, "[redacted]")
    for pattern, replacement in REDACTIONS:
        text = pattern.sub(replacement, text)
    return text


def utc():
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z"


def headers_of(raw):
    """The last response's status line and headers, without any that can carry a credential."""
    blocks = [b for b in re.split(r"\r?\n\r?\n", raw) if b.startswith("HTTP/")]
    out = []
    for line in blocks[-1].splitlines()[:41] if blocks else []:
        name, colon, value = line.partition(":")
        if line.startswith("HTTP/"):
            out.append(line.strip())
        elif colon and not SECRET_HEADER.search(name.strip()):
            value = value.strip()
            if name.strip().lower() in ("location", "content-location", "refresh", "link"):
                value = re.sub(r"[?#][^\s>;,]*", "?[redacted]", value)
            if name.strip().lower() != "x-paperboat-reference":
                value = redact(value)
            out.append(f"{name.strip()}: {value[:300]}")
    return out


def fetch(ip, url, marker):
    """None when URL/ through IP serves the marker, else the evidence of this request."""
    scheme, _, rest = url.partition("://")
    host = rest.split("/", 1)[0]
    port = host.rsplit(":", 1)[1] if ":" in host else ("80" if scheme == "http" else "443")
    host = host.split(":", 1)[0]
    at = utc()
    with tempfile.TemporaryDirectory() as tmp:
        head, body = os.path.join(tmp, "head"), os.path.join(tmp, "body")
        try:
            done = subprocess.run(["curl", "-sS", "--max-time", "10", "--max-filesize", "1048576", "--resolve",
                                   f"{host}:{port}:{ip}", "-D", head, "-o", body, "-w", "%{http_code} %{remote_ip}",
                                   url + "/"], capture_output=True, text=True, errors="replace", timeout=15)
            rc, written, error = done.returncode, done.stdout, done.stderr
        except subprocess.TimeoutExpired:
            rc, written, error = 28, "", "curl did not finish in 15 seconds"

        def read(path):
            try:
                with open(path, "rb") as f:
                    return f.read(65536).decode(errors="replace")
            except OSError:
                return ""

        raw_head, text = read(head), read(body)
    code, _, remote = written.partition(" ")
    status = int(code) if code.isdigit() else 0
    served = marker in text.splitlines()
    if rc == 0 and 200 <= status < 400 and served:
        return None
    first = "wrong-content" if rc == 0 and 200 <= status < 400 else str(status) if status else f"curl-exit-{rc}"
    found = re.search(r"(?im)^x-paperboat-reference:\s*(\S+)", raw_head)
    reference = found.group(1) if found and REFERENCE.fullmatch(found.group(1)) else None
    if not reference:
        in_body = REFERENCE.search(text)
        reference = in_body.group(0) if in_body else ""
    # The node that made the answer, as it reports itself. An edge can forward the visitor to the node holding the name,
    # so this is not always the node at `edge` (the address dialed): logs are searched on the node named here.
    named = re.search(r"(?im)^x-paperboat-edge-node:\s*([A-Za-z0-9._-]{1,64})\s*$", raw_head)
    node = named.group(1) if named else ""
    # Redact before cutting, so a secret that straddles the cut cannot escape its pattern.
    shown = redact(text[:8192]).encode()[:BODY_MAX].decode(errors="ignore")
    return {"utc": at, "url": redact(url.split("?", 1)[0].split("#", 1)[0]), "edge": ip, "served_by": remote.strip(),
            "node": node, "result": first, "status": status, "curl_exit": rc, "curl_error": redact(error.strip())[:300],
            "reference": reference, "headers": headers_of(raw_head), "body": shown}


def failed(name, seconds, why, evidence_lines, recovered):
    """A failed step's record. A request's first and last failure keep headers and body; the ones between keep only
    what traces them, so a step that retries for 20 s stays small."""
    step = {"step": name, "ok": False, "seconds": seconds, "error": redact(why).strip(), "utc": utc()}
    if recovered:
        step["recovered"] = True
    evidence = []
    for line in evidence_lines:
        try:
            evidence.append(json.loads(line))
        except ValueError:
            pass
    last = {e["edge"]: i for i, e in enumerate(evidence)}
    seen = set()
    for i, e in enumerate(evidence):
        if e["edge"] in seen and last[e["edge"]] != i:
            evidence[i] = {k: e.get(k, "") for k in ("utc", "edge", "served_by", "node", "result", "reference")}
        seen.add(e["edge"])
    if evidence:
        step["evidence"] = evidence[:40]
    references = sorted(set(REFERENCE.findall(why)) | {e["reference"] for e in evidence if e.get("reference")})
    if references:
        step["references"] = references[:20]
    return step


def main(argv):
    if argv[0] == "fetch":
        evidence = fetch(*argv[1:4])
        if evidence is None:
            return 0
        print(json.dumps(evidence, separators=(",", ":")))
        return 1
    name, seconds, why_file, evidence_file, recovered = argv[1:6]
    with open(why_file, "rb") as f:
        why = f.read().decode(errors="replace")
    # The reference may sit before the kept tail, so it is looked for in all of the output.
    early = [r for r in REFERENCE.findall(why) if r not in why[-600:]]
    why = redact(why)[-600:] or "no output"
    if early:
        why = f"{' '.join(early[-3:])} ... {why}"
    try:
        with open(evidence_file) as f:
            lines = f.read().splitlines()
    except OSError:
        lines = []
    print(json.dumps(failed(name, int(seconds), why, lines, recovered == "1"), separators=(",", ":")))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
