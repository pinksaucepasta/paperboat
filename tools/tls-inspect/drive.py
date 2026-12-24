#!/usr/bin/env python3
"""Paperboat's user flows through the TLS-inspection rig (README.md): PASS/FAIL per flow plus the rig's evidence.

    python3 tools/tls-inspect/drive.py --rigged HOST --outside HOST --build DIR [--mode env|pac] [--out DIR]
                                       [--server URL --token-cmd CMD]

HOST is an ssh alias (Linux, macOS or Windows, passwordless sudo / elevated); DIR holds pb-linux-amd64,
pb-darwin-arm64 and pb-windows-amd64.exe of one build. Sign-in is the one the smoke and E2E suites use without a person:
a one-shot enrollment token of a stored console session (tools/device-smoke/mint_enrollment_token.mjs; default the Free
fixture account, `smoke.SMOKE_FREE_STATE` in ~/.config/paperboat-dev/targets.json) and `pb pair
--enrollment-token-file`. The rigged host is paired behind the rig; the outside host directly. Everything the run made
(both installs, both machine records, the rig) is removed at the end, whatever the result.

Against another control plane (staging, which has no console session): --server URL goes to every `pb install` and
`pb pair`; --token-cmd CMD gives the token of a machine named N as the stdout of `sh -c "CMD N"`. Either one skips the
console: no minting, and the machine records are left to that server's own reset.
"""
import argparse
import base64
import json
import os
from pathlib import Path
import re
import secrets
import shlex
import subprocess
import sys
import tempfile
import time
import urllib.request

HERE = Path(__file__).resolve().parent
REPO = HERE.parent.parent
TARGETS = Path('~/.config/paperboat-dev/targets.json').expanduser()
MACHINE_ID = re.compile(r'machine_[0-9a-f-]{36}')
URL = re.compile(r'https://[A-Za-z0-9.-]+(?::\d+)?')
WEB_PORT = 18080
CLIXML = re.compile(r'#< CLIXML\r?\n?(?:<Objs.*?</Objs>\r?\n?)?', re.S)  # PowerShell's progress records on stderr
BINARY = {'linux': 'pb-linux-amd64', 'macos': 'pb-darwin-arm64', 'windows': 'pb-windows-amd64.exe'}


def ps_quote(text):
    return "'" + str(text).replace("'", "''") + "'"


