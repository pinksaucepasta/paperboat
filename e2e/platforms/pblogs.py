"""What a machine's pb logs are, per platform: the reads fixtures/removal_logs.py makes before anything removes pb.

A "stream" is a callable(seconds) -> (text, why it failed or ''). Every read is read only and bounded on the machine
itself. One that leaves something out says so in a line starting `CUT SHORT` (or `== <file> (CUT SHORT: ...)`); one that
could not read something says so in a line starting `NOT COLLECTED:`.

Where the lines are: a service's own output is in its unit journal (Linux), its log file (macOS, Windows, a Linux
without systemd) or the container's daemon log. Renewals are not there: pb's log handler
(cli/cmd/pb/process_diagnostics.go) writes nothing to stderr. They are events in <state>/diagnostics/events-*.ndjson
(Linux ~/.local/state/paperboat, macOS ~/Library/Application Support/Paperboat/state, Windows
%LOCALAPPDATA%\\Paperboat\\state). Where a build records an attempt in the shape d90985008d allows through
(cli/cmd/pb/reconnect_metadata.go), the record (source_file renewal.go, source_function in enrollment) has the fields
reason, after_backoff and first_in_process, a local failure's reason, error_class and caller_canceled. Whether a build
writes any such record is the product's: no reading here or selftest shows it, so no record is no proof that no renewal
ran. A failed renewal
request is also a fault record with operation identity_renewal, its cause and, when known, http_status and errno
(cli/internal/errorreport/signals.go). A pending retry is renewal-backoff.json."""
import re
import shlex

from e2e.platforms.base import LIMIT

READ_END = 'PBE2E-READ-EXIT'
FILES_LIMIT = LIMIT - 100_000  # what the files of one stream may hold together; the headers fit in the rest
RENEWAL = r'identity_renewal|[Rr]enewal|enrollment\.'  # the last: every record whose source_function is in enrollment
RENEWAL_LINES = 500
RENEWAL_HEADER = ('Every line that names a renewal or the enrollment code, from the log files and diagnostic events. An attempt '
                  'the build records is an event from renewal.go (fields reason, after_backoff, first_in_process; a local '
                  'failure error_class, caller_canceled); a failed request has operation identity_renewal with its cause '
                  'and, when known, http_status. No line here is no proof that no renewal ran. The unit journals and docker '
                  'logs are saved beside this file.')

HOMES = '"$HOME" /root /home/* /var/root /Users/*'  # every account's, and sudo's HOME whichever it is
# the directories pb keeps logs and diagnostics under, in every account's home and in the system's own places
HOME_DIRECTORIES = ('.local/state/paperboat', '.local/state/paperboat-container', '.local/share/paperboat',
                    '.config/paperboat', 'Library/Application Support/Paperboat', 'Library/Logs/Paperboat')
SYSTEM_DIRECTORIES = ('/var/lib/paperboat', '/etc/paperboat', '/var/log/paperboat', '/run/paperboat',
                      '/run/paperboat-machineguard', '/var/lib/paperboat-machineguard',
                      '/Library/Application Support/Paperboat', '/Library/Logs/Paperboat')
# log files that lie outside those: launchd's, and a service started without systemd
LOOSE_LOGS = ('/var/log/*paperboat*.log', '/etc/systemd/system/paperboat*.log',
              '/run/paperboat-machineguard/start-failure.txt')
HOME_LOOSE_LOGS = ('.config/systemd/user/paperboat*.log',)

# the named failure records live in diagnostics/ (read by the diagnostics stream) or beside the guard's socket
# (start-failure.txt: /run/paperboat-machineguard on Linux, .../machineguard-control on macOS): named here too,
# so one outside diagnostics/ is never missed by the logs stream. paperboatd.log is a *.log already.
LOG_NAMES = (r"\( -name '*.log' -o -name '*.err' -o -name 'start-failure.txt'"
             r" -o -name 'last-unexpected-failure.txt' -o -name 'last-daemon-failure.txt'"
             r" -o -name 'last-diagnostics-failure.txt' -o -name 'last-setup-failure.json' \) ! -path '*/diagnostics/*'")
DIAGNOSTIC_NAMES = r"-path '*/diagnostics/*' ! -name '*.zip' ! -name '*.lock'"
ALL_NAMES = rf"\( -path '*/diagnostics/*' -name '*.ndjson' -o -name '*.log' -o -name '*.err' \)"


