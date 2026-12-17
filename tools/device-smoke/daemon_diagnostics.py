"""Where Paperboat writes diagnostic events. The root daemon writes <StateRoot>/diagnostics (cli/internal/localdaemon
daemon_unix.go:96, daemon_windows.go:51); a pb command run by the user writes its own in the per-user state/diagnostics.
Checks that read only the per-user directory counted the daemon's events as 0 on a root-only install (golden 2026-12-17)."""
import os
import re
import subprocess
from pathlib import Path

DARWIN = os.uname().sysname == 'Darwin'
DAEMON = Path(('/Library/Application Support/Paperboat' if DARWIN else '/var/lib/paperboat') + '/user/runtime/daemon/diagnostics')
USER = Path.home() / ('Library/Application Support/Paperboat/state/diagnostics' if DARWIN else '.local/state/paperboat/diagnostics')


def device_daemon(device):
    """The Windows daemon's directory on `device` (winhost): %ProgramData%\\Paperboat\\root\\diagnostics."""
    return device.runtime_dir().parent.parent / 'root' / 'diagnostics'


def lines(pattern='.', device=None, directory=None):
    """The lines of the daemon's event files that match the regex `pattern`: on the Windows `device` when given, else
    here, read with sudo -n (the root daemon's directory). An unreadable directory raises: a count of 0 would pass a
    check vacuously."""
    if device:
        return device.matching_lines(device_daemon(device), '*.ndjson', pattern)
    directory = str(directory or DAEMON)
    read = subprocess.run(['sudo', '-n', 'sh', '-c', 'cat "$1"/*.ndjson', 'sh', directory], capture_output=True, text=True,
                          errors='replace', timeout=60)
    if read.returncode and not read.stdout:
        raise RuntimeError('could not read the daemon diagnostics in %s: %s' % (directory, read.stderr.strip()[-200:]))
    return [line for line in read.stdout.splitlines() if re.search(pattern, line)]


def user_lines(pattern='.'):
    """The matching lines of this user's own pb event files (none yet is no error)."""
    found = []
    for path in sorted(USER.glob('*.ndjson')):
        with open(path, errors='replace') as handle:
            found += [line.rstrip('\n') for line in handle if re.search(pattern, line)]
    return found


def scan(values):
    """A shell command (here, or through `pb exec` on a Unix target) that prints the files of the user's and the daemon's
    directories containing one of `values` (the daemon's read with sudo -n). It prints UNREADABLE when sudo -n cannot
    read them, so a scan never passes vacuously."""
    flags = ' '.join("-e '%s'" % v.replace("'", "'\\''") for v in values)
    return ('sudo -n true 2>/dev/null || echo UNREADABLE; '
            'for d in "$HOME/.local/state/paperboat/diagnostics" "$HOME/Library/Application Support/Paperboat/state/diagnostics" '
            '/var/lib/paperboat/user/runtime/daemon/diagnostics "/Library/Application Support/Paperboat/user/runtime/daemon/diagnostics"; do '
            'sudo -n test -d "$d" 2>/dev/null && sudo -n grep -rlF %s "$d"; done; true') % flags
