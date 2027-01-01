#!/usr/bin/env python3
"""Status page probe (vantage point): real user-path checks, signed and posted to the status Worker.

A vantage point checks its own internet first and again after any failure; if that fails, it sends a heartbeat with no results,
so a broken probe host can never make a service look down. Config (JSON, path in STATUS_PROBE_CONFIG; never committed):
  url        the Worker's /api/probe endpoint        vantage   this host's name in status/config/components.ts
  key_file   file holding the vantage's signing key  net_urls  two or more URLs that must answer for "my internet works"
  checks     [{unit, kind: http|relay|tuf|tcp|carrier_tunnel, url|host+port, expect?, redirect? (a 3xx is healthy), status? (the one healthy code), resolve_all? (every DNS address),
              pin? (sha256//<base64 public key hash> for one check)}]; a carrier_tunnel url is the server-advertised tunnel URL, copied, never built
  nodes_url  the Worker's /api/probe/nodes: the managed edge and relay nodes to check (the server's inventory, relayed and signed like a report);
             edge_check_url  a public tunnel URL fetched through each edge node's address, edge_expect (optional) a string its body must hold, edge_status (optional) the one healthy code
  relay_set_cmd  a shell command that prints this host's canary machine's relay file (the signed candidate set its daemon keeps); relay checks
             trust the key the SIGNED set names for that relay, the way clients do, so a certificate rotation follows the set, never this config  steps     {probe.sh step name: unit} for canary steps run on this host
Run on a probe device by a timer; direct_checks.py uses the same checks for a deploy. A device that also runs real pb commands passes their
results to report().
"""
import base64, hashlib, hmac, ipaddress, json, os, re, socket, ssl, subprocess, sys, time, urllib.request
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone

CHECK_TIMEOUT = 10


def curl(url, resolve=None, pin=None, insecure=False):
    """(http_code, seconds, body) or raises RuntimeError with the curl error."""
    cmd = ["curl", "-sS", "--max-time", str(CHECK_TIMEOUT), "-o", "-", "-w", "\n%{http_code} %{time_total}"]
    if resolve:
        cmd += ["--resolve", resolve]
    if insecure or pin:  # a relay's certificate is private (no CA): its identity is the pinned key when the signed set names one, else only validity is judged
        cmd.append("-k")
    if pin:
        cmd += ["--pinnedpubkey", pin]  # checked even with -k
    done = subprocess.run(cmd + [url], capture_output=True, timeout=CHECK_TIMEOUT + 5)
    if done.returncode != 0:
        raise RuntimeError(done.stderr.decode(errors="replace").strip()[-150:] or f"curl exit {done.returncode}")
    body, _, tail = done.stdout.rpartition(b"\n")
    code, seconds = tail.decode().split()
    return int(code), float(seconds), body.decode(errors="replace")


def relay_pins(text, now=None):
    """{(host, port): 'sha256//<base64>'} from a relay file (the daemon's copy of the signed candidate set). The set is already
    verified by the daemon that wrote it. An expired or unreadable set raises ValueError('relay set unreadable: <why>'): a probe that
    is told to pin must never fall back to an unpinned check."""
    try:
        token = json.loads(text)["candidate_set"]
        payload = token.split(".")[1]
        claims = json.loads(base64.urlsafe_b64decode(payload + "=" * (-len(payload) % 4)))
        if claims["exp"] <= (now if now is not None else time.time()):
            raise ValueError("relay set unreadable: the signed set has expired")
        pins = {}
        for node in claims["nodes"]:
            spki = node.get("tls_spki_sha256")
            if spki and node.get("endpoint_host") and node.get("endpoint_tcp_port"):
                raw = base64.urlsafe_b64decode(spki + "=" * (-len(spki) % 4))
                pins[(node["endpoint_host"], int(node["endpoint_tcp_port"]))] = "sha256//" + base64.b64encode(raw).decode()
        return pins
    except (ValueError, KeyError, TypeError, IndexError, AttributeError) as error:
        if str(error).startswith("relay set unreadable"):
            raise
        raise ValueError("relay set unreadable: the output is not exactly one signed relay set (is the glob matching one file?)") from error