def posix_wrap(script):
    """The script with its exit code as the last line, and no more than the limit sent back."""
    return f'{{ ( {script}\n); printf "\\n{READ_END} %s\\n" "$?"; }} 2>&1 | tail -c {LIMIT + 200}'


def posix_result(result):
    """-> (text, why the read failed or '') of what posix_wrap() printed."""
    end = re.search(rf'\n{READ_END} (\d+)\n?\Z', result.stdout)
    if not end:
        return result.stdout + result.stderr[-1500:], f'the read did not finish (exit {result.code})'
    text = result.stdout[:end.start()]
    if text.endswith('\n\n'):
        text = text[:-1]
    code = int(end.group(1))
    return text, f'the read exited {code}' if code else ''


def posix_stream(run, script):
    """`run(script, seconds) -> Result`."""
    return lambda seconds: posix_result(run(posix_wrap(script), seconds))


def _find(names, loose=True):
    """Shell that sets $list to the matching files of those directories, newest first, each once."""
    homes = ' '.join(f'"$home/{directory}"' for directory in HOME_DIRECTORIES)
    system = ' '.join(f'"{directory}"' for directory in SYSTEM_DIRECTORIES)
    loose_files = ' '.join(LOOSE_LOGS) if loose else ''
    home_loose = ' '.join(f'"$home"/{name}' for name in HOME_LOOSE_LOGS) if loose else "''"
    return f'''
set --
for home in {HOMES}; do
  for d in {homes}; do
    [ -d "$d" ] || continue
    case " $seen " in *"|$d|"*) continue;; esac
    seen="$seen |$d| "; set -- "$@" "$d"
  done
  for f in {home_loose}; do [ -f "$f" ] && set -- "$@" "$f"; done
done
for d in {system}; do [ -d "$d" ] && set -- "$@" "$d"; done
for f in {loose_files}; do [ -f "$f" ] && set -- "$@" "$f"; done
list=
if [ "$#" -gt 0 ]; then
  list=$(find "$@" -type f {names} -exec ls -t {{}} +) || echo "NOT COLLECTED: not every directory could be searched"
  list=$(printf '%s\\n' "$list" | awk '!twice[$0]++')
fi
'''


def _show():
    """show: $1 the most files; $2 the most bytes of each; stdin: file names, newest first."""
    return f'''
show() {{
  left={FILES_LIMIT}; shown=0; total=0
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    total=$((total+1))
    {{ [ "$shown" -ge "$1" ] || [ "$left" -le 0 ]; }} && continue
    shown=$((shown+1))
    size=$(wc -c < "$f") || {{ echo "NOT COLLECTED: $f could not be read"; continue; }}
    size=$((size)); most=$2
    [ "$left" -lt "$most" ] && most=$left
    if [ "$size" -gt "$most" ]; then
      echo "== $f (CUT SHORT: the last $most of $size bytes)"
      tail -c "$most" "$f" | sed 1d
      left=$((left-most))
    else
      echo "== $f ($size bytes)"
      cat "$f" || echo "NOT COLLECTED: $f could not be read"
      left=$((left-size))
    fi
    echo
  done
  if [ "$total" -eq 0 ]; then echo "no such file on this machine"
  elif [ "$shown" -lt "$total" ]; then echo "CUT SHORT: only $shown of $total files are here (newest first)"; fi
}}
'''


# the newest file of every directory before any second one, so a cap on files never drops a state directory's latest:
# the user's daemon writes far more than the host child does
_NEWEST_OF_EACH_FIRST = r"""awk '{ d = $0; sub(/\/[^\/]*$/, "", d); if (had[d]++) rest = rest $0 "\n"; else print } END { printf "%s", rest }'"""


def log_files_script(names=LOG_NAMES, most=20, each=400_000, loose=True):
    return (f'seen=\n{_find(names, loose)}{_show()}printf \'%s\\n\' "$list" | {_NEWEST_OF_EACH_FIRST} '
            f'| show {most} {each}\n')


def one_file_script(path):
    quoted = shlex.quote(path)
    return f"""{_show()}if [ -e {quoted} ]; then printf '%s\\n' {quoted} | show 1 {FILES_LIMIT}; else echo "no such file on this machine"; fi
"""


def diagnostics_script():
    return log_files_script(DIAGNOSTIC_NAMES, most=40, each=200_000, loose=False)


