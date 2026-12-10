"""The signed-in CLI's access token and server URL, read in memory (never printed), on Linux and macOS.

Linux keeps the token in ~/.config/paperboat/credentials/secrets/profile-*-access.secret and the server in
config.json. macOS keeps both files too, under ~/Library/Application Support/paperboat (the daemon is a system
LaunchDaemon with no login keychain, so the CLI sign-in is in owner-only files there: cli/internal/config/auth.go
daemonReadsKeychain); it may have no config.json until a setting changes, so the server then comes from
`pb config show --json`. The one helper for every smoke script that needs the token.
"""
import glob
import json
import os
from pathlib import Path
import subprocess

HOME = Path.home()
DARWIN = os.uname().sysname == 'Darwin'
CONFIG = HOME / ('Library/Application Support/paperboat' if DARWIN else '.config/paperboat')
PB = HOME / '/usr/local/bin/pb'


def access_token():
    secrets = glob.glob(str(CONFIG / 'credentials/secrets/profile-*-access.secret'))
    if secrets:
        return Path(secrets[0]).read_text().strip()
    raise RuntimeError('no CLI access secret file under %s; sign in with pb login first' % (CONFIG / 'credentials/secrets'))


def server_url():
    config = CONFIG / 'config.json'
    if config.exists():
        return json.loads(config.read_text())['server_url']
    shown = json.loads(subprocess.run([str(PB), 'config', 'show', '--json'], capture_output=True, text=True, timeout=30).stdout)
    return shown.get('data', shown)['server_url']
