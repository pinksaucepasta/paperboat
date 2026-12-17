"""One pb per computer (F23-01), on a machine the operator account installed and paired: the operator and an elevated
call (root; on Windows the operator's elevated session) use it, and a second OS account without administrator rights is
refused with the account to ask, getting no pb, sign-in, enrollment or machine record of its own.

Two cases differ, as pb's own gate does (cli/cmd/pb/operator_gate*.go): `install` and `uninstall` are not gated, they
need an administrator themselves (an install of the version already there may instead say it is already installed, and
creates no file of theirs, unit, enrollment or machine record); and a
Windows standard user cannot read the install record, so is told "another account" without its name.

G-39 runs it on Linux, G-05 on macOS, G-06 on Windows. The second account is the harness's own and is removed again."""
import json
import re
import secrets
import shlex
import subprocess

from e2e.core import config, verdict as V

PB = '/usr/local/bin/pb'
WINDOWS_PB = r'C:\Program Files\Paperboat\bin\pb.exe'
ANSWER_BOUND = 60  # a refusal answers at once; a command still waiting here is a hang
REFUSAL = re.compile(r'(?i)set up for|managed by|used by')  # beside the operator's name: who to ask
# adminclient.OtherAccountMessage("") on Windows (cli/internal/adminclient/adminclient.go): the service did not answer
NAMELESS = 'used by another account. An administrator can change that with pb set --user from an elevated terminal.'
ADMINISTRATOR = re.compile(r'(?i)administrator|sudo')  # what `install` and `uninstall` say instead
ALREADY = 'already installed'  # all a successful `install` of the second account may say
# the system pb and its services, none of which any command of the second account may touch
SYSTEM = {
    'linux': 'for f in /usr/local/bin/pb /usr/lib/paperboat/pb /etc/systemd/system/paperboat*; do '
             '[ -e "$f" ] && sudo -n stat -c "%n %i %s %Y" "$f"; done; true',
    'macos': 'for f in /usr/local/bin/pb "/Library/Application Support/Paperboat/bin/pb" /Library/LaunchDaemons/*paperboat*; do '
             '[ -e "$f" ] && sudo -n stat -f "%N %i %z %m" "$f"; done; true',
    'windows': f"Get-Item -LiteralPath '{WINDOWS_PB}' | ForEach-Object {{ \"$($_.FullName) $($_.Length) $($_.LastWriteTimeUtc.Ticks)\" }}; "
               "Get-CimInstance Win32_Service -Filter \"Name like 'Paperboat%'\" | ForEach-Object "
               '{ "service $($_.Name) $($_.StartMode) $($_.PathName)" }',
}
CRASH = re.compile(r'(?m)^(panic:|fatal error:|goroutine \d+ \[)')
# kill -9 after the bound, exit 124: macOS has no `timeout`, and a Go program ignores the SIGALRM of a bare alarm
BOUNDED = ("perl -e 'my $s = shift; my $p = fork; if (!$p) { exec @ARGV; exit 127 } "
           "$SIG{ALRM} = sub { kill 9, $p; waitpid $p, 0; exit 124 }; alarm $s; waitpid $p, 0; "
           "exit($? & 127 ? 128 + ($? & 127) : $? >> 8)'")


def refused_commands(name):
    """What a second account may try: reading, signing in, setting up, the service, installing and removing."""
    return (('status',), ('login', '--no-browser'), ('setup', '--name', name), ('service', 'stop'), ('install',),
            ('uninstall', '--yes'))


def refusal_problem(args, code, output, operator, windows=False):
    """Why this answer to the second account's `pb args` is not a clear refusal, or ''."""
    if CRASH.search(output):
        return 'crashed'
    if code == 124:
        return f'no answer within {ANSWER_BOUND} s'
    if code == 0:
        if args[0] != 'install':
            return 'was not refused'
        return '' if ALREADY in output.casefold() else 'succeeded without saying that pb is already installed'
    if args[0] in ('install', 'uninstall'):
        return '' if ADMINISTRATOR.search(output) else 'does not say that it needs an administrator'
    if windows and NAMELESS in output:
        return ''
    if operator.casefold() not in output.casefold() or not REFUSAL.search(output):
        return f'does not say that the computer is set up for {operator}'
    return ''


