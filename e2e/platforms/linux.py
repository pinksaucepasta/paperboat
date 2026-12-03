"""A real Linux host with systemd over ssh (a linuxpool runner): pb installed and run the way a user runs it."""
import json
import os
from pathlib import Path
import re
import secrets
import shlex
import subprocess
import time

from e2e.core import config, verdict as V
from e2e.platforms import pblogs
from e2e.platforms.base import LIMIT, MACHINE_ID, NAME, PosixDevice, Result
from e2e.platforms.ssh import SshProc

HTTP_SERVER = ('import http.server as h\n'
               'class H(h.BaseHTTPRequestHandler):\n'
               '    protocol_version = "HTTP/1.1"\n'
               '    def reply(s):\n'
               '        n = int(s.headers.get("Content-Length") or 0)\n'
               '        while n > 0:\n'
               '            c = s.rfile.read(min(n, 65536))\n'
               '            if not c: break\n'
               '            n -= len(c)\n'
               '        b = open("body", "rb").read(); s.send_response(200)\n'
               '        s.send_header("Content-Type", "text/plain"); s.send_header("Content-Length", str(len(b))); s.end_headers()\n'
               '        if s.command != "HEAD": s.wfile.write(b)\n'
               '    do_GET = do_POST = do_HEAD = reply\n'
               '    def log_message(s, *a): pass\n'
               'class S(h.ThreadingHTTPServer):\n'
               '    def server_bind(s):  # the default looks 127.0.0.1 up by name: 30 s or more on a macOS runner\n'
               '        h.socketserver.TCPServer.server_bind(s); s.server_name, s.server_port = "127.0.0.1", s.socket.getsockname()[1]\n'
               'server = S(("127.0.0.1", 0), H)\n'
               'open("port.tmp", "w").write(str(server.server_port) + "\\n")\n'
               'import os; os.replace("port.tmp", "port"); server.serve_forever()\n')


def stage(source, alias, destination, options=()):
    """Compressed, cached, retried transfer of one build to a host (tools/device-smoke/stage_binary.sh)."""
    source = Path(source)
    if not source.is_file():
        raise V.SetupError(f'build file missing: {source}')
    # options (a Modal sandbox's `-F` file): the script calls a bare `ssh`, so it is wrapped to carry them
    wrapper = 'ssh() { command ssh $PBE2E_SSH_OPTS "$@"; }; '
    done = subprocess.run(['bash', '-c', wrapper + '. "$1/stage_binary.sh" && stage_binary "$2" "$3" "$4"', '_',
                           str(config.DEVICE_SMOKE), str(source), alias, destination],
                          capture_output=True, text=True, timeout=1200, stdin=subprocess.DEVNULL, check=False,
                          env=dict(os.environ, PBE2E_SSH_OPTS=' '.join(options)))
    if done.returncode:
        raise V.SetupError(f'could not copy {source.name} to {alias}: {done.stderr[-800:]}')


def manifest_version(manifest):
    return json.loads(Path(manifest).read_text())['version']


