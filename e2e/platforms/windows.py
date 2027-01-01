"""A real Windows host over ssh (OpenSSH, an elevated administrator login).

Every command is one PowerShell script sent on stdin; data a script needs (file bytes, a token) travels base64-encoded
inside it, never on argv. pb itself is started with .NET's Process so its arguments, stdin, stdout and stderr arrive
byte for byte (PowerShell's own native pipes re-encode them).
"""
import base64
import json
from pathlib import Path
import re
import secrets
import subprocess
import time

from e2e.core import verdict as V
from e2e.platforms import pblogs
from e2e.platforms.base import LIMIT, MACHINE_ID, NAME, SESSIONS_END, Device, Result
from e2e.platforms.linux import manifest_version
from e2e.platforms.ssh import SshProc

EXE = r'C:\Program Files\Paperboat\bin\pb.exe'  # the machine's one pb
# `pb uninstall` returns while its elevated helper still removes things; the status file its receipt names says when
# the helper has finished. The helper's plan expires 5 minutes after it is made (cli/cmd/pb/uninstall_product_windows.go).
HELPER_LIMIT = 360  # the helper gives itself 5 minutes from its plan; a minute more for it to say how that ended
HELPER_PROCESS = 'paperboat-uninstall-helper'
STATUS_SCHEMA = 'paperboat.windows-uninstall-status/v1'
STATUS_BYTES = 65536
# what the receipt's path must look like before anything is read from it: a local status.json in a helper's directory
STATUS_PATH = r'^[a-z]:\\([^\\/:*?"<>|]+\\)*Paperboat Uninstall\\[0-9a-f]{32}\\status\.json$'
HELPER_SAID = re.compile(r'(?m)^pbe2e-uninstall-helper state=(\S*) running=(\S+) seconds=(\d+) status=(.*?)\r?$')
POWERSHELL = 'powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command -'
HTTP_SERVER = r'''
$listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0); $listener.Start()
Set-Content -Encoding ascii -Path port.tmp -Value $listener.LocalEndpoint.Port; Move-Item -Force port.tmp port
$body = [IO.File]::ReadAllBytes((Join-Path (Get-Location) 'body'))
while ($true) {
  $client = $listener.AcceptTcpClient()
  try {
    $client.ReceiveTimeout = 10000
    $stream = $client.GetStream(); $reader = [IO.StreamReader]::new($stream)
    while (($line = $reader.ReadLine()) -ne $null -and $line -ne '') { }
    $head = [Text.Encoding]::ASCII.GetBytes("HTTP/1.1 200 OK`r`nContent-Type: text/plain`r`nContent-Length: $($body.Length)`r`nConnection: close`r`n`r`n")
    $stream.Write($head, 0, $head.Length); $stream.Write($body, 0, $body.Length); $stream.Flush()
  } catch { } finally { $client.Close() }
}
'''


def ps_quote(text):
    return "'" + str(text).replace("'", "''") + "'"


def parse_certificates(text):
    """(thumbprint, subject) per line of `certificates_in`: a tab between them; anything else is not a certificate line."""
    certs = []
    for line in text.splitlines():
        parts = line.strip().split('\t')
        if len(parts) == 2 and re.fullmatch(r'[0-9A-Fa-f]{40}', parts[0].strip()):
            certs.append((parts[0].strip().upper(), parts[1].strip()))
    return certs