# ---- Linux and macOS
class UnixUser:
    def __init__(self, t, device):
        self.t, self.device = t, device
        self.mac = device.os == 'macos'
        self.name = f'pbe2eb{secrets.token_hex(3)}'
        self.home = f'/Users/{self.name}' if self.mac else f'/home/{self.name}'

    def create(self):
        self.t.cleanup(self.remove, f'remove the throwaway user {self.name}')
        if self.mac:  # no password and no admin group: nothing signs in as them, the harness runs commands as them
            record = f'/Users/{self.name}'
            keys = (('UserShell', '/bin/zsh'), ('UniqueID', '"$uid"'), ('PrimaryGroupID', '20'),
                    ('NFSHomeDirectory', self.home))
            script = ("set -e; uid=$(($(dscl . -list /Users UniqueID | awk '{print $2}' | sort -n | tail -1) + 1)); "
                      f'sudo -n dscl . -create {record}; '
                      + ''.join(f'sudo -n dscl . -create {record} {key} {value}; ' for key, value in keys)
                      + f'sudo -n mkdir -p {self.home}; sudo -n chown {self.name}:staff {self.home}')
        else:
            script = f'sudo -n useradd -m -s /bin/bash {self.name}'
        self.device.sh(script, timeout=120).ok()
        if self.device.sh(f'cd / && sudo -n -u {self.name} sudo -n true', timeout=60).code == 0:
            raise V.SetupError(f'{self.name} may sudo on this host: it is not an account without administrator rights')

    def pb(self, *args):
        words = ' '.join(shlex.quote(str(word)) for word in args)
        return self.device.sh(f'cd / && sudo -n -u {self.name} env -i HOME={self.home} PATH=/usr/local/bin:/usr/bin:/bin '
                              f'{BOUNDED} {ANSWER_BOUND} {PB} {words} </dev/null 2>&1', timeout=ANSWER_BOUND + 60)

    def files(self):
        return set(self.device.sh(f'sudo -n find {self.home} ! -type d', timeout=60).ok().stdout.splitlines())

    def own_pb(self):
        """A pb, sign-in or enrollment of their own; the empty folders a command may make are none of these."""
        return self.device.sh(f"sudo -n find {self.home} \\( -name pb -o -path '*/credentials/*' -o "
                              "-name machine-registration.json -o -path '*/runtime/identity*' \\) ! -type d",
                              timeout=60).ok().stdout.splitlines()

    def remove(self):
        gone = (f'sudo -n dscl . -delete /Users/{self.name}; sudo -n rm -rf {self.home}; '
                f'! dscl . -read /Users/{self.name} >/dev/null 2>&1' if self.mac else
                f'sudo -n userdel -r {self.name} >/dev/null 2>&1; ! id -u {self.name} >/dev/null 2>&1')
        done = self.device.sh(f'sudo -n pkill -9 -u {self.name}; sleep 1; {gone} && ! sudo -n test -e {self.home}',
                              timeout=180)
        if done.code:
            raise AssertionError(f'LEFT BEHIND: the throwaway user {self.name} was not removed: {done.output[-600:]}')


def unix_second_user(t, device, commands):
    """-> ([(args, exit, output)], what the account now has of its own, the files its `pb install` made)."""
    other = UnixUser(t, device)
    other.create()
    answers, made = [], []
    for args in commands:
        before = other.files() if args[0] == 'install' else None
        done = other.pb(*args)
        if before is not None:
            made = sorted(other.files() - before)
        answers.append((args, done.code, done.stdout))
    return answers, other.own_pb(), made


# ---- Windows: a standard user gets no logon over ssh, so their commands run in a scheduled task with their password,
# as tools/device-smoke/nonadmin_install.py does it (its batch-logon grant is used from there)
def lsa_rights():
    source = (config.DEVICE_SMOKE / 'nonadmin_install.py').read_text(encoding='utf-8')
    start, last = "$lsaRights=@'", 'Add-Type -TypeDefinition $lsaRights -Language CSharp'
    if source.count(start) != 1 or source.count(last) != 1:
        raise V.SetupError('nonadmin_install.py no longer holds the batch-logon grant this check uses')
    return source[source.index(start):source.index(last) + len(last)]


