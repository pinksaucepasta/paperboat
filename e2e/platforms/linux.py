"""Linux over ssh. Install and pairing happen before the run (fleet bring-up); the lab names the paired machine."""
import json
from pathlib import Path
import re
import shlex
import subprocess
import threading
import time

from e2e.core.outcome import not_run, setup_fail
from e2e.platforms.base import PosixDevice, Proc, Result

HARNESS = Path(__file__).resolve().parents[2] / 'tools' / 'device-smoke'  # stage_binary.sh
MACHINE_ID = re.compile(r'machine_[0-9a-f-]{36}')
LOGIN = re.compile(r'[a-z_][a-z0-9_-]{0,30}')


def last_object(text):
    """The last JSON object printed on a line (pb --json receipts may follow other output)."""
    for line in reversed(text.splitlines()):
        if '{' not in line:
            continue
        try:
            value = json.JSONDecoder().raw_decode(line[line.index('{'):])[0]
        except ValueError:
            continue
        if isinstance(value, dict):
            return value
    return {}

SERVER = ('import http.server as h, sys\n'
          'class H(h.BaseHTTPRequestHandler):\n'
          '    def do_GET(s):\n'
          '        b = open("body", "rb").read(); s.send_response(200)\n'
          '        s.send_header("Content-Length", str(len(b))); s.end_headers(); s.wfile.write(b)\n'
          '    def log_message(s, *a): pass\n'
          'server = h.ThreadingHTTPServer(("127.0.0.1", 0), H)\n'
          'open("port", "w").write(str(server.server_port) + "\\n"); server.serve_forever()\n')