class Host:
    def __init__(self, alias, rigged, server=None):
        self.alias, self.rigged = alias, rigged
        self.server = ['--server', server] if server else []
        # `ver` answers in cmd; `uname -s` in a POSIX shell, Git Bash on Windows included
        probe = subprocess.run(['ssh', '-o', 'BatchMode=yes', alias, 'uname -s || ver'], capture_output=True, text=True,
                               timeout=90)
        said = probe.stdout
        self.os = ('linux' if 'Linux' in said else 'macos' if 'Darwin' in said else
                   'windows' if re.search('Windows|MSYS|MINGW|CYGWIN', said) else '')  # pool Windows hosts: Git Bash
        if not self.os:
            raise SystemExit(f'drive: {alias} did not say its OS over ssh: {(probe.stdout + probe.stderr).strip()[-300:]}')
        self.win = self.os == 'windows'
        self.tools = 'C:/pbrig-tools' if self.win else '/tmp/pbrig-tools'
        self.pb = None  # the installed pb, a shell word
        self.name = f'pbrig-{"in" if rigged else "out"}-{self.os}-{secrets.token_hex(3)}'
        self.machine_id = None

    def run(self, script, timeout=180, input=None):
        """(exit code, stdout+stderr). On the rigged host every command gets the rig's shell proxy settings."""
        if self.win:
            if self.rigged:
                script = "if (Test-Path C:\\pbrig\\env.ps1) { . C:\\pbrig\\env.ps1 }\n" + script
            # the exit code is the last native command's (a trailing cleanup must not turn a failure into 0)
            script = "$ProgressPreference = 'SilentlyContinue'\n$code = 0\n" + script + "\nexit $code"
            encoded = base64.b64encode(script.encode('utf-16-le')).decode()
            remote = f'powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -EncodedCommand {encoded}'
        else:
            if self.rigged:
                script = '[ -r /opt/pbrig/env.sh ] && . /opt/pbrig/env.sh\n' + script
            remote = 'bash -lc ' + shlex.quote(script)
        try:
            done = subprocess.run(['ssh', '-o', 'BatchMode=yes', '-o', 'ServerAliveInterval=15', self.alias, remote],
                                  input=input, capture_output=True, text=True, timeout=timeout)
            return done.returncode, CLIXML.sub('', done.stdout + done.stderr)
        except subprocess.TimeoutExpired as expired:
            out = (expired.stdout or b'') + (expired.stderr or b'')
            text = out.decode(errors='replace') if isinstance(out, bytes) else out
            return 124, CLIXML.sub('', text) + f'\n(timed out after {timeout} s)'

    def pb_cmd(self, *args):
        if self.win:
            return f'& {ps_quote(self.pb)} ' + ' '.join(ps_quote(a) for a in args) + '; $code = $LASTEXITCODE'
        return f'{self.pb} ' + ' '.join(shlex.quote(a) for a in args)

    def pb_run(self, *args, timeout=180, input=None):
        return self.run(self.pb_cmd(*args), timeout=timeout, input=input)

    def rig(self, verb, timeout=600):
        if self.win:
            # rig.ps1 does not set $LASTEXITCODE (only verify exits with its verdict): a throw is the failure
            return self.run(f'try {{ & {self.tools}/rig.ps1 {verb} }} catch {{ $code = 1; Write-Output $_ }}',
                            timeout=timeout)
        return self.run(f'sudo bash {self.tools}/rig.sh {verb}', timeout=timeout)

    def stage(self, build):
        self.run(f'New-Item -ItemType Directory -Force {self.tools} | Out-Null' if self.win else f'mkdir -p {self.tools}')
        files = [str(build / BINARY[self.os])] + ([str(HERE / n) for n in ('rig.sh', 'rig.ps1', 'addon.py')]
                                                   if self.rigged else [])
        subprocess.run(['scp', '-q', '-o', 'BatchMode=yes', *files, f'{self.alias}:{self.tools}/'], check=True, timeout=600)

    def install(self):
        staged = f'{self.tools}/{BINARY[self.os]}'
        if self.win:
            code, out = self.run(f'& {ps_quote(staged)} install {" ".join(ps_quote(a) for a in self.server)} --json; '
                                 '$code = $LASTEXITCODE', timeout=900)
        else:
            code, out = self.run(f'chmod +x {staged} && {staged} install {shlex.join(self.server)} --json', timeout=900)
        found = re.search(r'"executable"\s*:\s*"((?:[^"\\]|\\.)*)"', out)
        self.pb = json.loads(f'"{found[1]}"') if found else ('pb.exe' if self.win else 'pb')
        return code == 0, out

    def pair(self, token):
        """The token reaches the host in a 0600 file (never argv or a log) and is removed after the pair."""
        path = f'{self.tools}/token-{secrets.token_hex(3)}'
        if self.win:  # PowerShell -EncodedCommand over ssh does not hand stdin to the script: copy a file instead
            with tempfile.NamedTemporaryFile('w', prefix='pbrig-token-') as local:
                local.write(token)
                local.flush()
                subprocess.run(['scp', '-q', '-o', 'BatchMode=yes', local.name, f'{self.alias}:{path}'], check=True, timeout=120)
            acl = (f'$id = [Security.Principal.WindowsIdentity]::GetCurrent(); '
                   f'$acl = New-Object Security.AccessControl.FileSecurity; '
                   f'$acl.SetOwner($id.User); '
                   f'$acl.SetAccessRuleProtection($true, $false); '
                   f'$acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule($id.User, "FullControl", "Allow"))); '
                   f'$acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule((New-Object Security.Principal.SecurityIdentifier "S-1-5-18"), "FullControl", "Allow"))); '
                   f'Set-Acl -Path {ps_quote(path)} -AclObject $acl')
            script = (f'{acl}\ntry {{ {self.pb_cmd("pair", *self.server, "--name", self.name, "--enrollment-token-file", path, "--json")} }} '
                      f'finally {{ Remove-Item -Force {ps_quote(path)} }}')
            code, out = self.run(script, timeout=600)
        else:
            script = (f'f={path}; umask 077; cat > "$f"; trap \'rm -f "$f"\' EXIT; '
                      + self.pb_cmd('pair', *self.server, '--name', self.name, '--enrollment-token-file', path, '--json'))
            code, out = self.run(script, timeout=600, input=token)
        ids = MACHINE_ID.findall(out)
        self.machine_id = ids[0] if ids else None
        return code == 0, out

    def serve(self, marker):
        """A local web server on 127.0.0.1:WEB_PORT whose /marker.txt is `marker`."""
        if self.win:
            return self.run(f'New-Item -ItemType Directory -Force C:/pbrig-web | Out-Null; '
                            f'Set-Content -NoNewline C:/pbrig-web/marker.txt {ps_quote(marker)}; '
                            '$p = Invoke-CimMethod Win32_Process Create -Arguments @{ CommandLine = '
                            f'"python -m http.server {WEB_PORT} --bind 127.0.0.1 --directory C:\\pbrig-web" }}; '
                            '$p.ProcessId | Set-Content C:/pbrig-web.pid')
        return self.run(f'mkdir -p /tmp/pbrig-web && printf %s {shlex.quote(marker)} > /tmp/pbrig-web/marker.txt && '
                        f'cd /tmp/pbrig-web && (nohup python3 -m http.server {WEB_PORT} --bind 127.0.0.1 '
                        '</dev/null >/dev/null 2>&1 & echo $! > /tmp/pbrig-web.pid)')

    def unserve(self):
        if self.win:
            self.run('Stop-Process -Force -Id (Get-Content C:/pbrig-web.pid) -ErrorAction SilentlyContinue; '
                     'Remove-Item -Recurse -Force C:/pbrig-web, C:/pbrig-web.pid -ErrorAction SilentlyContinue')
        else:
            self.run('kill "$(cat /tmp/pbrig-web.pid)" 2>/dev/null; rm -rf /tmp/pbrig-web /tmp/pbrig-web.pid')

    def uninstall(self):
        if self.pb:
            return self.pb_run('uninstall', '--yes', timeout=600)
        return 0, ''

    def remove_tools(self):
        if self.win:
            self.run(f'Remove-Item -Recurse -Force {self.tools} -ErrorAction SilentlyContinue')
        else:
            self.run(f'rm -rf {self.tools}')