# runs as the standard user: each command bounded, then what the account has of its own
WINDOWS_AS_THEM = r'''
$d = Split-Path -Parent $MyInvocation.MyCommand.Path
$results = @(); $made = @()
$paperboat = { @(Get-ChildItem -Recurse -Force -File -ErrorAction SilentlyContinue (Join-Path $env:LOCALAPPDATA 'Paperboat'), (Join-Path $env:APPDATA 'Paperboat'), (Join-Path $env:USERPROFILE '.config\paperboat'), (Join-Path $env:USERPROFILE '.local') | ForEach-Object { $_.FullName }) }
foreach ($line in @(Get-Content -LiteralPath (Join-Path $d 'commands.txt') -Encoding UTF8)) {
  $psi = [Diagnostics.ProcessStartInfo]::new()
  $psi.FileName = 'PBEXE'; $psi.Arguments = $line; $psi.UseShellExecute = $false
  $psi.RedirectStandardInput = $true; $psi.RedirectStandardOutput = $true; $psi.RedirectStandardError = $true
  $psi.StandardOutputEncoding = [Text.UTF8Encoding]::new($false); $psi.StandardErrorEncoding = [Text.UTF8Encoding]::new($false)
  if ($line -eq 'install') { $before = & $paperboat }
  # a pb Windows would not start leaves no process: say why instead of an empty answer
  try { $p = [Diagnostics.Process]::Start($psi) } catch { $results += @{ code = $null; output = "could not start pb: $($_.Exception.Message)" }; continue }
  $p.StandardInput.Close()
  $out = $p.StandardOutput.ReadToEndAsync(); $err = $p.StandardError.ReadToEndAsync()
  if ($p.WaitForExit(BOUNDMS)) { $code = $p.ExitCode } else { $p.Kill(); $code = 124 }
  $text = ''; if ($out.Wait(5000)) { $text += $out.Result }; if ($err.Wait(5000)) { $text += $err.Result }
  $results += @{ code = $code; output = $text }
  if ($line -eq 'install') { $made = @(& $paperboat | Where-Object { $before -notcontains $_ }) }
}
$left = @(Get-ChildItem -Recurse -Force -File -ErrorAction SilentlyContinue (Join-Path $env:LOCALAPPDATA 'Paperboat'), (Join-Path $env:USERPROFILE '.config\paperboat') |
  Where-Object { $_.Name -eq 'pb.exe' -or $_.Name -eq 'machine-registration.json' -or $_.FullName -match '\\credentials\\|\\runtime\\identity' } |
  ForEach-Object { $_.FullName })
[IO.File]::WriteAllText((Join-Path $d 'report.tmp'), (ConvertTo-Json -Compress -Depth 4 -InputObject @{ results = $results; left = $left; made = $made }))
Move-Item -LiteralPath (Join-Path $d 'report.tmp') -Destination (Join-Path $d 'report.json')
'''.replace('PBEXE', WINDOWS_PB).replace('BOUNDMS', str(ANSWER_BOUND * 1000))

# runs elevated: makes the standard user and the task, prints the user's report, removes both
WINDOWS_AS_STANDARD_USER = r'''
$ErrorActionPreference = 'Stop'
$req = $input_text | ConvertFrom-Json
$u = $req.user
LSARIGHTS
$account = New-LocalUser -Name $u -Password (ConvertTo-SecureString $req.password -AsPlainText -Force) -PasswordNeverExpires
Add-LocalGroupMember -SID 'S-1-5-32-545' -Member $u
$sidBytes = New-Object byte[] $account.SID.BinaryLength; $account.SID.GetBinaryForm($sidBytes, 0)
[LsaRights]::Grant($sidBytes, 'SeBatchLogonRight')
$d = Join-Path $env:PUBLIC ('pb-other-' + $u); $task = 'pb-other-' + $u
try {
  [void](New-Item -ItemType Directory -Path $d)
  & icacls.exe $d /grant "${u}:(OI)(CI)M" | Out-Null
  [IO.File]::WriteAllLines((Join-Path $d 'commands.txt'), [string[]]$req.lines)
  [IO.File]::WriteAllText((Join-Path $d 'run.ps1'), $req.runner)
  $run = '-NoProfile -NonInteractive -ExecutionPolicy Bypass -File "' + (Join-Path $d 'run.ps1') + '"'
  [void](Register-ScheduledTask -TaskName $task -Action (New-ScheduledTaskAction -Execute 'powershell.exe' -Argument $run) -User $u -Password $req.password -RunLevel Limited)
  Start-ScheduledTask -TaskName $task
  $report = Join-Path $d 'report.json'
  for ($i = 0; $i -lt $req.wait -and -not (Test-Path -LiteralPath $report); $i++) { Start-Sleep 1 }
  if (-not (Test-Path -LiteralPath $report)) { throw "the standard user's task wrote no report: $((Get-ScheduledTaskInfo -TaskName $task).LastTaskResult)" }
  [IO.File]::ReadAllText($report)
} finally {
  $ErrorActionPreference = 'SilentlyContinue'
  Stop-ScheduledTask -TaskName $task
  Unregister-ScheduledTask -TaskName $task -Confirm:$false
  Get-Process -IncludeUserName | Where-Object { $_.UserName -like "*\$u" } | Stop-Process -Force
  try { [LsaRights]::Revoke($sidBytes, 'SeBatchLogonRight') } catch {}
  $sid = $account.SID.Value
  for ($i = 0; $i -lt 5; $i++) { Get-CimInstance Win32_UserProfile -Filter "SID='$sid'" | Remove-CimInstance; if (-not (Get-CimInstance Win32_UserProfile -Filter "SID='$sid'")) { break }; Start-Sleep 3 }
  Remove-LocalUser -Name $u
  Remove-Item -LiteralPath $d -Recurse -Force
}
'''
WINDOWS_REMOVED = ("Remove-LocalUser -Name 'NAME' -ErrorAction SilentlyContinue; "
                   "if (Get-LocalUser -Name 'NAME' -ErrorAction SilentlyContinue) { exit 1 }")