class SshProc(Proc):
    def __init__(self, argv, command, log):
        self.command, self.log, self.started = command, log, time.monotonic()
        self.process = subprocess.Popen(argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        self.output = bytearray()
        self.consumed = 0
        self.reader = threading.Thread(target=self._read, daemon=True)
        self.reader.start()

    def _read(self):
        while chunk := self.process.stdout.read1(65536):
            self.output += chunk

    def text(self):
        return bytes(self.output).decode(errors='replace')

    def expect(self, regex, timeout):
        """Matches only output after the previous match, so an old line never satisfies a new wait."""
        deadline = time.monotonic() + timeout
        while True:
            ended = not self.reader.is_alive()
            text = self.text()
            match = re.compile(regex).search(text, self.consumed)
            if match:
                self.consumed = match.end()
                return match
            if ended or time.monotonic() >= deadline:
                reason = 'the process ended' if ended else f'{timeout}s passed'
                raise AssertionError(f'{reason} without {regex!r}: {self.command}\n{text[-4000:]}')
            time.sleep(0.05)

    def send(self, text):
        self.process.stdin.write(text.encode())
        self.process.stdin.flush()

    def kill(self):
        if self.process.poll() is None:
            self.process.kill()
        self.process.wait()

    def wait(self, timeout):
        try:
            code = self.process.wait(timeout)
        except subprocess.TimeoutExpired:
            self.kill()
            raise AssertionError(f'still running after {timeout}s: {self.command}\n{self.text()[-4000:]}') from None
        self.reader.join(5)
        result = Result(code, self.text(), '', time.monotonic() - self.started, self.command)
        self.log(result)
        return result


class LinuxDevice(PosixDevice):
    os = 'linux'

    def __init__(self, entry, host, log=lambda device, result: None):
        self.id = entry['id']
        self.name = entry.get('name', '')
        self.pb_path = entry.get('pb', '"$HOME/.local/bin/pb"')
        self.entry, self.host = entry, host
        self._log = lambda result: log(self.id, result)
        self._procs, self._servers = [], []
        self.machine_id = entry.get('machine_id', '')

    def probe(self):
        return self.host.probe()

    def remote(self, script, env=None):
        exports = ''.join(f'export {key}={shlex.quote(str(value))}; ' for key, value in (env or {}).items())
        return 'bash -lc ' + shlex.quote(exports + script)

    def sh(self, script, timeout=60, input=None, env=None):
        result = self.host.run(self.remote(script, env), timeout=timeout, input=input)
        result.command = script
        self._log(result)
        if result.code == 255 and not self.probe():
            # The transport died. The runner decides between SETUP-FAIL (lease proof) and FAIL.
            raise AssertionError(f'device {self.id} stopped answering during: {script}\n{result.stderr[-2000:]}')
        return result

    def spawn_pb(self, *args, pty=False):
        script = self.pb_path + ''.join(' ' + shlex.quote(str(arg)) for arg in args)
        proc = SshProc(self.host.argv(self.remote('exec ' + script), tty=pty), script, self._log)
        self._procs.append(proc)
        return proc

    def serve_http(self, body):
        directory = self.sh('mktemp -d ' + shlex.quote(self.workdir + '/http.XXXXXX')).ok().stdout.strip()
        self.write(directory + '/body', body.encode() if isinstance(body, str) else body)
        self.write(directory + '/server.py', SERVER.encode())
        out = self.sh(f'cd {shlex.quote(directory)} && (nohup python3 server.py >server.log 2>&1 & echo $! >pid) && '
                      'for i in $(seq 100); do [ -s port ] && break; sleep 0.2; done; cat port || cat server.log')
        lines = out.stdout.strip().splitlines()
        self._servers.append(directory)
        if not lines or not lines[-1].isdigit():
            setup_fail(f'the fixture web server did not start on {self.id}: {out.stdout[-500:]} {out.stderr[-500:]}')
        return int(lines[-1])

    # ---- lifecycle (fleet bring-up: `python3 -m e2e up`)
    BINARIES = {'Linux x86_64': 'pb-linux-amd64', 'Linux aarch64': 'pb-linux-arm64'}
    # pb needs the user's systemd manager: lingering keeps it up for an ssh-only login (no-op without sudo)
    PREP = ('export PATH=$HOME/.local/bin:$PATH; if [ "$(uname)" = Linux ]; then export XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}; '
            'if sudo -n true 2>/dev/null; then sudo -n loginctl enable-linger "$(id -un)"; sudo -n systemctl start "user@$(id -u).service"; fi; fi; ')
    UNINSTALL = 'if [ -x "$HOME/.local/bin/pb" ]; then pb uninstall --confirmation "UNINSTALL PAPERBOAT" --hostname "$(hostname)" --json; fi'

    def install(self, release):
        """release: {'version': V, 'build': DIR}: the build's binary for this host is staged and `pb install --json` runs.
        (The public one-liner is the container driver's path.) A previous pb is uninstalled first."""
        if not release.get('build'):
            setup_fail(f'{self.os} pool devices install the build under test: give release["build"]')
        uname = self.sh('uname -sm', timeout=45)
        binary = self.BINARIES.get(uname.stdout.strip())
        if uname.code or not binary:
            setup_fail(f'no {self.os} build for {uname.stdout.strip()!r} on {self.id}')
        path = Path(release['build']) / binary
        if not path.is_file():
            setup_fail(f'build file missing: {path}')
        started = time.monotonic()
        staged = subprocess.run(['bash', '-c', '. "$1/stage_binary.sh" && stage_binary "$2" "$3" /tmp/pb-new', '_',
                                 str(HARNESS), str(path), self.host.alias], capture_output=True, text=True, timeout=1200,
                                stdin=subprocess.DEVNULL, check=False)
        if staged.returncode:
            result = Result(staged.returncode, staged.stdout, staged.stderr, time.monotonic() - started, f'stage {binary}')
            self._log(result)
            return result
        old = self.sh(self.PREP + self.UNINSTALL, timeout=300)
        if old.code:
            return old
        done = self.sh(self.PREP + '/tmp/pb-new install --json; rc=$?; rm -f /tmp/pb-new; exit $rc', timeout=900)
        if done.code == 0 and last_object(done.stdout).get('ok') is not True:
            done.code = 1
        if done.code == 0:
            check = self.sh(self.PREP + 'pb version --json', timeout=60)
            if check.code or release['version'] not in check.stdout:
                return Result(1, check.stdout, f'installed pb is not {release["version"]}', check.seconds, check.command)
        return done

    def pair(self, name, token):
        """The token goes over stdin into a 0600 file that is removed after the pair; never argv or logs."""
        wrote = self.sh('umask 077; cat > "$HOME/.pb-tok"', timeout=60, input=token)
        if wrote.code:
            return wrote
        done = self.sh(self.PREP + 'trap \'rm -f "$HOME/.pb-tok"\' EXIT; pb pair --name ' + shlex.quote(name)
                       + ' --enrollment-token-file "$HOME/.pb-tok" --json', timeout=600)
        ids = MACHINE_ID.findall(done.stdout + done.stderr)
        if done.code == 0 and ids:
            self.name, self.machine_id = name, ids[0]
        elif done.code == 0:
            done.code = 1
        return done

    def healthy(self):
        """(healthy?, short reason) from `pb doctor --json`."""
        out = self.sh(self.PREP + 'pb doctor --json || true', timeout=120)
        found = re.search(r'"overall":\s*"(\w+)"', out.stdout)
        return bool(found and found.group(1) == 'healthy'), 'doctor: ' + (found.group(1) if found else 'no answer')

    def unpair(self):
        """Uninstalls pb here (that also ends this machine's enrollment); the record is revoked by id by the bring-up."""
        return self.sh(self.PREP + self.UNINSTALL, timeout=300)

    def second_user(self):
        login = self.entry.get('second_os_user')
        if not login:
            not_run(f'device {self.id} has no second_os_user in the lab')
        return SecondUser(self, login)

    def cleanup(self):
        """Removes what this run's tests made. Raises with whatever it could not remove."""
        for proc in self._procs:
            proc.kill()
        self._procs = []
        left = []
        for directory in self._servers:
            if self.sh(f'kill "$(cat {shlex.quote(directory)}/pid)" 2>/dev/null || true').code:
                left.append(f'fixture server in {directory}')
        self._servers = []
        if self._workdir:
            if self.sh('rm -rf -- ' + shlex.quote(self._workdir)).code:
                left.append(self._workdir)
            self._workdir = None
        if left:
            raise AssertionError(f'LEFT BEHIND on {self.id}: {left}')


class SecondUser(LinuxDevice):
    """The same host as a second, unprivileged OS account (the lab's second_os_user, which already exists): every command
    runs through `sudo -n -H -u LOGIN`, with that user's own pb profile. pb is the first user's binary by absolute path
    (lab: second_pb overrides)."""

    def __init__(self, owner, login):
        if not LOGIN.fullmatch(login):
            setup_fail(f'bad second_os_user {login!r}')
        super().__init__({**owner.entry, 'id': f'{owner.id}:{login}', 'name': ''}, owner.host, lambda device, result: None)
        self._log = owner._log
        self.login, self.os = login, owner.os
        found = owner.entry.get('second_pb') or owner.sh('readlink -f "$HOME/.local/bin/pb" 2>/dev/null || command -v pb').stdout.strip()
        self.pb_path = shlex.quote(found or 'pb')

    def remote(self, script, env=None):
        exports = ''.join(f'export {key}={shlex.quote(str(value))}; ' for key, value in (env or {}).items())
        return f'sudo -n -H -u {self.login} bash -lc ' + shlex.quote('cd; ' + exports + script)

    def second_user(self):
        not_run('a second user has no second user')
