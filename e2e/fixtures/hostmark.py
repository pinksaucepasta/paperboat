"""Whether pb was ever installed on a Mac or Windows host, for a row that must start on a host where it never was.

A runner cannot be chosen by holding locks, and `ensure_clean` makes a used host look new, so two things say it:

- the marker: every cell that claims a Mac or Windows host writes it first (fixtures/devices.py), before anything is
  cleaned or installed, so no install path of any cell can miss it. It lives where neither `pb uninstall` nor
  ensure_clean removes anything and where no leftover check looks, and no name of it says "paperboat";
- what an install no cell made can leave: pb's folders and services, the Inbox, on Windows Microsoft's OpenSSH in
  Program Files and its PATH entry (kept by `pb uninstall`; the OpenSSH in System32 is Windows' own and says nothing),
  on a Mac launchd's own log naming a Paperboat service.

A read that fails or does not reach its end line says nothing about the host, so the host is refused.
"""
import shlex
import time

from e2e.core import verdict as V
from e2e.platforms.windows import ps_quote

MAC_MARKER = '/Users/Shared/pbe2e-host-used'
WINDOWS_MARKER = r'C:\ProgramData\pbe2e-host-used'
READ_TO_THE_END = 'PBE2E-HOSTMARK-READ'
WRITTEN = 'PBE2E-HOSTMARK-WRITTEN'
LAUNCHD_LOG = '/var/log/com.apple.xpc.launchd/launchd.log'
SERVICE = 'com.pinksaucepasta.paperboat'  # not "paperboat": the pool's own checkout is a folder of that name
REFUSING = 'refusing it for a row that needs a host no pb was ever installed on'

# `sudo -n test` says "no" both for a missing file and for a sudo that fails, so sudo is proven first
MAC_READ = r'''sudo -n true || exit 3
for p in MARKER "$HOME/Paperboat" "$HOME/.local/bin/pb" /usr/local/bin/pb /opt/homebrew/bin/pb \
  /Library/PrivilegedHelperTools/Paperboat \
  "$HOME/.config/paperboat" "$HOME/Library/Application Support/Paperboat" "$HOME/Library/Caches/paperboat" \
  "$HOME/Library/Logs/Paperboat" "/Library/Application Support/Paperboat" /Library/Logs/Paperboat /var/lib/paperboat; do
  if sudo -n sh -c '[ -e "$1" ] || [ -L "$1" ]' sh "$p"; then printf 'used\t%s\n' "$p"; fi
done
sudo -n test -r LAUNCHD_LOG || exit 4
sudo -n sh -c 'grep -q -F SERVICE LAUNCHD_LOG*'
case $? in
  0) printf 'used\t%s\n' 'launchd.log names a Paperboat service' ;;
  1) ;;
  *) exit 5 ;;
esac
echo END
'''.replace('MARKER', MAC_MARKER).replace('LAUNCHD_LOG', LAUNCHD_LOG).replace('SERVICE', SERVICE).replace(
    'echo END', f'echo {READ_TO_THE_END}')

# GetAttributes throws for anything but "not there"; Test-Path would answer "no" to a path it may not read
WINDOWS_READ = r'''$ErrorActionPreference = 'Stop'
function Found($path) {
  try { [void][IO.File]::GetAttributes($path); return $true }
  catch [IO.FileNotFoundException] { return $false }
  catch [IO.DirectoryNotFoundException] { return $false }
}
$paths = @('MARKER', (Join-Path $env:ProgramFiles 'OpenSSH'), (Join-Path $env:ProgramFiles 'Paperboat'),
  (Join-Path $env:ProgramData 'Paperboat'), (Join-Path $env:LOCALAPPDATA 'Paperboat'),
  (Join-Path $env:USERPROFILE 'Paperboat'))
foreach ($p in $paths) { if (Found $p) { "used`t$p" } }
foreach ($e in ([Environment]::GetEnvironmentVariable('Path', 'Machine') -split ';')) {
  if ($e.TrimEnd('\') -ieq (Join-Path $env:ProgramFiles 'OpenSSH') -or $e -like '*\Paperboat\*') { "used`tMachine PATH entry $e" }
}
Get-Service -Name 'Paperboat*' | ForEach-Object { "used`tservice $($_.Name)" }
'END'
'''.replace('MARKER', WINDOWS_MARKER).replace("'END'", f"'{READ_TO_THE_END}'")


def _ran(device, script, last_line, what):
    """The output lines of `script`, which counts only when it exits 0 and its last line is `last_line`."""
    done = device.sh(script, timeout=180)
    lines = [line.strip() for line in done.stdout.splitlines() if line.strip()]
    if done.code or not lines or lines[-1] != last_line:
        raise V.SetupError(f'{what} (exit {done.code}): {done.output.strip()[-300:]}')
    return lines[:-1]


def evidence(device):
    """What says that pb was installed on `device` before; [] for a host with no sign of it. SetupError when that
    cannot be read."""
    script = WINDOWS_READ if device.os == 'windows' else MAC_READ
    lines = _ran(device, script, READ_TO_THE_END, f'{REFUSING}: cannot read whether pb was ever installed here')
    try:
        found = device.leftovers()
    except V.SetupError as problem:
        raise V.SetupError(f'{REFUSING}: {problem}') from None
    return [line.split('\t', 1)[1] for line in lines if line.startswith('used\t')] + list(found)


def require_unused(device):
    found = evidence(device)
    if found:
        raise V.SetupError(f'{REFUSING}; it was used: {"; ".join(found)[:400]}')


def mark(device, who):
    """Writes the marker (one line per claim) and reads it back. A host that cannot be marked is not used."""
    line = f'{time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())} {" ".join(who.split())}'
    if device.os == 'windows':
        script = (f"$ErrorActionPreference = 'Stop'\n"
                  f"Add-Content -LiteralPath '{WINDOWS_MARKER}' -Value {ps_quote(line)} -Encoding ascii\n"
                  f"if ((Get-Item -LiteralPath '{WINDOWS_MARKER}').Length -le 0) {{ exit 1 }}\n"
                  f"'{WRITTEN}'\n")
    else:
        script = (f'printf "%s\\n" {shlex.quote(line)} | sudo -n tee -a {MAC_MARKER} >/dev/null && '
                  f'sudo -n chmod 644 {MAC_MARKER} && test -s {MAC_MARKER} && echo {WRITTEN}')
    _ran(device, script, WRITTEN, 'cannot mark the host as one pb is installed on')