def renewal_lines_script(also=()):
    """`also`: log files of the platform's own that lie outside pb's directories."""
    extra = ''.join(f'\n[ -f {shlex.quote(path)} ] && list="$list\n{path}"' for path in also)
    return f'''seen=
{_find(ALL_NAMES)}{extra}
echo {shlex.quote(RENEWAL_HEADER)}
found=$(printf '%s\\n' "$list" | awk '{{ line[NR] = $0 }} END {{ for (i = NR; i > 0; i--) print line[i] }}' | while IFS= read -r f; do
  [ -n "$f" ] || continue
  grep -E {shlex.quote(RENEWAL)} "$f" /dev/null; [ "$?" -le 1 ] || echo "NOT COLLECTED: $f could not be searched"
done)
count=0; [ -n "$found" ] && count=$(printf '%s\\n' "$found" | wc -l); count=$((count))
searched=$(printf '%s\\n' "$list" | grep -c .)
if [ "$count" -eq 0 ]; then echo "no line names a renewal ($searched files searched)"; else
  [ "$count" -gt {RENEWAL_LINES} ] && echo "CUT SHORT: the last {RENEWAL_LINES} of $count lines"
  printf '%s\\n' "$found" | tail -n {RENEWAL_LINES} | cut -c 1-4000
fi
'''


# Of the backoff record only its two fields, which hold no secret; of the refusal record only that it is there (it names
# the credential it refused). ls -l gives the time it was written on Linux, macOS and BusyBox alike.
def renewal_state_script():
    names = r"\( -name renewal-backoff.json -o -name renewal-refused.json \)"
    return f'''seen=
{_find(names, loose=False)}
printf '%s\\n' "$list" | {{ any=
while IFS= read -r f; do
  [ -n "$f" ] || continue
  any=1
  case "$f" in
    */renewal-backoff.json)
      echo "== $f"; ls -l "$f"
      grep -oE '"(failures|retry_at)"[[:space:]]*:[[:space:]]*("[^"]*"|[0-9]+)' "$f" || echo "NOT COLLECTED: $f: neither field could be read";;
    *) echo "== $f is present (not read)"; ls -l "$f";;
  esac
done
[ -n "$any" ] || echo "no renewal-backoff.json or renewal-refused.json: no failed renewal is waiting or refused"; }}
'''


def posix_file_streams(run, also=()):
    """What every POSIX machine has. `run` runs a script as root; `also`: more files to search for renewal lines."""
    return {'logs': posix_stream(run, log_files_script()),
            'diagnostics': posix_stream(run, diagnostics_script()),
            'renewal-lines': posix_stream(run, renewal_lines_script(also)),
            'renewal-state': posix_stream(run, renewal_state_script())}


def as_root(script):
    return f'sudo -n sh -c {shlex.quote(script)}'


# ---- Windows: the Paperboat service writes to %ProgramData%\Paperboat (paperboatd and its children), each account's pb under its
# AppData; the ssh account is an administrator, which the service logs need
_WINDOWS_FILES = r'''
$limit = [long]@LIMIT@
function Read-End([string]$path, [long]$most) {
  $stream = [IO.File]::Open($path, [IO.FileMode]::Open, [IO.FileAccess]::Read, [IO.FileShare]'ReadWrite, Delete')
  try {
    $size = $stream.Length
    if ($size -gt $most) { [void]$stream.Seek(-$most, [IO.SeekOrigin]::End) }
    $reader = New-Object IO.StreamReader($stream)
    if ($size -gt $most) { [void]$reader.ReadLine() }
    New-Object PSObject -Property @{ Size = $size; Text = $reader.ReadToEnd() }
  } finally { $stream.Dispose() }
}
function Show-Files($matched, [int]$count, [long]$each) {
  $had = @{}; $first = @(); $rest = @()
  foreach ($file in @($matched | Sort-Object LastWriteTimeUtc -Descending)) {
    if ($had.ContainsKey($file.DirectoryName)) { $rest += $file } else { $had[$file.DirectoryName] = $true; $first += $file }
  }
  $matched = @($first) + @($rest)
  $left = $limit; $shown = 0
  foreach ($file in $matched) {
    if ($shown -ge $count -or $left -le 0) { break }
    $shown++
    try {
      $most = [long][Math]::Min([long]$each, [long]$left)
      $got = Read-End $file.FullName $most
      if ($got.Size -gt $most) { "== $($file.FullName) (CUT SHORT: the last $most of $($got.Size) bytes)" } else { "== $($file.FullName) ($($got.Size) bytes)" }
      $got.Text
      $left -= [long][Math]::Min([long]$got.Size, $most)
    } catch { "NOT COLLECTED: $($file.FullName) could not be read: $($_.Exception.Message)" }
  }
  if ($matched.Count -eq 0) { 'no such file on this machine' }
  elseif ($shown -lt $matched.Count) { "CUT SHORT: only $shown of $($matched.Count) files are here (newest first)" }
}
$roots = @("$env:ProgramData\Paperboat")
foreach ($account in @(Get-ChildItem -Directory -Force -ErrorAction SilentlyContinue "$env:SystemDrive\Users")) { $roots += "$($account.FullName)\AppData\Local\Paperboat" }
$roots += "$env:SystemRoot\System32\config\systemprofile\AppData\Local\Paperboat"
$files = @()
foreach ($root in $roots) {
  if (-not (Test-Path -LiteralPath $root)) { continue }
  $unread = @()
  $files += @(Get-ChildItem -Recurse -File -Force -LiteralPath $root -ErrorAction SilentlyContinue -ErrorVariable unread)
  foreach ($problem in $unread) { "NOT COLLECTED: $($problem.Exception.Message)" }
}
'''