def passed(result):
    code, out = result
    return code == 0, out


def fetch(url, marker, bound=180):
    """GET url from here, outside the rig, until it answers with marker (or bound seconds pass)."""
    deadline, last = time.time() + bound, ''
    while time.time() < deadline:
        try:
            with urllib.request.urlopen(url, timeout=20) as answer:
                body = answer.read(4096).decode(errors='replace')
                if marker in body:
                    return True, f'{url} -> {answer.status} with the marker'
                last = f'{answer.status}: {body[:200]}'
        except Exception as error:  # every failure is a retry until the bound
            last = repr(error)[:300]
        time.sleep(5)
    return False, f'{url} never served the marker in {bound} s; last: {last}'


class Run:
    def __init__(self, out):
        self.out, self.flows = out, []

    def flow(self, name, action):
        started = time.time()
        try:
            ok, detail = action()
        except Exception as error:  # a crashed flow is a FAIL with its reason, the next flow still runs
            ok, detail = False, f'{type(error).__name__}: {error}'
        seconds = round(time.time() - started)
        self.flows.append({'flow': name, 'verdict': 'PASS' if ok else 'FAIL', 'seconds': seconds, 'detail': detail})
        (self.out / f'{len(self.flows):02d}-{name}.log').write_text(detail)
        tail = ' '.join(detail.split())[-240:]
        print(f'{"PASS" if ok else "FAIL"} {name} ({seconds} s){"" if ok else ": " + tail}', flush=True)
        return ok


