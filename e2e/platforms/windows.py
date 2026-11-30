"""Windows over ssh (OpenSSH, PowerShell, an administrator login such as a winpool runner). Every command is one PowerShell
script sent on stdin to `powershell -Command -`; data a script needs (file bytes, a token) travels base64-encoded inside
that script on stdin, never on argv."""
import base64
from pathlib import Path
import re
import subprocess
import time

from e2e.core.outcome import not_run, setup_fail
from e2e.platforms.base import Device, Result
from e2e.platforms.linux import MACHINE_ID, SshProc, last_object

EXE_GLOB = r'C:\Program Files\Paperboat\users\*\bin\pb.exe'
SERVER = r'''
$listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0); $listener.Start()
Set-Content -Encoding ascii -Path port.tmp -Value $listener.LocalEndpoint.Port; Move-Item -Force port.tmp port
$body = [IO.File]::ReadAllBytes((Join-Path (Get-Location) 'body'))
while ($true) {
  $client = $listener.AcceptTcpClient(); $stream = $client.GetStream(); $reader = [IO.StreamReader]::new($stream)
  while (($line = $reader.ReadLine()) -ne $null -and $line -ne '') { }
  $head = [Text.Encoding]::ASCII.GetBytes("HTTP/1.1 200 OK`r`nContent-Type: text/plain`r`nContent-Length: $($body.Length)`r`nConnection: close`r`n`r`n")
  $stream.Write($head, 0, $head.Length); $stream.Write($body, 0, $body.Length); $stream.Flush(); $client.Close()
}
'''


def ps_quote(text):
    return "'" + str(text).replace("'", "''") + "'"