_WINDOWS_LOGS = r'''Show-Files @($files | Where-Object { (@('last-unexpected-failure.txt', 'last-daemon-failure.txt', 'last-diagnostics-failure.txt', 'last-setup-failure.json', 'start-failure.txt') -contains $_.Name -or @('.log', '.err') -contains $_.Extension) -and $_.FullName -notmatch '[\\/]diagnostics[\\/]' }) 20 400000
'''

_WINDOWS_DIAGNOSTICS = r'''Show-Files @($files | Where-Object { $_.FullName -match '[\\/]diagnostics[\\/]' -and @('.zip', '.lock') -notcontains $_.Extension }) 40 200000
'''

_WINDOWS_RENEWAL_LINES = r'''
'@HEADER@'
$matched = @($files | Where-Object { @('.log', '.err', '.ndjson') -contains $_.Extension } | Sort-Object LastWriteTimeUtc)
$found = New-Object 'Collections.Generic.List[string]'
foreach ($file in $matched) {
  try {
    $got = Read-End $file.FullName 4000000
    if ($got.Size -gt 4000000) { "CUT SHORT: only the last 4000000 bytes of $($file.FullName) were searched" }
    foreach ($line in ($got.Text -split "`n")) {
      if ($line -cmatch '@PATTERN@') { $line = $line.TrimEnd(); if ($line.Length -gt 2000) { $line = $line.Substring(0, 2000) }; $found.Add("$($file.FullName):$line") }
    }
  } catch { "NOT COLLECTED: $($file.FullName) could not be searched: $($_.Exception.Message)" }
}
if ($found.Count -eq 0) { "no line names a renewal ($($matched.Count) files searched)" }
else {
  if ($found.Count -gt @MOST@) { "CUT SHORT: the last @MOST@ of $($found.Count) lines" }
  $found | Select-Object -Last @MOST@
}
'''

_WINDOWS_RENEWAL_STATE = r'''
$matched = @($files | Where-Object { @('renewal-backoff.json', 'renewal-refused.json') -contains $_.Name })
foreach ($file in $matched) {
  $written = $file.LastWriteTimeUtc.ToString('o')
  if ($file.Name -eq 'renewal-refused.json') { "== $($file.FullName) is present (not read), written $written"; continue }
  "== $($file.FullName), written $written"
  try {
    $fields = [regex]::Matches((Read-End $file.FullName 65536).Text, '"(failures|retry_at)"\s*:\s*("[^"]*"|\d+)')
    if ($fields.Count -eq 0) { "NOT COLLECTED: $($file.FullName): neither field could be read" } else { $fields | ForEach-Object { $_.Value } }
  } catch { "NOT COLLECTED: $($file.FullName) could not be read: $($_.Exception.Message)" }
}
if ($matched.Count -eq 0) { 'no renewal-backoff.json or renewal-refused.json: no failed renewal is waiting or refused' }
'''


def windows_scripts():
    """{stream: PowerShell}."""
    files = _WINDOWS_FILES.replace('@LIMIT@', str(FILES_LIMIT))
    lines = _WINDOWS_RENEWAL_LINES.replace('@HEADER@', RENEWAL_HEADER.replace("'", "''")) \
        .replace('@PATTERN@', RENEWAL).replace('@MOST@', str(RENEWAL_LINES))
    return {name: files + body for name, body in (
        ('logs', _WINDOWS_LOGS), ('diagnostics', _WINDOWS_DIAGNOSTICS),
        ('renewal-lines', lines), ('renewal-state', _WINDOWS_RENEWAL_STATE))}