def smoke_settings(args):
    smoke = json.loads(TARGETS.read_text()).get('smoke', {}) if TARGETS.exists() else {}
    origin = args.origin or smoke.get('SMOKE_CONSOLE_ORIGIN')
    state = args.state or smoke.get('SMOKE_FREE_STATE')
    if not origin or not state:
        sys.exit('drive: no console origin or session state (--origin, --state, or smoke.* in targets.json)')
    env = dict(os.environ, ORIGIN=origin, STATE=os.path.expanduser(state))
    if smoke.get('SMOKE_PW_MODULE'):
        env['PW_MODULE'] = os.path.expanduser(smoke['SMOKE_PW_MODULE'])
    return env


def mint(env):
    done = subprocess.run(['node', str(REPO / 'tools/device-smoke/mint_enrollment_token.mjs')], env=env,
                          capture_output=True, text=True, timeout=120)
    if done.returncode or not done.stdout:
        raise RuntimeError(f'minting an enrollment token failed: {done.stderr.strip()[:300]}')
    return done.stdout


def token_from(command, name):
    """The token of machine NAME: stdout of `sh -c "COMMAND NAME"`; never printed, never logged."""
    done = subprocess.run(['sh', '-c', f'{command} {shlex.quote(name)}'], capture_output=True, text=True, timeout=300)
    if done.returncode or not done.stdout.strip():
        raise RuntimeError(f'the token command failed (exit {done.returncode}): {done.stderr.strip()[:300]}')
    return done.stdout.strip()


