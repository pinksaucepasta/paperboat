"""The signed-in CLI's account credential and server URL for smoke checks, on Linux and macOS.

The CLI's own token files live in the daemon's state directory (root-owned under /var/lib/paperboat or
/Library/Application Support/Paperboat), not in the user's home, and their layout is pb's to change. So a check asks pb
for what it needs: a one-day API token of the signed-in account, made on first use and revoked when the process ends
(a killed check leaves it to expire), and the server URL from `pb config show`. The token is held in memory and never printed.
"""
import atexit
import json
import os
import secrets
import subprocess
from pathlib import Path

DARWIN = os.uname().sysname == 'Darwin'
PB = os.environ.get('PAPERBOAT_SMOKE_PB') or '/usr/local/bin/pb'
_token = None


def state_base():
    """statedir.Base() (cli/internal/hostruntime/statedir): user mode's own state home, else the system base."""
    if os.environ.get('PAPERBOAT_USER_MODE') == '1' and os.getuid() != 0:
        xdg = os.environ.get('XDG_STATE_HOME', '')
        return Path(xdg) / 'paperboat' if os.path.isabs(xdg) else Path.home() / '.local/state/paperboat'
    return Path('/Library/Application Support/Paperboat') if DARWIN else Path('/var/lib/paperboat')


def _pb(*args):
    return subprocess.run([PB, *args], capture_output=True, text=True, timeout=60, stdin=subprocess.DEVNULL)


def access_token():
    global _token
    if _token is None:
        name = 'smoke-' + secrets.token_hex(4)
        made = _pb('api-token', 'create', name, '--workspace', 'personal', '--expires', '1d', '--json')
        if made.returncode:
            raise RuntimeError('pb api-token create failed; sign in with pb login first: ' + (made.stdout + made.stderr)[-200:])
        value = json.loads(made.stdout)
        _token = value.get('data', value)['secret']
        atexit.register(_pb, 'api-token', 'revoke', name, '--workspace', 'personal', '--yes')
    return _token


def server_url():
    shown = json.loads(_pb('config', 'show', '--json').stdout)
    return shown.get('data', shown)['server_url']
