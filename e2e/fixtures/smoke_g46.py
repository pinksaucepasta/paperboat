"""G-46 helpers: run the control-plane outage smoke files (tools/device-smoke) as they are and read their receipts.

The smoke scripts are run as subprocesses on the controller, against the cell's own host (docker containers on it, or
the Mac/Windows machine) and its own throwaway account. The enrollment tokens they need come from a one-shot loopback
server in the cell's process, so a token is minted the moment a container asks for it and never reaches a command line.
"""
import http.server
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import threading

from e2e.core import config, verdict as V

# what a person must never see when the control plane is down: a Go transport error, a panic, a stack
RAW_GO_ERROR = re.compile(r'dial tcp|i/o timeout|context deadline exceeded|goroutine \d+|panic:|runtime error|'
                          r'\*(?:url|net|http)\.\w*Error|net/http:|\bGet "https?://|\bPost "https?://|read tcp|'
                          r'lookup \S+ on \S+|: EOF\b|connection refused|no route to host', re.I)
# a message that tells the user what is wrong: the control plane or the network is unreachable
CLEAR_MESSAGE = re.compile(r'control plane|unavailable|unreachable|offline|cannot reach|could not reach|'
                           r'check (?:your )?network|no connection', re.I)


def raw_go_error(text):
    found = RAW_GO_ERROR.search(text or '')
    return found[0] if found else ''


def clear_failure(code, output):
    """(ok, why): the command failed, and said so in words, without a Go error."""
    if code == 0:
        return False, 'the command succeeded with the control plane unreachable'
    raw = raw_go_error(output)
    if raw:
        return False, f'a raw Go error reached the user ({raw!r}): {output[-300:]}'
    if not CLEAR_MESSAGE.search(output or ''):
        return False, f'no message names the control plane or the network: {output[-300:]}'
    return True, ''


# ---- enrollment tokens, minted on demand

class TokenServer:
    """127.0.0.1 only; hands out `mint()` once per allowed machine name. `with TokenServer(...) as server`, then
    server.command() is the TOKEN_CMD the smoke setup scripts run with the machine name as its last argument."""

    def __init__(self, mint, names):
        self.mint, self.left = mint, set(names)
        owner = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                name = self.path.lstrip('/')
                with owner.lock:
                    allowed = name in owner.left
                    owner.left.discard(name)
                try:
                    body = owner.mint().encode() if allowed else b''
                except Exception:  # the client sees only a refusal; the cell sees the empty token
                    allowed, body = False, b''
                self.send_response(200 if allowed else 404)
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *args):
                pass

        self.lock = threading.Lock()
        self.httpd = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Handler)

    def __enter__(self):
        threading.Thread(target=self.httpd.serve_forever, daemon=True).start()
        return self

    def __exit__(self, *exc):
        self.httpd.shutdown()
        self.httpd.server_close()

    def command(self):
        # canary-setup runs `sh -c "$TOKEN_CMD <machine name>"`: the inner sh takes the name as $0
        return f"sh -c 'curl -fsS --max-time 60 http://127.0.0.1:{self.httpd.server_address[1]}/$0'"


# ---- the smoke scripts and their receipts

def receipts(directory):
    """Every check a script wrote under `directory` as {check, status, detail}. A receipt is either {"checks": [...]}
    or one check ({"check", "status", ...}, as update_outage.py writes)."""
    found = []
    for path in sorted(Path(directory).glob('*.json')):
        try:
            document = json.loads(path.read_text())
        except ValueError:
            found.append({'check': path.name, 'status': 'FAIL', 'detail': 'the receipt is not JSON'})
            continue
        if isinstance(document.get('checks'), list):
            found += [{'check': str(c.get('check', '?')), 'status': str(c.get('status', '?')), 'detail': str(c.get('detail', ''))}
                      for c in document['checks'] if isinstance(c, dict)]
        elif 'status' in document:
            detail = {k: v for k, v in document.items() if k not in ('check', 'status')}
            found.append({'check': str(document.get('check', path.stem)), 'status': str(document['status']),
                          'detail': json.dumps(detail)[:300]})
    return found


def run(t, script, arguments, directory, environment=None, timeout=1800):
    """One smoke script, unchanged. Returns (exit code, receipts). Its output is in the transcript (redacted)."""
    directory = Path(directory)
    directory.mkdir(parents=True, exist_ok=True)
    env = dict(os.environ, SMOKE_RESULTS_DIR=str(directory), **(environment or {}))
    try:
        done = subprocess.run([sys.executable, '-I', str(config.DEVICE_SMOKE / script), *arguments], capture_output=True,
                              text=True, timeout=timeout, env=env, cwd=config.DEVICE_SMOKE, stdin=subprocess.DEVNULL,
                              check=False)
    except subprocess.TimeoutExpired as problem:
        raise V.CheckFailed(f'{script} {arguments[0]} did not finish within {timeout}s') from problem
    t.log(f'{script} {arguments[0]} exit={done.returncode}\n{(done.stdout + done.stderr)[-6000:]}')
    return done.returncode, receipts(directory), (done.stdout + done.stderr)[-800:]


def assert_checks(t, name, code, checks, tail):
    """One independent step per smoke check; a script that wrote nothing is one failed step with its own output."""
    if not checks:
        with t.step(f'{name}: the script produced a result', independent=True):
            raise V.CheckFailed(f'exit {code}, no checks written: {tail}')
        return
    for check in checks:
        with t.step(f'{name}: {check["check"]}', independent=True):
            t.check(check['status'] == 'PASS', f'{check["status"]}: {check["detail"]}')
    if code != 0 and all(c['status'] == 'PASS' for c in checks):
        with t.step(f'{name}: exit code', independent=True):
            raise V.CheckFailed(f'every check passed but the script exited {code}: {tail}')


def sandbox_ips(ips, broken):
    """The addresses to cut. Sabotage: an address nothing uses (TEST-NET-1), so nothing is cut."""
    return '192.0.2.1' if broken else ','.join(ips)


def cut_script(ips, port, seconds, lift_only=False):
    """Root script on a Linux host: drop TCP to the API addresses (its own timer lifts it after `seconds`); with
    lift_only, remove every such rule. Rules are matched by exact address, so nothing else is touched."""
    rules = ' '.join(ips)
    drop = f'for ip in {rules}; do iptables -D OUTPUT -p tcp -d $ip --dport {int(port)} -j DROP 2>/dev/null; done'
    lift = f'for ip in {rules}; do while iptables -D OUTPUT -p tcp -d $ip --dport {int(port)} -j DROP 2>/dev/null; do :; done; done'
    if lift_only:
        return lift
    return (f'for ip in {rules}; do iptables -C OUTPUT -p tcp -d $ip --dport {int(port)} -j DROP 2>/dev/null || '
            f'iptables -I OUTPUT -p tcp -d $ip --dport {int(port)} -j DROP || exit 1; done; '
            f'(nohup sh -c "sleep {int(seconds)}; {lift}" >/dev/null 2>&1 &); echo CUT')