def flows(run, rigged, outside, token):
    marker = 'pbrig-marker-' + secrets.token_hex(6)
    run.flow('rig-verify', lambda: passed(rigged.rig('verify')))
    if not run.flow('install', rigged.install):
        return
    if not run.flow('signin', lambda: rigged.pair(token(rigged))):
        return
    run.flow('connect', lambda: passed(rigged.pb_run('ping', outside.name, timeout=240)))
    for name, client, target in (('exec', rigged, outside), ('exec-in', outside, rigged)):
        argv = ['cmd', '/c', 'echo', marker] if target.win else ['echo', marker]

        def exec_flow(client=client, target=target, argv=argv):
            code, out = client.pb_run('exec', target.name, '--timeout', '90s', '--', *argv, timeout=240)
            return code == 0 and marker in out, out
        run.flow(name, exec_flow)
    for name, client, target in (('ssh', rigged, outside), ('ssh-in', outside, rigged)):
        def ssh_flow(client=client, target=target):
            # first connect waits for the host key to be trusted; answer it instead of hanging on a prompt
            for _ in range(12):
                _, out = client.pb_run('ssh', target.name, '--', 'exit 0', timeout=120)
                pending = re.search(r'pb ssh trust-host (\S+) --fingerprint ([^\s`"\'\']+)', out)
                if not pending:
                    break
                client.pb_run('ssh', 'trust-host', target.name, '--fingerprint', pending[2], '--json', timeout=120)
                time.sleep(5)
            code, out = client.pb_run('ssh', target.name, '--', 'echo ' + marker, timeout=300)
            return code == 0 and marker in out, out
        run.flow(name, ssh_flow)
    code, out = rigged.serve(marker)
    if code:
        run.flow('temporary', lambda: (False, 'the local web server did not start: ' + out))
        return

    def temporary():
        code, out = rigged.pb_run('tunnel', str(WEB_PORT), '--background', '--ttl', '30m', '--json', timeout=300)
        found = URL.search(out)
        if code or not found:
            return False, out
        ok, detail = fetch(found[0] + '/marker.txt', marker)
        return ok, out + '\n' + detail

    def tunnel():
        code, out = rigged.pb_run('tunnel', 'create', 'pbrig-' + secrets.token_hex(3), '--port', str(WEB_PORT),
                                  '--ttl', '30m', '--wait', '--timeout', '120s', '--json', timeout=300)
        found = re.search(r'"stable_endpoint"\s*:\s*"(https://[^"]+)"', out)
        if code or not found:
            return False, out
        ok, detail = fetch(found[1].rstrip('/') + '/marker.txt', marker)
        return ok, out + '\n' + detail
    run.flow('temporary', temporary)
    run.flow('tunnel', tunnel)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--rigged', required=True)
    parser.add_argument('--outside', required=True)
    parser.add_argument('--build', required=True, type=Path)
    parser.add_argument('--mode', choices=('env', 'pac'), default='env')
    parser.add_argument('--out', type=Path)
    parser.add_argument('--origin', help='console origin (default smoke.SMOKE_CONSOLE_ORIGIN)')
    parser.add_argument('--state', help='Playwright storage state of the account (default smoke.SMOKE_FREE_STATE)')
    parser.add_argument('--server', help='control plane URL for every pb install and pb pair (e.g. staging); skips the console')
    parser.add_argument('--token-cmd', help='shell command; the token of a machine named N is the stdout of `sh -c "CMD N"`;'
                                            ' skips the console')
    args = parser.parse_args()
    console = not (args.server or args.token_cmd)
    if args.server and not args.token_cmd:
        sys.exit('drive: --server needs --token-cmd (only the default control plane has a console session to mint from)')
    out = args.out or Path(f'~/tls-inspect-runs/{time.strftime("%Y%m%d-%H%M%S")}-{args.rigged}').expanduser()
    out.mkdir(parents=True, exist_ok=True)
    env = smoke_settings(args) if console else None
    token = (lambda host: mint(env)) if console else (lambda host: token_from(args.token_cmd, host.name))
    rigged, outside = Host(args.rigged, True, args.server), Host(args.outside, False, args.server)
    print(f'drive: rigged {rigged.alias} ({rigged.os}, {args.mode}), outside {outside.alias} ({outside.os}), out {out}',
          flush=True)
    run = Run(out)
    cleanup_failures = []
    try:
        rigged.stage(args.build)
        outside.stage(args.build)
        if run.flow('outside-install', outside.install) and \
                run.flow('outside-signin', lambda: outside.pair(token(outside))) and \
                run.flow('rig-up', lambda: passed(rigged.rig('up ' + args.mode))):
            flows(run, rigged, outside, token)
        else:
            run.flows.append({'flow': 'setup', 'verdict': 'FAIL', 'seconds': 0,
                              'detail': 'outside install/signin or rig up failed; flows skipped'})
    finally:
        code, status = rigged.rig('status')
        (out / 'rig-status.txt').write_text(status)
        code, log = rigged.run('Get-Content C:/pbrig/proxy.log' if rigged.win else 'sudo cat /opt/pbrig/proxy.log')
        (out / 'proxy.log').write_text(log)
        rigged.unserve()
        for host in (rigged, outside):  # rigged first, behind the rig, as a user there would
            code, out_text = host.uninstall()
            if code:
                cleanup_failures.append(f'uninstall on {host.alias} exit {code}: {out_text.strip()[-300:]}')
        code, down = rigged.rig('down')
        if code:
            cleanup_failures.append(f'rig down on {rigged.alias} exit {code}: {down.strip()[-300:]}')
        print(f'drive: rig down: {" ".join(down.split())[-200:]}', flush=True)
        rigged.remove_tools()
        outside.remove_tools()
        ids = [h.machine_id for h in (rigged, outside) if h.machine_id]
        if not console:
            print('drive: staging: machine records left in the staging database (staging.py reset clears them)', flush=True)
        elif ids:
            removed = subprocess.run(['node', str(HERE / 'remove_machines.mjs'), *ids], env=env, capture_output=True,
                                     text=True, timeout=300)
            if removed.returncode:
                cleanup_failures.append(f'remove_machines exit {removed.returncode}: {(removed.stdout + removed.stderr).strip()[-300:]}')
            print('drive: machine records: ' + ' '.join((removed.stdout + removed.stderr).split()), flush=True)
        for failure in cleanup_failures:
            print(f'drive: cleanup FAILED: {failure}', flush=True)
        (out / 'results.json').write_text(json.dumps({'rigged': rigged.alias, 'rigged_os': rigged.os,
                                                      'outside': outside.alias, 'mode': args.mode,
                                                      'build': str(args.build), 'flows': run.flows,
                                                      'cleanup_failures': cleanup_failures}, indent=1))
        print(f'drive: evidence in {out} (rig-status.txt: CONNECTed hosts, TLS failures, firewall counters)')
        print(status, flush=True)
    return 0 if not cleanup_failures and all(f['verdict'] == 'PASS' for f in run.flows) else 1


if __name__ == '__main__':
    sys.exit(main())