class WindowsDevice(Device):
    os = 'windows'

    def __init__(self, label, platform, host, log=lambda result: None):
        super().__init__(label, platform, log)
        self.host = host
        self.pb_path = ''

    # ---- transport
    @staticmethod
    def wrap(script, env=None, input=None):
        """One line for `powershell -Command -` (which would run a multi-line script line by line)."""
        lines = ['$ProgressPreference = "SilentlyContinue"', '[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)']
        lines += [f'$env:{key} = {ps_quote(value)}' for key, value in (env or {}).items()]
        if input is not None:
            data = input.encode() if isinstance(input, str) else input
            lines.append(f"$input_bytes = [Convert]::FromBase64String('{base64.b64encode(data).decode()}')")
            lines.append('$input_text = [Text.Encoding]::UTF8.GetString($input_bytes)')
        lines += ['$global:LASTEXITCODE = 0', script, 'exit $LASTEXITCODE']
        encoded = base64.b64encode('\n'.join(lines).encode()).decode()
        return f"& ([ScriptBlock]::Create([Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('{encoded}'))))\n"

    def probe(self):
        return 'pb-probe-ok' in self.host.run(POWERSHELL, timeout=60, input="'pb-probe-ok'\n").stdout

    def sh(self, script, timeout=60, input=None, env=None):
        """PowerShell. `input` reaches the script as $input_text (and $input_bytes)."""
        result = self.host.run(POWERSHELL, timeout=timeout, input=self.wrap(script, env, input))
        result.command = script
        self._log(result)
        if result.code == 255 and not self.probe():
            raise V.CheckFailed(f'{self.label} stopped answering during: {script[:500]}\n{result.stderr[-1500:]}')
        return result

    def exe(self):
        if not self.pb_path:
            found = self.sh(f'(Get-ChildItem -ErrorAction SilentlyContinue {ps_quote(EXE)} | Select-Object -First 1).FullName')
            self.pb_path = found.stdout.strip()
            if not self.pb_path:
                raise V.CheckFailed(f'no pb.exe installed on {self.label}')
        return self.pb_path

    def run_exe(self, exe, args, timeout=60, input=None, env=None, shown=None):
        arguments = subprocess.list2cmdline([str(arg) for arg in args])
        script = [
            '$psi = [Diagnostics.ProcessStartInfo]::new()',
            f'$psi.FileName = {ps_quote(exe)}',
            f'$psi.Arguments = {ps_quote(arguments)}',
            '$psi.UseShellExecute = $false',
            '$psi.RedirectStandardInput = $true; $psi.RedirectStandardOutput = $true; $psi.RedirectStandardError = $true',
            '$psi.StandardOutputEncoding = [Text.UTF8Encoding]::new($false); $psi.StandardErrorEncoding = [Text.UTF8Encoding]::new($false)',
            '$p = [Diagnostics.Process]::Start($psi)',
            '$out = $p.StandardOutput.ReadToEndAsync(); $err = $p.StandardError.ReadToEndAsync()',
            'if (Test-Path variable:input_bytes) { $p.StandardInput.BaseStream.Write($input_bytes, 0, $input_bytes.Length) }',
            '$p.StandardInput.Close()',
            '$p.WaitForExit()',
            # a background child holding the pipes must not hang the command
            'if ($out.Wait(15000)) { [Console]::Out.Write($out.Result) }',
            'if ($err.Wait(15000)) { [Console]::Error.Write($err.Result) }',
            'exit $p.ExitCode',
        ]
        result = self.host.run(POWERSHELL, timeout=timeout, input=self.wrap('\n'.join(script), env, input))
        result.command = shown or 'pb ' + arguments
        self._log(result)
        if result.code == 255 and not self.probe():
            raise V.CheckFailed(f'{self.label} stopped answering during: {result.command[:500]}')
        return result

    def pb(self, *args, timeout=60, input=None, env=None):
        return self.run_exe(self.exe(), args, timeout=timeout, input=input, env=env)

    def spawn_pb(self, *args, pty=False):
        """pb's arguments go into a script file written over stdin; argv names only that file."""
        command = f'& {ps_quote(self.exe())} ' + ' '.join(ps_quote(a) for a in args) + '\nexit $LASTEXITCODE\n'
        path = self.path(self.workdir, f'spawn-{secrets.token_hex(3)}.ps1')
        self.write(path, command.encode('utf-8-sig'))
        proc = SshProc(self.host.argv(f'powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "{path}"', tty=pty),
                       'pb ' + ' '.join(str(a) for a in args), self._log)
        self._procs.append(proc)
        return proc

    # ---- argv for pb exec
    def powershell(self, script):
        return ['powershell', '-NoProfile', '-NonInteractive', '-Command', script]

    def shell(self, script):
        return self.powershell(script)

    def echo(self, text):
        return ['cmd', '/c', 'echo', text]

    def exit_with(self, code):
        return ['cmd', '/c', 'exit', str(int(code))]

    # ---- files
    @property
    def workdir(self):
        if self._workdir is None:
            self._workdir = self.sh("$d = Join-Path $env:TEMP ('pbe2e.' + [guid]::NewGuid().ToString('N').Substring(0, 8)); "
                                    'New-Item -ItemType Directory -Path $d | Out-Null; (Get-Item $d).FullName').ok().stdout.strip()
        return self._workdir

    def path(self, *parts):
        return '\\'.join(str(p).rstrip('\\') for p in parts)

    def write(self, path, data):
        data = data.encode() if isinstance(data, str) else data
        self.sh(f'[IO.File]::WriteAllBytes({ps_quote(path)}, $input_bytes)', input=data, timeout=300).ok()

    def read(self, path):
        out = self.sh(f'[Convert]::ToBase64String([IO.File]::ReadAllBytes({ps_quote(path)}))', timeout=300).ok().stdout
        return base64.b64decode(out.strip())

    def exists(self, path):
        return self.sh(f'if (Test-Path -LiteralPath {ps_quote(path)}) {{ exit 0 }} else {{ exit 1 }}').code == 0

    def sha256(self, path):
        return self.sh(f'(Get-FileHash -Algorithm SHA256 -LiteralPath {ps_quote(path)}).Hash.ToLower()',
                       timeout=300).ok().stdout.strip()

    # ---- LocalMachine certificates (the guard's browser roots live in Root; its CRL in CA)
    def certificates_in(self, store='Root'):
        """[(thumbprint, subject)] in Cert:\\LocalMachine\\<store> (Root or CA only)."""
        if store not in ('Root', 'CA'):
            raise ValueError(f'certificate store {store!r} is not one this driver reads')
        out = self.sh("Get-ChildItem -LiteralPath 'Cert:\\LocalMachine\\" + store +
                      "' -ErrorAction Stop | ForEach-Object { \"$($_.Thumbprint)`t$($_.Subject)\" }",
                      timeout=180).ok().stdout
        return parse_certificates(out)

    def remove_local_certificate(self, store, thumbprint):
        """Remove one certificate from Cert:\\LocalMachine\\<store> by thumbprint; already gone is fine."""
        if store not in ('Root', 'CA') or not re.fullmatch(r'[0-9A-F]{40}', thumbprint or ''):
            raise ValueError(f'cannot remove {store!r} certificate {thumbprint!r} by thumbprint')
        self.sh(f"Remove-Item -LiteralPath 'Cert:\\LocalMachine\\{store}\\{thumbprint}' -Force "
                '-ErrorAction SilentlyContinue; exit 0', timeout=120)

    def make_root_certificate(self, subject):
        """A new self-signed certificate for `subject` (a DN such as 'CN=Example Root CA'), exported to a DER file
        in the workdir but in no store yet: (thumbprint, path). The caller imports it where it wants it."""
        path = self.path(self.workdir, f'root-{secrets.token_hex(3)}.cer')
        script = (f'$c = New-SelfSignedCertificate -Subject {ps_quote(subject)} -Type Custom '
                  '-KeyUsage CertSign, CRLSign -KeyExportPolicy Exportable -HashAlgorithm SHA256 -KeyLength 2048 '
                  f"-NotAfter ([DateTime]::UtcNow.AddYears(1)) -CertStoreLocation 'Cert:\\CurrentUser\\My'; "
                  f'[IO.File]::WriteAllBytes({ps_quote(path)}, $c.Export([Security.Cryptography.X509Certificates.X509ContentType]::Cert)); '
                  "$thumb = $c.Thumbprint; Remove-Item -LiteralPath ('Cert:\\CurrentUser\\My\\' + $thumb) -Force; $thumb")
        lines = [line.strip().upper() for line in self.sh(script, timeout=180).ok().stdout.splitlines() if line.strip()]
        thumb = lines[-1] if lines else ''
        if not re.fullmatch(r'[0-9A-F]{40}', thumb):
            raise V.SetupError(f'making a certificate for {subject!r} on {self.label} gave no thumbprint')
        return thumb, path

    def import_local_root(self, path):
        """Import the DER certificate at `path` into Cert:\\LocalMachine\\Root; returns its thumbprint."""
        lines = [line.strip().upper()
                 for line in self.sh(f"(Import-Certificate -FilePath {ps_quote(path)} -CertStoreLocation "
                                     "'Cert:\\LocalMachine\\Root').Thumbprint", timeout=180).ok().stdout.splitlines()
                 if line.strip()]
        thumb = lines[-1] if lines else ''
        if not re.fullmatch(r'[0-9A-F]{40}', thumb):
            raise V.SetupError(f'importing {path} into LocalMachine\\Root on {self.label} gave no thumbprint')
        return thumb

    def export_local_certificate(self, store, thumbprint):
        """The DER of Cert:\\LocalMachine\\<store>\\<thumbprint> written to a file in the workdir; returns its path."""
        if store not in ('Root', 'CA') or not re.fullmatch(r'[0-9A-F]{40}', thumbprint or ''):
            raise ValueError(f'cannot export {store!r} certificate {thumbprint!r} by thumbprint')
        path = self.path(self.workdir, f'cert-{secrets.token_hex(3)}.cer')
        self.sh(f'$c = Get-Item -LiteralPath {ps_quote(f"Cert:\\LocalMachine\\{store}\\{thumbprint}")} -ErrorAction Stop; '
                f'[IO.File]::WriteAllBytes({ps_quote(path)}, $c.Export([Security.Cryptography.X509Certificates.X509ContentType]::Cert))',
                timeout=180).ok()
        return path

    # ---- fixture web server
    def serve_http(self, body):
        directory = self.path(self.workdir, 'http-' + secrets.token_hex(3))
        self.sh(f'New-Item -ItemType Directory -Force -Path {ps_quote(directory)} | Out-Null').ok()
        self.write(self.path(directory, 'body'), body.encode() if isinstance(body, str) else body)
        self.write(self.path(directory, 'server.ps1'), HTTP_SERVER.encode())
        server = self.path(directory, 'server.ps1')
        # Win32_Process.Create detaches from the ssh session, whose job would otherwise end the server with it.
        line = f'powershell.exe -NoProfile -ExecutionPolicy Bypass -File "{server}"'
        out = self.sh(f'$r = Invoke-CimMethod -ClassName Win32_Process -MethodName Create -Arguments @{{ CommandLine = {ps_quote(line)}; CurrentDirectory = {ps_quote(directory)} }}; '
                      f'Set-Content -Encoding ascii -Path {ps_quote(self.path(directory, "pid"))} -Value $r.ProcessId; '
                      f'foreach ($i in 1..150) {{ if (Test-Path {ps_quote(self.path(directory, "port"))}) {{ break }}; Start-Sleep -Milliseconds 200 }}; '
                      f'Get-Content {ps_quote(self.path(directory, "port"))}', timeout=90)
        lines = out.stdout.strip().splitlines()
        if not lines or not lines[-1].strip().isdigit():
            raise V.SetupError(f'the fixture web server did not start on {self.label}: {out.output[-800:]}')
        port = int(lines[-1].strip())
        self._servers[port] = directory
        return port

    def stop_http(self, port):
        directory = self._servers.pop(port)
        self.sh(f'$id = [int](Get-Content {ps_quote(self.path(directory, "pid"))}); Stop-Process -Force -Id $id -ErrorAction SilentlyContinue; '
                'Start-Sleep -Milliseconds 500; if (Get-Process -Id $id -ErrorAction SilentlyContinue) { exit 1 }').ok()

    # ---- lifecycle
    def stage_build(self, manifest, destination=None):
        """The build under test as a file on the device, not installed."""
        source = Path(manifest).parent / 'pb-windows-amd64.exe'
        if not source.is_file():
            raise V.SetupError(f'build file missing: {source}')
        name = destination or f'pb-new-{secrets.token_hex(3)}.exe'
        copied = self.host.copy_to(source, name)
        if copied.code:
            raise V.SetupError(f'could not copy pb.exe to {self.label}: {copied.stderr[-500:]}')
        return self.sh(f'(Resolve-Path (Join-Path $env:USERPROFILE {ps_quote(name)})).Path').ok().stdout.strip()

    def install_build(self, manifest):
        staged = self.stage_build(manifest)
        done = self.run_exe(staged, ['install', '--json'], timeout=900, shown='pb-new.exe install --json')
        self.sh(f'Remove-Item -Force -ErrorAction SilentlyContinue {ps_quote(staged)}')
        if done.code == 0:
            data = done.json().get('data') or {}
            self.pb_path = data.get('executable', '')
            version = manifest_version(manifest)
            check = self.pb('version', '--json', timeout=120)
            if check.code or version not in check.stdout:
                return Result(1, check.stdout, f'installed pb is not {version}: {check.stderr}', check.seconds,
                              check.command)
            self.installed()
        return done

    def install_published(self, url, options='', environment=None):
        """`irm URL | iex`, the published one-liner. The script is held in a variable on the way, so its hash is
        printed before it runs and is known whether or not the install works."""
        self.pb_path = ''
        result = self.sh(f'$s = irm {ps_quote(url)}; '
                         "if ($s) { 'pbe2e-installer-sha256 ' + [BitConverter]::ToString([Security.Cryptography.SHA256]::Create()."
                         "ComputeHash([Text.Encoding]::UTF8.GetBytes([string]$s))).Replace('-', '').ToLower() }; "
                         '$s | iex', timeout=900, env=environment)
        found = re.search(r'(?m)^pbe2e-installer-sha256 ([0-9a-f]{64})\s*$', result.stdout)
        result.installer_sha256 = found[1] if found else ''
        if result.code == 0:
            self.installed()
        return result

    def pair(self, name, token, timeout=600, env=None, extra=()):
        """The token file pb accepts on Windows: owned by this account, only it and SYSTEM, full control, not inherited."""
        if not NAME.fullmatch(name):
            raise ValueError(f'bad machine name {name!r}')
        tok = f'(Join-Path $env:USERPROFILE ".pb-e2e-token-{secrets.token_hex(3)}")'
        path = self.sh(f'$f = {tok}; [IO.File]::WriteAllBytes($f, $input_bytes); '
                       '$me = [Security.Principal.WindowsIdentity]::GetCurrent().User; '
                       '$acl = [Security.AccessControl.FileSecurity]::new(); $acl.SetOwner($me); '
                       '$acl.SetAccessRuleProtection($true, $false); '
                       'foreach ($sid in @($me, [Security.Principal.SecurityIdentifier]::new("S-1-5-18"))) { '
                       '$acl.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new($sid, "FullControl", "Allow")) }; '
                       '[IO.File]::SetAccessControl($f, $acl); $f', timeout=90, input=token).ok().stdout.strip()
        try:
            done = self.pb('pair', '--enrollment-token-file', path, '--name', name, '--json', *extra, timeout=timeout, env=env)
        finally:
            self.sh(f'Remove-Item -Force -ErrorAction SilentlyContinue -LiteralPath {ps_quote(path)}')
        # Outside a terminal the elevated pb pair asks an administrator to confirm the account managed SSH trusts and
        # names it ("pass --yes --account user_..."): answer once with that account, as the administrator at the
        # console would.
        asked = re.search(r'--yes --account (user_[0-9a-f-]{36})', done.output)
        if done.code != 0 and asked and not extra:
            return self.pair(name, token, timeout, env, ('--yes', '--account', asked[1]))
        if done.code == 0:
            self.name = name
            ids = MACHINE_ID.findall(done.output)
            if ids:
                self.machine_id = ids[0]
        return done

    def service_manager_state(self):
        """The Paperboat services as the service control manager sees them: {name: {'state', 'pid', 'start'}}."""
        out = self.sh("Get-CimInstance Win32_Service -Filter \"Name like 'Paperboat%'\" | ForEach-Object "
                      '{ "$($_.Name)|$($_.State)|$($_.ProcessId)|$($_.StartMode)" }', timeout=90).ok().stdout
        services = {}
        for line in out.splitlines():
            parts = line.strip().split('|')
            if len(parts) == 4:
                services[parts[0]] = {'state': parts[1], 'pid': int(parts[2] or 0), 'start': parts[3]}
        return services

    HOST_PROCESSES = ("Get-CimInstance Win32_Process -Filter \"Name = 'pb.exe'\" | "
                      "Where-Object { $_.CommandLine -match 'daemon\\s+__host\\s*$' } | ForEach-Object { \"host $($_.ProcessId)\" }")

    def host_state(self):
        # the host child (`pb.exe daemon __host`) is a process of the Paperboat service, not a service of its own
        service = self.service_manager_state().get('Paperboat', {})
        hosts = [int(line.split()[1]) for line in self.sh(self.HOST_PROCESSES, timeout=90).ok().stdout.splitlines()
                 if line.startswith('host ')]
        running = service.get('state') == 'Running' and service.get('pid', 0) > 0
        said = (f'service Paperboat {service.get("state", "missing")} pid={service.get("pid", 0)}; '
                f'host child pids {hosts}')
        return {'pid': min(hosts, default=0) if running else 0, 'detail': said}

    # ---- switched off: Windows services
    def _services(self):
        out = self.sh("Get-Service -Name 'Paperboat*' -ErrorAction SilentlyContinue | Where-Object { $_.Status -ne 'Stopped' } | "
                      'ForEach-Object { "service $($_.Name)" }', timeout=120).ok().stdout
        return [line.strip() for line in out.splitlines() if line.strip()]

    def running(self):
        processes = self.sh("Get-CimInstance Win32_Process | Where-Object { $_.Name -match '^(pb|paperboat.*)\\.exe$' } | "
                            'ForEach-Object { "process $($_.ProcessId) $($_.Name) $($_.CommandLine)" }', timeout=120).ok().stdout
        return self._services() + [line.strip()[:200] for line in processes.splitlines() if line.strip()]

    def _stop_services(self, services):
        names = ','.join(ps_quote(entry.split()[1]) for entry in services)
        # several passes: one Paperboat service can start another while the set is being stopped
        self.sh(f'foreach ($pass in 1..3) {{ foreach ($n in {names}) {{ Stop-Service -Force -Name $n -ErrorAction SilentlyContinue }}; '
                'Start-Sleep 2 }; exit 0', timeout=240)

    def _start_services(self, services):
        names = ','.join(ps_quote(entry.split()[1]) for entry in reversed(services))
        result = self.sh(f'$rc = 0; foreach ($n in {names}) {{ try {{ Start-Service -Name $n -ErrorAction Stop }} catch {{ "start $n failed: $_"; $rc = 1 }} }}; '
                         'exit $rc', timeout=240)
        if result.code:
            self._start_failed(result, "Get-CimInstance Win32_Service -Filter \"Name like 'Paperboat%'\" | Format-List Name,State,ExitCode,ServiceSpecificExitCode | Out-String -Width 300; "
                               "Get-WinEvent -FilterHashtable @{ LogName = 'System','Application'; StartTime = (Get-Date).AddMinutes(-5) } -MaxEvents 400 -ErrorAction SilentlyContinue | "
                               "Where-Object { $_.Message -match '(?i)paperboat' } | Select-Object -First 80 | ForEach-Object { \"$($_.TimeCreated.ToString('o')) $($_.ProviderName) $($_.Id): $($_.Message)\" }; exit 0")

    def _not_started(self, services):
        running = set(self._services())
        return [entry for entry in services if entry not in running]

    def _kill_processes(self):
        self.sh("Get-Process -ErrorAction SilentlyContinue | Where-Object { $_.Name -match '^(pb|paperboat.*)$' } | "
                'Stop-Process -Force -ErrorAction SilentlyContinue; exit 0', timeout=90)

    # ---- evidence
    def removal_streams(self, since):
        def read(script):
            def stream(seconds):
                result = self.sh(script, timeout=seconds)
                if result.code:
                    return result.output, f'the read exited {result.code}'
                return result.stdout, ''
            return stream
        # the event log outlives pb: its service starts, stops and failures, those of the uninstall among them
        return {'eventlog': read(self.events_script(since)),
                **{name: read(script) for name, script in pblogs.windows_scripts().items()}}

    @staticmethod
    def events_script(since):
        start = f'[DateTimeOffset]::FromUnixTimeSeconds({int(since)}).LocalDateTime'
        return (f'$since = {start}; foreach ($log in "Application","System") {{ "== $log"; '
                'Get-WinEvent -FilterHashtable @{ LogName = $log; StartTime = $since } -MaxEvents 4000 -ErrorAction SilentlyContinue | '
                'Where-Object { $_.ProviderName -match "Paperboat" -or $_.Message -match "(?i)paperboat|pb\\.exe" } | '
                'Select-Object -First 400 | ForEach-Object { "$($_.TimeCreated.ToString(\'o\')) $($_.ProviderName) $($_.Id) $($_.LevelDisplayName): $($_.Message)" } }')

    def collect(self, directory, since):
        tail = ('$roots = "$env:LOCALAPPDATA\\Paperboat", "$env:ProgramData\\Paperboat"; '
                'Get-ChildItem -Recurse -File -ErrorAction SilentlyContinue $roots | '
                'Where-Object { ($_.FullName -match "diagnostics" -or $_.Extension -eq ".log" -or '
                '@("last-unexpected-failure.txt", "last-daemon-failure.txt", "last-diagnostics-failure.txt", '
                '"last-setup-failure.json", "start-failure.txt") -contains $_.Name) -and $_.Extension -ne ".zip" } | '
                'Sort-Object LastWriteTime -Descending | Select-Object -First 30 | ForEach-Object { "== $($_.FullName)"; '
                'Get-Content -Tail 800 -ErrorAction SilentlyContinue -LiteralPath $_.FullName }')
        doctor = (f'$e = (Get-ChildItem -ErrorAction SilentlyContinue {ps_quote(EXE)} | Select-Object -First 1).FullName; '
                  'if ($e) { & $e daemon status --json 2>&1 | ForEach-Object { "$_" }; & $e doctor --json 2>&1 | ForEach-Object { "$_" } } else { "pb is not installed" }; exit 0')
        services = ('Get-CimInstance Win32_Service -Filter "Name like \'Paperboat%\'" | Format-List Name,State,StartMode,ProcessId,ExitCode | Out-String -Width 300; '
                    'Get-CimInstance Win32_Process | Where-Object { $_.Name -match "^(pb|paperboat)" } | Format-List ProcessId,ParentProcessId,Name,CommandLine | Out-String -Width 300')
        self._collect(directory, {'eventlog': self.events_script(since), 'diagnostics': tail, 'doctor': doctor,
                                  'services': services},
                      timeout=240)

    # ---- cleanliness
    LEFTOVERS = r'''
foreach ($d in "C:\Program Files\Paperboat", "$env:LOCALAPPDATA\Paperboat", "$env:ProgramData\Paperboat") { if (Test-Path -LiteralPath $d) { "state $d" } }
Get-Item -Path "C:\Program Files\Paperboat.delete-*" -ErrorAction SilentlyContinue | ForEach-Object { "state $($_.FullName)" }
Get-Service -Name 'Paperboat*' -ErrorAction SilentlyContinue | ForEach-Object { "unit $($_.Name) $($_.Status)" }
Get-Process -ErrorAction SilentlyContinue | Where-Object { $_.Name -match '^(pb|paperboat.*)$' } | ForEach-Object { "process $($_.Id) $($_.Name)" }
Get-ChildItem -LiteralPath 'Cert:\LocalMachine\Root' -ErrorAction SilentlyContinue | Where-Object { $_.Subject -like '*Paperboat Local Root CA*' } | ForEach-Object { "trust $($_.Thumbprint) $($_.Subject)" }
'''

    def leftovers(self):
        out = self.sh(self.LEFTOVERS, timeout=120)
        if out.code:
            raise V.SetupError(f'cannot inspect {self.label}: {out.output[-500:]}')
        return self.without_plain_logs([line.strip() for line in out.stdout.splitlines() if line.strip()])

    def files_under(self, path):
        p = ps_quote(path)
        done = self.sh(f'$i = Get-Item -Force -LiteralPath {p} -ErrorAction Stop; '
                       'if (-not $i.PSIsContainer) { $items = @($i) } else { $items = @(Get-ChildItem -Force -Recurse -LiteralPath '
                       f'{p} -ErrorAction Stop | Where-Object {{ -not $_.PSIsContainer -or ($_.Attributes -band [IO.FileAttributes]::ReparsePoint) }}) }}; '
                       'foreach ($f in $items) { if ($f.Attributes -band [IO.FileAttributes]::ReparsePoint) { "link:$($f.FullName)" } '
                       'else { $f.FullName } }', timeout=120)
        if done.code:
            raise RuntimeError(f'cannot list {path}: {done.output[-200:]}')
        return [line.strip() for line in done.stdout.splitlines() if line.strip()]

    def uninstall(self):
        """`pb uninstall`, then its detached helper: Windows finishes after the command returns. A receipt that says
        `pending` names a status file; its path is checked, then it is polled until it says completed, failed or
        timed_out and the helper process is gone, at most HELPER_LIMIT. Code 0 only for `completed` (or a receipt that
        already says uninstalled). A missing or unreadable status, a bad path or no final state in time is code 1. How
        long it took and the file's content go to stderr, uninstall_note and uninstall_status."""
        self.uninstall_note = self.uninstall_status = ''
        self.uninstall_reported_left = []
        result = self.sh(self.uninstall_script(), timeout=600)
        self.read_helper(result.stderr)
        if result.code == 0:
            self.pb_path = ''
        return result

    def uninstall_script(self):
        return (f'$e = (Get-ChildItem -ErrorAction SilentlyContinue {ps_quote(EXE)} | Select-Object -First 1).FullName; '
                'if (-not $e) { exit 0 }; '
                "$o = & $e uninstall --yes --json | Out-String; $o; "
                'if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }; '
                '$w = [Diagnostics.Stopwatch]::StartNew(); '
                'function Say($state, $running, $told) { [Console]::Error.WriteLine("pbe2e-uninstall-helper state=$state '
                'running=$running seconds=$([int]$w.Elapsed.TotalSeconds) status=$told") }; '
                'try { $r = $o | ConvertFrom-Json; if ($null -ne $r.data) { $r = $r.data } } catch { $r = $null }; '
                "if ($null -eq $r) { Say 'no-receipt' $false ''; exit 1 }; "
                "if ($r.state -ne 'pending') { if ($r.uninstalled -eq $true) { exit 0 }; Say 'bad-receipt' $false ''; exit 1 }; "
                '$p = [string]$r.completion_status_path; '
                "if (-not $p) { Say 'no-status-path' $false ''; exit 1 }; "
                f"if ($p -notmatch {ps_quote(STATUS_PATH)} -or $p.Contains('\\..\\') -or $p.Contains('\\.\\')) "
                "{ Say 'bad-status-path' $false $p; exit 1 }; "
                "$state = 'missing'; $raw = ''; "
                'while ($true) { '
                f"$running = [bool](Get-Process -Name '{HELPER_PROCESS}' -ErrorAction SilentlyContinue); "
                '$i = Get-Item -LiteralPath $p -Force -ErrorAction SilentlyContinue; '
                "if (-not $i) { $state = 'missing' } "
                f"elseif (($i.Attributes -band [IO.FileAttributes]::ReparsePoint) -or $i.Length -gt {STATUS_BYTES}) {{ $state = 'unreadable' }} "
                'else { try { $raw = [string](Get-Content -Raw -LiteralPath $p -ErrorAction Stop); $s = $raw | ConvertFrom-Json; '
                f"if ($s.schema -eq '{STATUS_SCHEMA}') {{ $state = [string]$s.state }} else {{ $state = 'unreadable' }} }} "
                "catch { $state = 'unreadable' } }; "
                "if (($state -in 'completed', 'failed', 'timed_out') -and -not $running) { break }; "
                f'if ($w.Elapsed.TotalSeconds -ge {HELPER_LIMIT}) {{ break }}; Start-Sleep 2 }}; '
                "Say $state $running (($raw -replace '[\\r\\n]+', ' ').Trim()); "
                "if ($state -eq 'completed' -and -not $running) { exit 0 }; exit 1")

    def read_helper(self, stderr):
        said = HELPER_SAID.search(stderr)
        if not said:
            return
        state, running, seconds, status = said.groups()
        self.uninstall_note = (f'Windows helper: state {state or "none"}, process '
                               f'{"still running" if running == "True" else "gone"}, {seconds}s after pb uninstall '
                               f'returned (limit {HELPER_LIMIT}s)')
        self.uninstall_status = status
        if state != 'completed':
            return
        try:
            told = json.loads(status)
        except ValueError:
            self.uninstall_reported_left = ['the helper\'s completed status cannot be parsed']
            return
        self.uninstall_reported_left = [f'the helper reports it left: {item}' for item in told.get('leftover') or []]
        if told.get('removal_at_restart'):
            self.uninstall_reported_left.append('the helper reports files that stay until a restart')

    PURGE = r'''
Get-Service -Name 'Paperboat*' -ErrorAction SilentlyContinue | ForEach-Object { Stop-Service -Force -Name $_.Name -ErrorAction SilentlyContinue; sc.exe delete $_.Name | Out-Null }
Get-Process -ErrorAction SilentlyContinue | Where-Object { $_.Name -match '^(pb|paperboat.*)$' } | Stop-Process -Force -ErrorAction SilentlyContinue
Start-Sleep 3
foreach ($d in "C:\Program Files\Paperboat", "$env:LOCALAPPDATA\Paperboat", "$env:ProgramData\Paperboat") { if (Test-Path -LiteralPath $d) { cmd /c "takeown /F `"$d`" /R /D Y >nul 2>&1 & icacls `"$d`" /grant Administrators:F /T /C >nul 2>&1"; Remove-Item -Recurse -Force -LiteralPath $d -ErrorAction SilentlyContinue } }
Remove-Item -Force -ErrorAction SilentlyContinue "$env:USERPROFILE\.pb-e2e-token-*", "$env:USERPROFILE\pb-new-*.exe", "$env:USERPROFILE\pb-rollback-*.exe"
Get-ChildItem -LiteralPath 'Cert:\LocalMachine\Root' -ErrorAction SilentlyContinue | Where-Object { $_.Subject -like '*Paperboat Local Root CA*' } | ForEach-Object { Remove-Item -LiteralPath ("Cert:\LocalMachine\Root\" + $_.Thumbprint) -Force -ErrorAction SilentlyContinue }
exit 0
'''

    def purge(self):
        """Remove what an earlier, finished run left on a runner nobody holds. Not how a user uninstalls."""
        self.sh(self.PURGE, timeout=300).ok()

    def answers(self):
        return self.probe()

    def settle_leftovers(self, timeout=60):
        deadline = time.monotonic() + timeout
        remaining = self.leftovers()
        while remaining and time.monotonic() < deadline:
            time.sleep(5)
            remaining = self.leftovers()
        return remaining

    def remaining_after_uninstall(self, sessions=0):
        """At once: uninstall() has waited for the helper. What the helper says it left counts too. Only processes of
        sessions the harness itself just ended may take SESSIONS_END to go."""
        deadline = time.monotonic() + SESSIONS_END
        remaining = self.leftovers()
        while sessions and remaining and all(item.startswith('process ') for item in remaining) \
                and time.monotonic() < deadline:
            time.sleep(1)
            remaining = self.leftovers()
        return remaining + self.uninstall_reported_left

    def listing(self, leftovers):
        paths = [line[len('state '):] for line in leftovers if line.startswith('state ')]
        if not paths:
            return 'no directory among the leftovers'
        # names and owners only: no file is opened
        return self.sh(f'foreach ($d in {", ".join(map(ps_quote, paths))}) {{ "== $d"; '
                       '@(Get-Item -Force -LiteralPath $d -ErrorAction SilentlyContinue) + '
                       '@(Get-ChildItem -Force -Recurse -Depth 3 -LiteralPath $d -ErrorAction SilentlyContinue | '
                       'Select-Object -First 100) | ForEach-Object { $o = "unreadable"; '
                       'try { $o = (Get-Acl -LiteralPath $_.FullName -ErrorAction Stop).Owner } catch {}; '
                       '"$($_.FullName) owner=$o" } }', timeout=120).output

    def _remove_workdir(self):
        """None once the test's directory is gone, else what Windows said."""
        path = ps_quote(self._workdir)
        gone = self.sh(f'try {{ Remove-Item -Recurse -Force -LiteralPath {path} -ErrorAction Stop }} '
                       f'catch {{ "$($_.Exception.Message)" }}; if (Test-Path -LiteralPath {path}) {{ exit 1 }}',
                       timeout=120)
        return (gone.output.strip()[-300:] or f'exit {gone.code}') if gone.code else None

    def cleanup(self):
        left = self._kill_procs()
        try:
            self.come_online()
        except Exception as problem:
            left.append(f'bringing the machine back online: {problem}')
            self._offline = None
        for port in list(self._servers):
            try:
                self.stop_http(port)
            except Exception as problem:
                left.append(f'fixture server on port {port}: {problem}')
        # a session the test left open can stand in its directory, and Windows removes no directory that is a process's
        # current one. pb uninstall ends the sessions, so a directory that would not go is tried once more after it
        held = bool(self._workdir) and self._remove_workdir() is not None
        removed = self.uninstall()
        if removed.code:
            left.append(f'pb uninstall exited {removed.code}: {removed.output[-400:]}')
        remaining = self.settle_leftovers()
        if remaining:
            self.purge()
            left.append(f'after pb uninstall (purged by the harness): {remaining}; still there: {self.leftovers()}')
        if held:
            why = self._remove_workdir()
            if why is not None:
                left.append(f'{self._workdir} (still there after pb uninstall): {why}')
        self._workdir = None
        if left:
            raise AssertionError(f'LEFT BEHIND on {self.label}: ' + '; '.join(left))