def load_relay_pins(cfg):
    """None when no relay_set_cmd is configured (relay checks then judge validity only); else the pins, or ValueError('relay set unreadable: <why>')."""
    cmd = cfg.get("relay_set_cmd")
    if not cmd:
        return None
    try:
        done = subprocess.run(cmd, shell=True, capture_output=True, text=True, timeout=20)
    except (OSError, subprocess.TimeoutExpired) as error:
        raise ValueError(f"relay set unreadable: the command failed ({type(error).__name__})") from error
    if done.returncode != 0:
        raise ValueError(f"relay set unreadable: the command exited {done.returncode}")
    return relay_pins(done.stdout)


def with_identities(checks, pins, why=""):
    """With a relay_set_cmd (pins is not None) every relay check carries the key the signed set names for its host and port, or fails
    saying why: an unreadable set (`why`) or a set that names no key for that relay. Without one the check judges validity only."""
    out = []
    for c in checks:
        if c.get("kind") == "relay" and "pin" not in c and (pins is not None or why):
            hostport = c["url"].split("://", 1)[1].split("/", 1)[0]
            host, _, port = hostport.rpartition(":")
            pin = (pins or {}).get((host, int(port))) if port.isdigit() else None
            c = {**c, "pin": pin} if pin else {**c, "fail": why or f"relay set names no key for {hostport}"}
        out.append(c)
    return out


def cert_valid_now(host, port, now=None):
    """The relay's leaf certificate is inside its validity period (clients check this too: nodetls verifies the leaf against itself)."""
    context = ssl.create_default_context()
    context.check_hostname, context.verify_mode = False, ssl.CERT_NONE
    with socket.create_connection((host, int(port)), timeout=5) as raw, context.wrap_socket(raw) as tls:
        pem = ssl.DER_cert_to_PEM_cert(tls.getpeercert(binary_form=True))
    out = subprocess.run(["openssl", "x509", "-noout", "-startdate", "-enddate"], input=pem, capture_output=True, text=True, timeout=10).stdout
    when = {k: ssl.cert_time_to_seconds(v) for k, v in re.findall(r"(notBefore|notAfter)=(.+)", out)}
    t = now if now is not None else time.time()
    return when["notBefore"] <= t <= when["notAfter"]


TUNNEL_PATH, TUNNEL_PROTOCOL = "/_paperboat/carrier-tunnel", "paperboat-carrier-tunnel-v1"  # shared/carriertunnel Path, Subprotocol
_LABEL = r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?"
TUNNEL_URL = re.compile(rf"wss://({_LABEL}(?:\.{_LABEL})+)(?::443)?{TUNNEL_PATH}\?to=(edge|relay)")


def parse_tunnel_url(raw):
    """(host, target) of a carrier tunnel URL, as strict as the client's carriertunnel.ParseURL: wss, a lowercase DNS name (never an
    address), port empty or 443, the exact path, a query of exactly to=edge|relay; anything else raises ValueError."""
    m = TUNNEL_URL.fullmatch(raw) if isinstance(raw, str) and len(raw) <= 512 else None
    if not m or len(m[1]) > 253 or not re.search(r"[a-z]", m[1].rsplit(".", 1)[1]):
        raise ValueError("tunnel URL is not exactly wss://<host>/_paperboat/carrier-tunnel?to=<edge|relay>")
    return m[1], m[2]