class WindowsDevice(Device):
    os = 'windows'

    def __init__(self, entry, host, log=lambda device, result: None):
        self.id, self.entry, self.host = entry['id'], entry, host
        self.name = entry.get('name', '')
        self.machine_id = entry.get('machine_id', '')
        self.pb_path = entry.get('pb', '')
        self._log = lambda result: log(self.id, result)
        self._procs, self._servers, self._workdir = [], [], None

    # ---- transport
    def probe(self):
        return 'pb-probe-ok' in self.host.run('powershell -NoProfile -NonInteractive -Command -', timeout=30,
                                               input="'pb-probe-ok'\n").stdout

    def script(self, script, env=None, input=None):
        lines = [f'$env:{key} = {ps_quote(value)}' for key, value in (env or {}).items()]
        if input is not None:
            data = input.encode() if isinstance(input, str) else input
            lines.append(f"$input_bytes = [Convert]::FromBase64String('{base64.b64encode(data).decode()}')")
            lines.append('$input_text = [Text.Encoding]::UTF8.GetString($input_bytes)')
        lines += ['$ProgressPreference = "SilentlyContinue"', '$global:LASTEXITCODE = 0', script, 'exit $LASTEXITCODE']
        return '\n'.join(lines) + '\n'

    def sh(self, script, timeout=60, input=None, env=None):
        """PowerShell. `input` reaches the script as $input_text (and $input_bytes)."""
        result = self.host.run('powershell -NoProfile -NonInteractive -Command -', timeout=timeout,
                               input=self.script(script, env, input))
        result.command = script
        self._log(result)
        if result.code == 255 and not self.probe():
            raise AssertionError(f'device {self.id} stopped answering during: {script}\n{result.stderr[-2000:]}')
        return result

    def exe(self):
        if not self.pb_path:
            found = self.sh(f"(Get-ChildItem -ErrorAction SilentlyContinue {ps_quote(EXE_GLOB)} | Select-Object -First 1).FullName")
            self.pb_path = found.stdout.strip()
            if not self.pb_path:
                raise AssertionError(f'no pb.exe installed on {self.id}')
        return self.pb_path

    def spawn_pb(self, *args, pty=False):
        """pb's arguments go into a script file written over stdin (like every other call here); argv names only that
        file, so nothing of the command shows in the process list. The file is removed at cleanup."""
        command = f"& {ps_quote(self.exe())} " + ' '.join(ps_quote(a) for a in args) + '\nexit $LASTEXITCODE\n'
        path = self.path(self.workdir, f'spawn-{len(self._procs)}.ps1')
        self.write(path, command.encode())
        proc = SshProc(self.host.argv(f'powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "{path}"', tty=pty),
                       command, self._log)
        self._procs.append(proc)
        return proc

    # ---- test API
    def pb(self, *args, timeout=60, input=None, env=None):
        quoted = ' '.join(ps_quote(a) for a in args)
        feed = '$input_text | ' if input is not None else ''
        script = (f"$out = {feed}& {ps_quote(self.exe())} {quoted} 2>&1; $code = $LASTEXITCODE; "
                  "$out | ForEach-Object { \"$_\" }; exit $code")
        return self.sh(script, timeout=timeout, input=input, env=env)

    def echo(self, text):
        return ['cmd', '/c', 'echo', text]

    def exit_with(self, code):
        return ['cmd', '/c', 'exit', str(int(code))]

    @property
    def workdir(self):
        if self._workdir is None:
            self._workdir = self.sh("$d = Join-Path $env:TEMP ('pbe2e.' + [guid]::NewGuid().ToString('N').Substring(0, 8)); "
                                    "New-Item -ItemType Directory -Path $d | Out-Null; $d").ok().stdout.strip()
        return self._workdir

    def path(self, *parts):
        return '\\'.join(str(p).rstrip('\\') for p in parts)

    def write(self, path, data):
        self.sh(f'[IO.File]::WriteAllBytes({ps_quote(path)}, $input_bytes)', input=data).ok()

    def read(self, path):
        return base64.b64decode(self.sh(f'[Convert]::ToBase64String([IO.File]::ReadAllBytes({ps_quote(path)}))').ok().stdout.strip())

    def exists(self, path):
        return self.sh(f'if (Test-Path -LiteralPath {ps_quote(path)}) {{ exit 0 }} else {{ exit 1 }}').code == 0

    def sha256(self, path):
        return self.sh(f'(Get-FileHash -Algorithm SHA256 -LiteralPath {ps_quote(path)}).Hash.ToLower()').ok().stdout.strip()

    def serve_http(self, body):
        directory = self.path(self.workdir, 'http' + str(len(self._servers)))
        self.sh(f'New-Item -ItemType Directory -Force -Path {ps_quote(directory)} | Out-Null').ok()
        self.write(self.path(directory, 'body'), body.encode() if isinstance(body, str) else body)
        self.write(self.path(directory, 'server.ps1'), SERVER.encode())
        out = self.sh(f"$p = Start-Process powershell -WorkingDirectory {ps_quote(directory)} -WindowStyle Hidden -PassThru "
                      "-ArgumentList '-NoProfile','-ExecutionPolicy','Bypass','-File','server.ps1'; "
                      f"Set-Content -Encoding ascii -Path {ps_quote(self.path(directory, 'pid'))} -Value $p.Id; "
                      f"foreach ($i in 1..100) {{ if (Test-Path {ps_quote(self.path(directory, 'port'))}) {{ break }}; Start-Sleep -Milliseconds 200 }}; "
                      f"Get-Content {ps_quote(self.path(directory, 'port'))}")
        self._servers.append(directory)
        lines = out.stdout.strip().splitlines()
        if not lines or not lines[-1].strip().isdigit():
            setup_fail(f'the fixture web server did not start on {self.id}: {out.stdout[-500:]} {out.stderr[-500:]}')
        return int(lines[-1].strip())

    def second_user(self):
        not_run('second_os_user is not offered on windows in v1')

    # ---- lifecycle (fleet bring-up)
    def install(self, release):
        exe = Path(release.get('build') or '') / 'pb-windows-amd64.exe'
        if not release.get('build') or not exe.is_file():
            setup_fail(f'build file missing: {exe}')
        started = time.monotonic()
        copied = subprocess.run(['scp', '-q', *self.host.options, str(exe), self.host.alias + ':pb-new.exe'], capture_output=True,
                                text=True, timeout=1200, stdin=subprocess.DEVNULL, check=False)
        if copied.returncode:
            result = Result(copied.returncode, copied.stdout, copied.stderr, time.monotonic() - started, 'scp pb.exe')
            self._log(result)
            return result
        old = self.unpair()
        if old.code:
            return old
        done = self.sh('$o = & "$env:USERPROFILE\\pb-new.exe" install --json 2>&1 | Out-String -Width 4000; $rc = $LASTEXITCODE; '
                       'Remove-Item -Force "$env:USERPROFILE\\pb-new.exe"; $o; exit $rc', timeout=900)
        receipt = last_object(done.stdout)
        if done.code == 0 and receipt.get('ok') is not True:
            done.code = 1
        if done.code == 0:
            self.pb_path = (receipt.get('data') or {}).get('executable', '') or ''
            check = self.pb('version', '--json', timeout=60)
            if check.code or release['version'] not in check.stdout:
                return Result(1, check.stdout, f'installed pb is not {release["version"]}', check.seconds, check.command)
        return done

    def pair(self, name, token):
        """The token file pb accepts on Windows: owned by this account, only it and SYSTEM, full control, not inherited."""
        tok = '"$env:USERPROFILE\\.pb-tok"'
        wrote = self.sh(f'Set-Content -NoNewline -Encoding ascii -Path {tok} -Value $input_text; '
                        f'icacls {tok} /setowner "$env:USERNAME" | Out-Null; '
                        f'icacls {tok} /inheritance:r /grant:r "$($env:USERNAME):F" "SYSTEM:F" | Out-Null; '
                        f'icacls {tok} /remove Administrators | Out-Null', timeout=60, input=token)
        if wrote.code:
            return wrote
        done = self.sh(f"try {{ $o = & {ps_quote(self.exe())} pair --enrollment-token-file {tok} --name {ps_quote(name)} --json 2>&1 | Out-String -Width 4000; "
                       f"$rc = $LASTEXITCODE }} finally {{ Remove-Item -Force {tok} -ErrorAction SilentlyContinue }}; $o; exit $rc", timeout=600)
        ids = MACHINE_ID.findall(done.stdout + done.stderr)
        if done.code == 0 and ids:
            self.name, self.machine_id = name, ids[0]
        elif done.code == 0:
            done.code = 1
        return done

    def healthy(self):
        out = self.pb('status', timeout=120)
        ready = 'Daemon: ready' in out.stdout
        return ready, 'status: ' + ('ready' if ready else ' '.join(out.stdout.split())[:80])

    def unpair(self):
        return self.sh(f"$e = (Get-ChildItem -ErrorAction SilentlyContinue {ps_quote(EXE_GLOB)} | Select-Object -First 1).FullName; if (-not $e) {{ exit 0 }}; "
                       "$o = & $e uninstall --confirmation 'UNINSTALL PAPERBOAT' --hostname ([System.Net.Dns]::GetHostName()) --json | Out-String; $o; "
                       "if ($o -notmatch '\"ok\":\\s*true') { exit 1 }; foreach ($i in 1..60) { if (-not (Test-Path $e)) { exit 0 }; Start-Sleep 2 }; "
                       "'pb.exe still there 120 s after uninstall'; exit 1", timeout=300)

    def cleanup(self):
        for proc in self._procs:
            proc.kill()
        self._procs = []
        left = []
        for directory in self._servers:
            if self.sh(f"Stop-Process -Force -Id (Get-Content {ps_quote(self.path(directory, 'pid'))}) -ErrorAction SilentlyContinue; exit 0").code:
                left.append(f'fixture server in {directory}')
        self._servers = []
        if self._workdir:
            if self.sh(f'Remove-Item -Recurse -Force -LiteralPath {ps_quote(self._workdir)} -ErrorAction SilentlyContinue; '
                       f'if (Test-Path -LiteralPath {ps_quote(self._workdir)}) {{ exit 1 }}').code:
                left.append(self._workdir)
            self._workdir = None
        if left:
            raise AssertionError(f'LEFT BEHIND on {self.id}: {left}')