def windows_second_user(t, device, commands):
    name = f'pbe2eb{secrets.token_hex(3)}'
    t.cleanup(lambda: device.sh(WINDOWS_REMOVED.replace('NAME', name), timeout=90).ok(),
              f'remove the throwaway user {name}')
    request = {'user': name, 'password': t.secret(f'Aa1-{secrets.token_urlsafe(18)}'), 'runner': WINDOWS_AS_THEM,
               'lines': [subprocess.list2cmdline(args) for args in commands],
               'wait': len(commands) * ANSWER_BOUND + 90}
    done = device.sh(WINDOWS_AS_STANDARD_USER.replace('LSARIGHTS', lsa_rights()), input=json.dumps(request),
                     timeout=request['wait'] + 180)
    lines = [line for line in done.stdout.splitlines() if line.strip()]
    try:
        report = json.loads(lines[-1])
        results = report['results']
        if done.code or len(results) != len(commands):
            raise ValueError
    except (IndexError, KeyError, ValueError):
        raise V.SetupError(f'the commands of the standard user did not run (exit {done.code}): '
                           f'{t.redact(done.output)[-900:]}') from None
    return ([(args, item['code'], item['output']) for args, item in zip(commands, results)], report.get('left') or [],
            report.get('made') or [])


# ---- the check
def one_pb_per_computer(t, account, machine):
    """Everything is tried; every problem is reported together."""
    windows = machine.os == 'windows'
    operator = machine.sh('$env:USERNAME' if windows else 'id -un', timeout=60).ok().stdout.strip()
    machines = sorted(str(item.get('id')) for item in account.machines())
    host = machine.host_state()['pid']
    system = sorted(machine.sh(SYSTEM[machine.os], timeout=90).ok().stdout.splitlines())
    commands = refused_commands(t.unique('other'))
    answers, left, made = (windows_second_user if windows else unix_second_user)(t, machine, commands)
    problems = []
    for args, code, output in answers:
        why = refusal_problem(args, code, output, operator, windows)
        if why:
            said = re.sub(r'https://\S+', '<url>', t.redact(output))[-300:]
            problems.append(f'the second user\'s pb {" ".join(args[:2])} {why} (exit {code}: {said!r})')
    if left:
        problems.append(f'the second user now has a pb, sign-in or enrollment of their own: {left[:6]}')
    if made:
        problems.append(f'the second user\'s pb install made files: {made[:6]}')
    changed = sorted(set(system) ^ set(machine.sh(SYSTEM[machine.os], timeout=90).ok().stdout.splitlines()))
    if changed:
        problems.append(f'the system pb or its services changed: {changed[:6]}')
    uses = [('the operator (elevated)' if windows else 'the operator', machine.pb('status', timeout=90))]
    if not windows:
        uses.append(('root', machine.sh(f'sudo -n {PB} status', timeout=90)))
    for who, done in uses:
        if done.code:
            problems.append(f'pb status by {who} exit {done.code}: {done.output[-300:]!r}')
    now_listed = sorted(str(item.get('id')) for item in account.machines())
    if now_listed != machines:
        problems.append(f'the account\'s machines changed: {len(machines)} before, {len(now_listed)} after '
                        f'({sorted(set(now_listed) ^ set(machines))})')
    now = machine.host_state()['pid']
    if now != host:
        problems.append(f'the operator\'s host child changed from pid {host} to {now}')
    t.check(not problems, '; '.join(problems))