def tunnel_answer(host, target, origin=False, context=None, address=None):
    """The HTTP status of one tunnel upgrade at host:443, TLS verified under the public roots with SNI = host, the way clients dial it.
    A 101 must echo the tunnel subprotocol and the accept key, else ValueError. The socket closes at once: nothing goes through."""
    context = context or ssl.create_default_context()
    context.set_alpn_protocols(["http/1.1"])
    key = base64.b64encode(os.urandom(16)).decode()
    request = (f"GET {TUNNEL_PATH}?to={target} HTTP/1.1\r\nHost: {host}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
               f"Sec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Protocol: {TUNNEL_PROTOCOL}\r\n"
               + (f"Origin: https://{host}\r\n" if origin else "") + "User-Agent: paperboat-status-probe/1\r\n\r\n")
    head = b""
    with socket.create_connection(address or (host, 443), timeout=5) as raw, context.wrap_socket(raw, server_hostname=host) as tls:
        tls.settimeout(CHECK_TIMEOUT)
        tls.sendall(request.encode())
        while b"\r\n\r\n" not in head and len(head) < 16384 and (chunk := tls.recv(4096)):
            head += chunk
    lines = head.split(b"\r\n\r\n", 1)[0].decode(errors="replace").split("\r\n")
    words = lines[0].split()
    status = int(words[1]) if len(words) > 1 and words[1].isdigit() else 0
    fields = {k.strip().lower(): v.strip() for k, _, v in (line.partition(":") for line in lines[1:])}
    accept = base64.b64encode(hashlib.sha1((key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").encode()).digest()).decode()
    if status == 101 and (fields.get("sec-websocket-protocol") != TUNNEL_PROTOCOL or fields.get("sec-websocket-accept") != accept):
        raise ValueError("the tunnel upgrade did not answer with the tunnel subprotocol")
    return status


def one(check):
    """One check -> (ok, ms, error)."""
    kind, start = check["kind"], time.monotonic()
    if check.get("fail"):  # decided before the network: this check cannot be judged
        return False, 0, check["fail"][:150]
    try:
        if kind == "tcp":
            socket.create_connection((check["host"], int(check["port"])), timeout=5).close()
            return True, round((time.monotonic() - start) * 1000), ""
        if kind == "carrier_tunnel":  # the TLS-inspection fallback on the edge's 443: it upgrades a client and refuses any browser (Origin)
            host, target = parse_tunnel_url(check["url"])
            up, browser = tunnel_answer(host, target), tunnel_answer(host, target, origin=True)
            if up != 101 or browser != 403:
                return False, round((time.monotonic() - start) * 1000), f"tunnel answered {up}, with an Origin {browser}"
            unknown = tunnel_answer(host, "unknown")
            if unknown != 404:
                return False, round((time.monotonic() - start) * 1000), f"unknown tunnel target answered {unknown}"
            if check.get("also_relay"):
                relay_up = tunnel_answer(host, "relay")
                if relay_up != 101:
                    return False, round((time.monotonic() - start) * 1000), f"relay tunnel answered {relay_up}"
            return True, round((time.monotonic() - start) * 1000), ""
        code, seconds, body = curl(check["url"], check.get("resolve"), check.get("pin"), kind == "relay")
        ms = round(seconds * 1000)
        if kind == "relay":  # a relay's TLS port answers an unauthenticated GET with 401; 503 means full or draining
            hostport = check["url"].split("://", 1)[1].split("/", 1)[0]
            host, _, port = hostport.rpartition(":")
            if not cert_valid_now(host, port):
                return False, ms, "relay certificate is expired or not yet valid"
            ok = code == 401 and "relay authorization required" in body
            return ok, ms, "" if ok else f"relay answered {code}"
        if kind == "tuf":
            stamp = re.sub(r"(\.\d{6})\d+", r"\1", json.loads(body)["signed"]["expires"].replace("Z", "+00:00"))  # older Pythons read at most 6 fraction digits
            expires = datetime.fromisoformat(stamp)
            expires = expires if expires.tzinfo else expires.replace(tzinfo=timezone.utc)
            ok = code == 200 and expires > datetime.now(timezone.utc)
            return ok, ms, "" if ok else "release metadata expired or not served"
        # 2xx is a pass; a 3xx only for a check that says a redirect is the healthy answer (curl does not follow it)
        good = code == check["status"] if check.get("status") else 200 <= code < (400 if check.get("redirect") else 300)
        ok = good and check.get("expect", "") in body
        if not ok:
            return False, ms, f"status {code}" if not good else "unexpected content"
        if check.get("carrier_tunnel"):
            t_ok, t_ms, t_err = one({"kind": "carrier_tunnel", **check["carrier_tunnel"]})
            return t_ok, ms + t_ms, t_err
        return True, ms, ""
    except (RuntimeError, OSError, ValueError, KeyError, TypeError, subprocess.TimeoutExpired) as error:
        return False, round((time.monotonic() - start) * 1000), str(error)[:150]


NODE_HOST = re.compile(r"^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$")  # a DNS name or IPv4 address, never a URL, path or credentials


def well_formed_node(n):
    """An inventory entry safe to build a check from: one bad entry is dropped, it never breaks this host's other checks."""
    return (isinstance(n, dict) and n.get("role") in ("edge", "relay") and isinstance(n.get("id"), str) and 0 < len(n["id"]) <= 128
            and isinstance(n.get("host"), str) and bool(NODE_HOST.match(n["host"]))
            and isinstance(n.get("tcp_port"), int) and not isinstance(n["tcp_port"], bool) and 0 < n["tcp_port"] < 65536)


def fetch_nodes(cfg, now=None):
    """The managed nodes the Worker lists. The last good list is kept in a file on this host (nodes_cache, default next to the key file)
    and used when the Worker does not answer, so the nodes stay probed whatever is down: the page's own path never depends on the
    server, and a node list that cannot be fetched is not a reason to stop checking the nodes already known. [] only when there has
    never been a list. Signed like a report: HMAC over '<vantage>\\n<ms timestamp>\\nnodes'."""
    if "nodes" in cfg:  # the caller read them (tools/release/direct_checks.py)
        return cfg["nodes"]
    if not cfg.get("nodes_url"):
        return []
    cache = cfg.get("nodes_cache") or cfg["key_file"] + ".nodes.json"
    ts = int((now if now is not None else time.time()) * 1000)
    try:
        key = open(cfg["key_file"]).read().strip()
        sig = hmac.new(key.encode(), f"{cfg['vantage']}\n{ts}\nnodes".encode(), hashlib.sha256).hexdigest()
        request = urllib.request.Request(cfg["nodes_url"], headers={"x-status-vantage": cfg["vantage"], "x-status-ts": str(ts), "x-status-signature": sig, "user-agent": "paperboat-status-probe/1"})
        with urllib.request.urlopen(request, timeout=10) as res:
            nodes = json.load(res)["nodes"]
        if not isinstance(nodes, list):  # only a list, even an empty one, replaces the cached list
            raise ValueError("the node list is not a list")
        good = [n for n in nodes if well_formed_node(n)][:500]
        write_cache(cache, good)
        return good
    except (OSError, ValueError, KeyError, TypeError) as error:
        print(f"status node list unavailable, using the last good list: {error}", file=sys.stderr)
        try:
            with open(cache) as saved:
                return [n for n in json.load(saved) if well_formed_node(n)][:500]
        except (OSError, ValueError, TypeError):
            return []


def write_cache(path, nodes):
    """Atomic: a reader sees the old list or the new one, never half of one. A cache that cannot be written never fails the checks."""
    tmp = f"{path}.{os.getpid()}.tmp"
    try:
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, 0o600)  # never follows a link planted at the temp name
        with os.fdopen(fd, "w") as out:
            json.dump(nodes, out)
        os.replace(tmp, path)
    except OSError as error:
        print(f"status node list cache not written: {error}", file=sys.stderr)
        try:
            os.unlink(tmp)
        except OSError:
            pass


def _is_ip(host):
    try:
        ipaddress.ip_address(host)
        return True
    except ValueError:
        return False


def tunnel_host_for(node_host, runtime_base_domain):
    """shared/carriertunnel.Host(first label of node_host, runtime_base_domain), or None if node_host is an IP or machine-*."""
    domain = (runtime_base_domain or "").strip(".").lower()
    if not domain or _is_ip(node_host):
        return None
    label = node_host.split(".", 1)[0].lower()
    if not label or label.startswith("machine-"):
        return None
    host = f"{label}.{domain}"
    try:
        parse_tunnel_url(f"wss://{host}{TUNNEL_PATH}?to=edge")
    except ValueError:
        return None
    return host


def node_checks(nodes, cfg):
    """One check per managed node role, with the unit ids the Worker derives for this vantage (status/lib/nodes.ts nodeUnitId: `<vantage>:relay:<id>`, an admin-only unit): a relay's TLS port must
    answer like a relay, an edge must serve the configured public tunnel when asked at that edge's address (and its 443 carrier tunnel
    when runtime_base_domain is configured)."""
    out = []
    relay_ids = {n["id"] for n in nodes if n.get("role") == "relay"}
    vantage = cfg.get("vantage", "device")
    domain = cfg.get("runtime_base_domain")
    for n in nodes:
        if n["role"] == "relay":
            out.append({"unit": f"{vantage}:relay:{n['id']}", "kind": "relay", "url": f"https://{n['host']}:{n['tcp_port']}/", **({"pin": n["pin"]} if n.get("pin") else {})})
        elif n["role"] == "edge":
            tunnel_host = tunnel_host_for(n["host"], domain)
            tunnel = {"url": f"wss://{tunnel_host}{TUNNEL_PATH}?to=edge", "also_relay": n["id"] in relay_ids} if tunnel_host else None
            if cfg.get("edge_check_url"):
                check = {"unit": f"{vantage}:edge:{n['id']}", "kind": "http", "url": cfg["edge_check_url"], "connect_host": n["host"], "expect": cfg.get("edge_expect", ""), "status": cfg.get("edge_status")}
                if tunnel:
                    check["carrier_tunnel"] = tunnel
                out.append(check)
            elif tunnel:
                out.append({"unit": f"{vantage}:edge:{n['id']}", "kind": "carrier_tunnel", **tunnel})
    return out


def run_check(check):
    if check.get("connect_host"):  # ask this node's address for the URL, whatever DNS says for the URL's own name
        host = check["url"].split("://", 1)[1].split("/", 1)[0].split(":")[0]
        try:
            ip = socket.getaddrinfo(check["connect_host"], 443, socket.AF_INET)[0][4][0]
        except OSError as error:
            return False, 0, f"dns for {check['connect_host']}: {error}"
        check = {**check, "resolve": f"{host}:443:{ip}"}
    if check.get("resolve_all"):  # every address in DNS must answer: one dead edge must not hide behind a healthy one
        host = check["url"].split("://", 1)[1].split("/", 1)[0].split(":")[0]
        try:
            ips = sorted({i[4][0] for i in socket.getaddrinfo(host, 443, socket.AF_INET)})
        except OSError as error:
            return False, 0, f"dns for {host}: {error}"
        runs = [one({**check, "resolve": f"{host}:443:{ip}"}) for ip in ips] or [(False, 0, f"no address for {host}")]
        bad = next((r for r in runs if not r[0]), None)
        return bad or (True, max(r[1] for r in runs), "")
    return one(check)


def run_checks(checks):
    with ThreadPoolExecutor(max_workers=8) as pool:
        done = list(pool.map(run_check, checks))
    return [{"unit": c["unit"], "ok": ok, "ms": ms, "error": err} for c, (ok, ms, err) in zip(checks, done)]


def internet_ok(net_urls):
    def reach(url):
        try:
            return 200 <= curl(url)[0] < 400
        except Exception:  # any failure, however odd its shape, means "not reachable"
            return False
    with ThreadPoolExecutor(max_workers=4) as pool:  # two answers, so one captive-portal or one dead URL cannot decide it
        return len(net_urls) >= 2 and sum(pool.map(reach, net_urls)) >= 2


def step_results(steps, mapping):
    """probe.sh steps (JSON lines already parsed) -> results for the units they stand for. The admin view says whether
    a path works: a temporary tunnel whose first visit failed but a retry served ("recovered") passes here, and fails only the
    canary. When the runner itself failed or timed out ("probe"/"account" step) the steps it did not
    run are left out, not failed: with one probe device no second vantage point can tell a broken runner from a broken
    service, so those units go delayed in the admin view and the canary alert names the runner."""
    out = []
    for s in steps:
        if s["step"] in mapping:
            ok = s["ok"] or s.get("recovered") is True
            out.append({"unit": mapping[s["step"]], "ok": ok, "ms": int(s.get("seconds", 0)) * 1000,
                        "error": "" if ok else s.get("error", "")[:150]})
    return out


def body_and_signature(cfg, results, net_ok, now=None):
    ts = int((now if now is not None else time.time()) * 1000)
    body = json.dumps({"vantage": cfg["vantage"], "ts": ts, "net_ok": net_ok, "build": "probe-1",
                       "results": results if net_ok else []}, separators=(",", ":"))
    key = open(cfg["key_file"]).read().strip()
    return body, hmac.new(key.encode(), f"{cfg['vantage']}\n{ts}\n{body}".encode(), hashlib.sha256).hexdigest()


def post(cfg, results, net_ok):
    try:
        body, sig = body_and_signature(cfg, results, net_ok)
    except (OSError, KeyError) as error:
        print(f"status key file unreadable: {error}", file=sys.stderr)
        return False
    request = urllib.request.Request(cfg["url"], data=body.encode(), method="POST",
                                     headers={"content-type": "application/json", "x-status-signature": sig,
                                              "user-agent": "paperboat-status-probe/1"})  # Cloudflare refuses the default Python agent (error 1010)
    for attempt in range(2):
        try:
            with urllib.request.urlopen(request, timeout=10) as res:
                return res.status == 200
        except OSError:
            time.sleep(1 + attempt)
    return False


def post_alerts(cfg, lines):
    """POST alert lines {id, kind, step, text, at} (at most 20, 8192 bytes) to cfg["alert_url"], signed like a probe post with a
    fresh ts. Returns (accepted ids, rejected ids): both are done with and leave the spool; raises OSError when nothing was
    accepted (down, 401, 413, 429), so the caller keeps the lines and sends the same ones again with the same ids."""
    ts = int(time.time() * 1000)
    body = json.dumps({"vantage": cfg["vantage"], "ts": ts, "lines": lines}, separators=(",", ":"))
    key = open(cfg["key_file"]).read().strip()
    sig = hmac.new(key.encode(), f"{cfg['vantage']}\n{ts}\n{body}".encode(), hashlib.sha256).hexdigest()
    request = urllib.request.Request(cfg["alert_url"], data=body.encode(), method="POST",
                                     headers={"content-type": "application/json", "x-status-signature": sig,
                                              "user-agent": "paperboat-status-probe/1"})
    with urllib.request.urlopen(request, timeout=10) as res:
        answer = json.loads(res.read())
    if not isinstance(answer, dict):
        raise OSError("unreadable alerts answer")
    return [i for i in answer.get("accepted", []) if isinstance(i, str)], [i for i in answer.get("rejected", []) if isinstance(i, str)]


ALERT_AFTER = 2  # consecutive failed runs before a unit counts as down: one dropped probe is not an outage
ALERT_COOLDOWN = 600  # seconds between two alert lines of one unit, so a flapping node cannot use up the Worker's 120 lines an hour
ALERT_MAX_LINES = 5  # lines of one kind per run; more become one summary line


def alert_text(kind, vantage, units, errors):
    if len(units) == 1:
        text = f"probe {vantage}: {units[0]} is down: {errors[0]}" if kind == "red" else f"probe {vantage}: {units[0]} is back up"
    else:
        text = f"probe {vantage}: {len(units)} units {'are down' if kind == 'red' else 'are back up'}: {', '.join(units)}"
    return " ".join(text.split())[:300]


def unit_alerts(cfg, checked, now=None):
    """Alert lines for the units of `checked` that changed state since the last run, and the state to keep once the Worker took them.
    State (a file next to the key, like the node cache): {unit: {fails, first, red, sent}}. A unit goes red after ALERT_AFTER failed
    runs in a row and recovers on its first good one; each change is one line whose id names this vantage, the unit and the failure
    streak's first run, so a retry sends the same id and the Worker keeps one line. Returns (lines, ids per line, state, unit state
    after its line is accepted)."""
    now = time.time() if now is None else now
    path = cfg.get("alert_state") or cfg["key_file"] + ".alerts.json"
    try:
        with open(path) as saved:
            state = json.load(saved)
        state = state if isinstance(state, dict) else {}
    except (OSError, ValueError):
        state = {}
    new, pending = {}, {"red": [], "recovered": []}
    for r in checked:
        old = state.get(r["unit"])
        old = old if isinstance(old, dict) else {}
        kept = {"fails": 0, "first": 0, "red": bool(old.get("red")), "sent": old.get("sent", 0)}
        if r["ok"]:
            if kept["red"]:
                kept["first"] = old.get("first", now)
                if now - kept["sent"] >= ALERT_COOLDOWN:
                    pending["recovered"].append((r["unit"], "", kept["first"]))
        else:
            kept["fails"] = int(old.get("fails", 0)) + 1
            kept["first"] = old.get("first") or now
            if not kept["red"] and kept["fails"] >= ALERT_AFTER and now - kept["sent"] >= ALERT_COOLDOWN:
                pending["red"].append((r["unit"], r["error"], kept["first"]))
        if kept["fails"] or kept["red"] or kept["sent"]:
            new[r["unit"]] = kept
    lines, after = [], []
    at = datetime.fromtimestamp(now, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    for kind, items in pending.items():
        groups = [items] if len(items) > ALERT_MAX_LINES else [[i] for i in items]
        for group in groups:
            units = [u for u, _, _ in group]
            ident = hashlib.sha256("|".join([cfg["vantage"], kind] + [f"{u}@{first}" for u, _, first in group]).encode()).hexdigest()[:16]
            lines.append({"id": ident, "kind": kind, "step": re.sub(r"[^\w.:>-]", "_", units[0])[:64] if len(units) == 1 else "units",
                          "text": alert_text(kind, cfg["vantage"], units, [e for _, e, _ in group]), "at": at})
            after.append((ident, units, kind))
    return lines, after, new, path


def alert_on_changes(cfg, checked, now=None):
    """Send a red line when a unit this host checks goes down and a recovered line when it is back (state changes only), through the
    same Worker alert log as the canary's, so the one relay and watcher carry them. A refused post keeps the state, so the next run
    sends the same ids again. Never fails the probe run."""
    if not cfg.get("alert_url"):
        return
    try:
        lines, after, new, path = unit_alerts(cfg, checked, now)
        if lines:
            try:
                accepted, rejected = post_alerts(cfg, lines[:20])
            except Exception as error:  # down, refused, rate limited: the same lines go out again next run
                print(f"status alert post failed: {error}", file=sys.stderr)
                accepted, rejected = [], []
            done = set(accepted) | set(rejected)
            stamp = time.time() if now is None else now
            for ident, units, kind in after:
                if ident in done:
                    for unit in units:
                        new[unit]["sent"], new[unit]["red"] = stamp, kind == "red"
                        if kind == "recovered":
                            new[unit]["first"], new[unit]["fails"] = 0, 0
        new = {u: s for u, s in new.items() if s["fails"] or s["red"] or now_recent(s, now)}
        write_cache(path, new)
    except Exception as error:
        print(f"status alerts failed: {error}", file=sys.stderr)


def now_recent(unit_state, now=None):
    """A unit whose last line is within the cooldown stays in the state, so the cooldown survives its recovery."""
    return (time.time() if now is None else now) - unit_state.get("sent", 0) < ALERT_COOLDOWN


def report(cfg, extra_results=()):
    """Run this host's checks and post them; returns what was posted (None when the host's internet is down)."""
    try:
        net_ok = internet_ok(cfg["net_urls"])
        checks = cfg.get("checks", []) + (node_checks(fetch_nodes(cfg), cfg) if net_ok else [])
        try:
            pins, why = load_relay_pins(cfg), ""
        except ValueError as error:  # the relay checks fail with the reason; every other check still runs
            pins, why = {}, str(error)
        checked = run_checks(with_identities(checks, pins, why)) if net_ok else []
        results = checked + list(extra_results) if net_ok else []
        if net_ok and any(not r["ok"] for r in results):  # a drop during the run must not read as an outage
            net_ok = internet_ok(cfg["net_urls"])
    except Exception as error:  # a bug in this host's own checking: say so with a heartbeat that vouches for nothing
        print(f"status probe failed: {error}", file=sys.stderr)
        net_ok, results = False, []
    if not post(cfg, results if net_ok else [], net_ok):  # a rotated key or a down Worker must not pass silently
        print(f"status report not accepted by {cfg['url']}", file=sys.stderr)
    if net_ok:  # a host with no internet vouches for nothing, so it alerts on nothing either
        alert_on_changes(cfg, checked)
    return results if net_ok else None


def check_only(cfg, api_host="", target_host=""):
    """This host's checks for a release step (tools/release/release.py), never posted: failed results, or one that says the host's
    internet is down. With api_host, only the checks of that host run, sent to target_host (the release canary)."""
    if not internet_ok(cfg["net_urls"]):
        return [{"unit": "internet", "ok": False, "ms": 0, "error": "this vantage's own internet check failed"}]
    if api_host:
        checks = [{**c, "url": c["url"].replace(f"://{api_host}", f"://{target_host}", 1)} for c in cfg.get("checks", [])
                  if c.get("url", "").split("://", 1)[-1].split("/", 1)[0].split(":")[0] == api_host]
        if not checks:
            return [{"unit": "config", "ok": False, "ms": 0, "error": f"no check of {api_host} in this vantage's config"}]
    else:
        checks = cfg.get("checks", []) + node_checks(fetch_nodes(cfg), cfg)
    try:
        pins, why = load_relay_pins(cfg), ""
    except ValueError as error:
        pins, why = {}, str(error)
    return [r for r in run_checks(with_identities(checks, pins, why)) if not r["ok"]]


def edge_addresses(cfg):
    """Every IPv4 address of every edge node the Worker lists, sorted: CANARY_EDGES for the access and browser canaries, so each edge is
    fetched by its own address. A name that does not resolve is left out (its `<vantage>:edge:<id>` check already fails with the DNS error)."""
    out = set()
    for n in fetch_nodes(cfg):
        if n["role"] == "edge":
            try:
                out.update(i[4][0] for i in socket.getaddrinfo(n["host"], 443, socket.AF_INET))
            except OSError as error:
                print(f"edge {n['id']}: no address for {n['host']}: {error}", file=sys.stderr)
    return sorted(out)


def load_config(path=None):
    path = path or os.environ.get("STATUS_PROBE_CONFIG")  # tools/release/status.example.json
    return json.load(open(path)) if path else None


if __name__ == "__main__":
    config = load_config()
    if not config:
        sys.exit("STATUS_PROBE_CONFIG is not set")
    if sys.argv[1:2] == ["--edges"]:  # prints the edge addresses, space separated; exit 1 when there are none
        found = edge_addresses(config)
        print(" ".join(found))
        sys.exit(0 if found else 1)
    if sys.argv[1:2] == ["--check"]:  # --check [<api host> <canary host>]: exit 1 when any check fails, nothing is posted
        failed = check_only(config, *sys.argv[2:4])
        print(json.dumps(failed))
        sys.exit(1 if failed else 0)
    print(json.dumps(report(config)))