class LinuxDevice(PosixDevice):
    os = 'linux'
    BINARIES = {'Linux x86_64': 'pb-linux-amd64', 'Linux aarch64': 'pb-linux-arm64'}
    # pb needs the user's systemd manager: lingering keeps it up for an ssh-only login
    PREP = ('export PATH="$HOME/.local/bin:$PATH"; export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}"; ')
    LINGER = ('sudo -n loginctl enable-linger "$(id -un)" && sudo -n systemctl start "user@$(id -u).service"')
    pb_path = '"$HOME/.local/bin/pb"'

    def __init__(self, label, platform, host, log=lambda result: None):
        super().__init__(label, platform, log)
        self.host = host

    # ---- transport
    def _remote(self, script, env=None):
        """(remote command, stdin prefix). env values travel on stdin: they may be secrets."""
        if not env:
            return 'bash -c ' + shlex.quote(self.PREP + script), b''
        if not all(key.replace('_', 'a').isalnum() for key in env):
            raise ValueError(f'bad environment names: {sorted(env)}')
        exports = ''.join(f'export {key}={shlex.quote(str(value))}\n' for key, value in env.items()).encode()
        body = self.PREP + f'eval "$(head -c {len(exports)})"\n' + script
        return 'bash -c ' + shlex.quote(body), exports

    def sh(self, script, timeout=60, input=None, env=None):
        command, prefix = self._remote(script, env)
        data = input.encode() if isinstance(input, str) else input
        if prefix:
            data = prefix + (data or b'')
        result = self.host.run(command, timeout=timeout, input=data)
        result.command = script
        self._log(result)
        if result.code == 255 and not self.host.probe():
            raise V.CheckFailed(f'{self.label} stopped answering during: {script[:500]}\n{result.stderr[-1500:]}')
        return result

    def spawn_pb(self, *args, pty=False):
        script = self.pb_path + ''.join(' ' + shlex.quote(str(arg)) for arg in args)
        prefix = 'export TERM=xterm; ' if pty else ''
        command, _ = self._remote(prefix + 'exec ' + script)
        proc = SshProc(self.host.argv(command, tty=pty), 'pb' + ''.join(f' {arg}' for arg in args), self._log)
        self._procs.append(proc)
        return proc

    # ---- fixture web server
    def serve_http(self, body):
        directory = self.sh('mktemp -d ' + shlex.quote(self.workdir + '/http.XXXXXX')).ok().stdout.strip()
        self.write(directory + '/body', body.encode() if isinstance(body, str) else body)
        self.write(directory + '/server.py', HTTP_SERVER.encode())
        out = self.sh(f'cd {shlex.quote(directory)} && (nohup python3 server.py >server.log 2>&1 </dev/null & echo $! >pid); '
                      'for i in $(seq 150); do [ -s port ] && break; kill -0 "$(cat pid)" 2>/dev/null || break; sleep 0.2; done; '
                      'cat port 2>/dev/null || { cat server.log; command -v python3; ps -o pid,stat,command -p "$(cat pid)" 2>&1; }',
                      timeout=60)
        lines = out.stdout.strip().splitlines()
        if not lines or not lines[-1].isdigit():
            raise V.SetupError(f'the fixture web server did not start on {self.label}: {out.output[-800:]}')
        self._servers[int(lines[-1])] = directory
        return int(lines[-1])

    def stop_http(self, port):
        directory = self._servers.pop(port)
        self.sh(f'p=$(cat {shlex.quote(directory)}/pid); kill "$p" 2>/dev/null; '
                'for i in $(seq 50); do kill -0 "$p" 2>/dev/null || exit 0; sleep 0.1; done; kill -9 "$p"').ok()

    # ---- lifecycle
    def binary_for_host(self, manifest):
        uname = self.sh('uname -sm', timeout=60)
        binary = self.BINARIES.get(uname.stdout.strip())
        if uname.code or not binary:
            raise V.SetupError(f'no build for {uname.stdout.strip()!r} on {self.label}')
        return Path(manifest).parent / binary

    def prepare_service_manager(self):
        done = self.sh(self.LINGER, timeout=90)
        if done.code:
            raise V.SetupError(f'no user systemd manager on {self.label}: {done.output[-500:]}')

    def stage_build(self, manifest, destination='/tmp/pb-new'):
        """The build under test as a file on the device, not installed."""
        stage(self.binary_for_host(manifest), self.host.alias, destination, self.host.options)
        return destination

    def install_build(self, manifest):
        staged = self.stage_build(manifest, f'/tmp/pb-new-{secrets.token_hex(3)}')
        self.prepare_service_manager()
        done = self.sh(f'{staged} install --json; rc=$?; rm -f {staged}; exit $rc', timeout=900)
        if done.code == 0:
            version = manifest_version(manifest)
            check = self.pb('version', '--json', timeout=120)
            if check.code or version not in check.stdout:
                return Result(1, check.stdout, f'installed pb is not {version}: {check.stderr}', check.seconds,
                              check.command)
            self.installed()
        return done

    def install_published(self, url, options='', environment=None):
        """`curl -fsSL URL | sh`, the published one-liner, as this host's user."""
        self.prepare_service_manager()
        done = self.piped_installer(url, options, environment)
        if done.code == 0:
            self.installed()
        return done

    def pair(self, name, token, timeout=600):
        """The token goes over stdin into a 0600 file that is removed after the pair; never argv or logs."""
        if not NAME.fullmatch(name):
            raise ValueError(f'bad machine name {name!r}')
        token_file = f'"$HOME/.pb-e2e-token-{secrets.token_hex(3)}"'
        self.sh(f'umask 077; cat > {token_file}', timeout=60, input=token).ok()
        done = self.sh(f'f={token_file}; trap \'rm -f "$f"\' EXIT; {self.pb_path} pair --name {name} '
                       '--enrollment-token-file "$f" --json', timeout=timeout)
        if done.code == 0:
            self.name = name
            ids = MACHINE_ID.findall(done.output)
            if ids:
                self.machine_id = ids[0]
        return done

    # ---- switched off
    # Never stop the machine guard's deny unit: systemd-user-sessions requires it, so stopping it also stops user
    # sessions, which writes /run/nologin and locks every non-root login (including the harness) out of the host. It
    # is a oneshot firewall rule with no process; a switched-off machine loses nothing by keeping it.
    KEEP = 'paperboat-machineguard-deny.service'
    UNITS = ('systemctl --user list-units "paperboat*" --state=active,activating,reloading,deactivating --no-legend --plain '
             '2>/dev/null | awk \'{print "user " $1}\'; '
             'sudo -n systemctl list-units "paperboat*" --state=active,activating,reloading,deactivating --no-legend --plain '
             '| awk \'$1 != "paperboat-machineguard-deny.service" {print "system " $1}\'')
    # this host's own processes: pb inside containers on the same runner is not this machine
    PROCESSES = ('mine=$(readlink /proc/self/ns/pid); for p in $(pgrep "^(pb$|paperboat)" 2>/dev/null); do '
                 '[ "$(sudo -n readlink /proc/$p/ns/pid 2>/dev/null)" = "$mine" ] && '
                 'echo "process $p $(ps -o args= -p $p | cut -c1-160)"; done; true')

    def _services(self):
        out = self.sh(self.UNITS, timeout=90).ok().stdout
        return [line.strip() for line in out.splitlines() if line.strip()]

    def running(self):
        return self._services() + [line for line in self.sh(self.PROCESSES, timeout=90).ok().stdout.splitlines() if line]

    def _units(self, services):
        """[(systemctl, journalctl, [unit])] per scope of the recorded services."""
        for scope, control, journal in (('user', 'systemctl --user', 'journalctl --user'),
                                        ('system', 'sudo -n systemctl', 'sudo -n journalctl')):
            units = [shlex.quote(entry.split()[1]) for entry in services if entry.startswith(scope + ' ')]
            if units:
                yield control, journal, units

    def _stop_services(self, services):
        for control, _, units in self._units(services):
            self.sh(f'{control} stop ' + ' '.join(units), timeout=180).ok()

    def _start_services(self, services):
        since = self.sh('date +%s', timeout=60).stdout.strip() or '0'
        for control, journal, units in self._units(services):
            result = self.sh(f'{control} start ' + ' '.join(units), timeout=180)
            if result.code:
                # the units systemctl names, and any not active right now, with their own account of why
                named = ' '.join(shlex.quote(unit) for unit in re.findall(r'paperboat[A-Za-z0-9@._-]*\.service', result.output))
                self._start_failed(result, f'for u in {named} {" ".join(units)}; do '
                                   f'{control} is-active "$u" >/dev/null 2>&1 && case " {named} " in *" $u "*) ;; *) continue;; esac; '
                                   f'echo "=== $u"; {control} status --no-pager -l "$u" 2>&1 | head -n 40; '
                                   f'{journal} -u "$u" --since=@{since} --no-pager -o short-iso 2>&1 | tail -n 150; done; true')

    def _not_started(self, services):
        active = set(self._services())
        return [entry for entry in services if entry not in active]

    def _kill_processes(self):
        self.sh('mine=$(readlink /proc/self/ns/pid); for p in $(pgrep "^(pb$|paperboat)" 2>/dev/null); do '
                '[ "$(sudo -n readlink /proc/$p/ns/pid 2>/dev/null)" = "$mine" ] && sudo -n kill -9 "$p"; done; true',
                timeout=90).ok()

    # hostd is a system unit of its own, one per user and generation; paperboatd.service (the daemon) is the user's
    HOSTD = ('echo "uid=$(id -u)"; units=$(systemctl list-units --type=service --all --no-legend --plain '
             '"paperboat-hostd-u$(id -u)-*.service") || exit 1; for u in $(printf "%s\\n" "$units" | awk \'{print $1}\'); do '
             'systemctl show "$u" -p Id -p ActiveState -p SubState -p MainPID | tr "\\n" " "; echo; done')

    def hostd_state(self):
        out = self.sh(self.HOSTD, timeout=60).ok().stdout
        units = [dict(word.split('=', 1) for word in line.split() if '=' in word)
                 for line in out.splitlines() if line.startswith(('Id=', 'ActiveState=', 'MainPID=', 'SubState='))]
        live = [int(u.get('MainPID') or 0) for u in units
                if u.get('ActiveState') == 'active' and u.get('SubState') == 'running']
        said = '; '.join(f'{u.get("Id")} {u.get("ActiveState")}/{u.get("SubState")} MainPID={u.get("MainPID")}' for u in units)
        return {'pid': next((pid for pid in live if pid > 0), 0), 'detail': said or 'no paperboat-hostd unit is loaded'}

    def service_manager_state(self):
        """What systemd says about the daemon: dict with ActiveState, SubState, MainPID, FragmentPath."""
        out = self.sh('systemctl --user show paperboatd.service -p ActiveState -p SubState -p MainPID -p FragmentPath '
                      '-p UnitFileState', timeout=60).ok().stdout
        return dict(line.split('=', 1) for line in out.splitlines() if '=' in line)

    # ---- evidence
    @staticmethod
    def unit_journal_commands(since):
        """(system, user): every line of Paperboat's own services, system units (hostd, carrier, ...) and the user's
        daemon, unfiltered: a keyword filter drops the lines that say why something failed."""
        options = f'{since} -u "paperboat*" --no-pager -o short-iso'
        return f'sudo -n journalctl {options}', f'journalctl --user {options}'

    @classmethod
    def unit_journals(cls, since):
        system, user = cls.unit_journal_commands(since)
        return (f'echo "== system units"; {system} 2>&1 | tail -c {LIMIT}; echo "== user units"; {user} 2>&1 | '
                f'tail -c {LIMIT}; true')

    # a user unit of another account (a throwaway user's daemon) is in neither journal above
    @staticmethod
    def other_accounts_journals(since):
        return f'''found=
for home in /home/*; do
  who=${{home#/home/}}
  [ "$who" = "$(id -un)" ] && continue
  sudo -n test -d "$home/.local/state/paperboat" || sudo -n test -d "$home/.config/paperboat" || continue
  uid=$(id -u "$who") || continue
  found=1; echo "== $who (uid $uid)"
  sudo -n journalctl {since} --no-pager -o short-iso _UID="$uid" | tail -c 400000
  [ "${{PIPESTATUS[0]}}" = 0 ] || echo "NOT COLLECTED: the journal of $who"
done
[ -n "$found" ] || echo "no other account has pb state"'''

    def removal_streams(self, since):
        window = f'--since=@{int(since)}'
        system, user = self.unit_journal_commands(window)

        def plain(script, seconds):
            return self.sh(script, timeout=seconds)
        return {'system-units': pblogs.posix_stream(plain, system),
                'user-units': pblogs.posix_stream(plain, user),
                'other-accounts-units': pblogs.posix_stream(plain, self.other_accounts_journals(window)),
                **pblogs.posix_file_streams(lambda script, seconds: plain(pblogs.as_root(script), seconds))}

    def collect(self, directory, since):
        window = f'--since=@{int(since)}'
        self._collect(directory, {
            'journal-user': f'journalctl --user {window} --no-pager -o short-iso 2>&1 | grep -iE "paperboat|pb\\b|hostd|carrier" | tail -c {LIMIT}; true',
            'journal-system': f'sudo -n journalctl {window} --no-pager -o short-iso 2>&1 | grep -iE "paperboat|pb\\b|hostd|carrier|session-owner|sshd" | tail -c {LIMIT}; true',
            'paperboat-units': self.unit_journals(window),
            'logs': pblogs.as_root(pblogs.log_files_script()),
            'renewal-state': pblogs.as_root(pblogs.renewal_state_script()),
            'service': 'pb service status --json 2>&1; systemctl --user list-units "paperboat*" --all --no-pager 2>&1; '
                       'sudo -n systemctl list-units "paperboat*" --all --no-pager 2>&1; true',
            'doctor': 'timeout 90 pb doctor --json 2>&1; true',
            'diagnostics': pblogs.as_root(pblogs.diagnostics_script()),
            'processes': 'ps -eo pid,ppid,user,lstart,args | grep -iE "paperboat|[ /]pb( |$)" | grep -v grep; ss -ltnp 2>/dev/null | head -40; true',
        })

    # ---- cleanliness
    find = 'sudo -n find'  # some leftover directories are root's

    # Host processes only: pb inside containers on the same runner is not an install on this host.
    LEFTOVERS = r'''
for p in "$HOME/.local/bin/pb" /usr/local/bin/pb /usr/bin/pb; do [ -e "$p" ] && echo "binary $p"; done
for d in "$HOME/.config/paperboat" "$HOME/.local/state/paperboat" "$HOME/.local/share/paperboat" /var/lib/paperboat /etc/paperboat /usr/lib/paperboat /usr/local/lib/paperboat /opt/paperboat /etc/profile.d/paperboat-env.sh /etc/systemd/system.conf.d/paperboat-env.conf /etc/fish/conf.d/paperboat-env.fish; do
  sudo -n test -e "$d" && echo "state $d"; done
# the recipe ENV hook also edits shared files; a line or block of it left there is a leftover
for f in /etc/environment /etc/bash.bashrc /etc/bashrc /etc/zshenv /etc/zsh/zshenv; do sudo -n grep -qiE "paperboat-env-hook|paperboat recipe ENV" "$f" 2>/dev/null && echo "state $f (recipe ENV hook)"; done
for f in "$HOME"/.config/systemd/user/paperboat* /etc/systemd/system/paperboat*; do [ -e "$f" ] && echo "unit $f"; done
mine=$(readlink /proc/self/ns/pid)
for p in $(pgrep '^(pb$|paperboat)' 2>/dev/null); do
  ns=$(sudo -n readlink /proc/$p/ns/pid 2>/dev/null) || continue
  [ "$ns" = "$mine" ] && echo "process $p $(ps -o comm= -p $p)"; done
true
'''

    def leftovers(self):
        out = self.sh(self.LEFTOVERS, timeout=90)
        if out.code:
            raise V.SetupError(f'cannot inspect {self.label}: {out.output[-500:]}')
        return self.without_plain_logs([line for line in out.stdout.splitlines() if line.strip()])

    def uninstall(self):
        return self.sh('if [ -x "$HOME/.local/bin/pb" ]; then "$HOME/.local/bin/pb" uninstall --confirmation "UNINSTALL PAPERBOAT" '
                       '--hostname "$(hostname)" --json; fi', timeout=600)

    PURGE = r'''
for u in $(systemctl --user list-unit-files 'paperboat*' --no-legend 2>/dev/null | awk '{print $1}'); do systemctl --user disable --now "$u"; done
# the deny unit is disabled but never stopped: stopping it locks every non-root login out of the host (see KEEP)
for u in $(sudo -n systemctl list-unit-files 'paperboat*' --no-legend 2>/dev/null | awk '{print $1}'); do
  if [ "$u" = paperboat-machineguard-deny.service ]; then sudo -n systemctl disable "$u"; else sudo -n systemctl disable --now "$u"; fi; done
rm -f "$HOME"/.config/systemd/user/paperboat*; sudo -n rm -f /etc/systemd/system/paperboat*
systemctl --user daemon-reload 2>/dev/null; sudo -n systemctl daemon-reload
rm -f "$HOME/.local/bin/pb"; sudo -n rm -f /usr/local/bin/pb
sudo -n rm -rf "$HOME/.config/paperboat" "$HOME/.local/state/paperboat" "$HOME/.local/share/paperboat" /var/lib/paperboat /etc/paperboat /usr/lib/paperboat /usr/local/lib/paperboat /opt/paperboat
sudo -n rm -f /etc/profile.d/paperboat-env.sh /etc/systemd/system.conf.d/paperboat-env.conf /etc/fish/conf.d/paperboat-env.fish
rm -f "$HOME"/.pb-e2e-token-* /tmp/pb-new-*
true
'''

    def purge(self):
        """Remove what an earlier, finished lane left on a runner nobody holds. Not how a user uninstalls."""
        self.sh(self.PURGE, timeout=180).ok()

    def cleanup(self):
        """Processes, fixture servers, workdir, then pb through `pb uninstall`. Raises with what stayed behind."""
        left = self._kill_procs()
        try:
            self.come_online()  # pb uninstall is asked of a machine that is on
        except Exception as problem:
            left.append(f'bringing the machine back online: {problem}')
            self._offline = None
        for port in list(self._servers):
            try:
                self.stop_http(port)
            except Exception as problem:
                left.append(f'fixture server on port {port}: {problem}')
        try:
            self.remove_workdir()
        except Exception as problem:
            left.append(f'workdir: {problem}')
        removed = self.uninstall()
        if removed.code:
            left.append(f'pb uninstall exited {removed.code}: {removed.output[-400:]}')
        remaining = self.settle_leftovers()
        if remaining:
            # the runner goes back clean whatever pb left; the report still names it
            self.purge()
            left.append(f'after pb uninstall (purged by the harness): {remaining}; still there: {self.leftovers()}')
        if left:
            raise AssertionError(f'LEFT BEHIND on {self.label}: ' + '; '.join(left))

    def remaining_after_uninstall(self, sessions=0):
        self.wait_after_uninstall()
        return [item for item in self.leftovers() if not self.expected_after_uninstall(item)]

    def settle_leftovers(self, timeout=60):
        deadline = time.monotonic() + timeout
        while True:
            remaining = [item for item in self.leftovers() if not self.expected_after_uninstall(item)]
            if not remaining or time.monotonic() >= deadline:
                return remaining
            time.sleep(3)

    def expected_after_uninstall(self, item):
        """What `pb uninstall` is documented to keep. Everything else it leaves is reported."""
        return False
