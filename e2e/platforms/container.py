"""pb in a plain container: a stock distro image on a lab Linux host, installed with the normal curl one-liner.

No image of ours, no systemd, root as in `docker run -it ubuntu`. The only things added are what a user needs to run
the one-liner (curl and ca-certificates). Everything pb does after that is the product's own behaviour: on a machine
without systemd it says to run `pb daemon --foreground`, which enrolls from PAPERBOAT_ENROLLMENT_CREDENTIAL on its
first start, so that is how this driver pairs. No python3, ssh client or process tools are assumed or installed.
"""
import re
import secrets
import shlex
import time

from e2e.core.outcome import setup_fail
from e2e.core.wait import wait_until
from e2e.platforms.base import PosixDevice, Result
from e2e.platforms.linux import SshProc
from e2e.platforms.ssh import SshHost

IMAGE = re.compile(r'[a-z0-9][a-z0-9._/-]*(:[A-Za-z0-9._-]+)?(@sha256:[0-9a-f]{64})?')
NAME = re.compile(r'[a-z0-9][a-z0-9-]{0,62}')
USER = re.compile(r'[a-z_][a-z0-9_-]{0,30}')
ENV_KEY = re.compile(r'[A-Za-z_][A-Za-z0-9_]*')
VERSION = re.compile(r'20[0-9]{2}\.[0-9]{2}\.[0-9]{2}\.[0-9]+')
URL = re.compile(r'https://[A-Za-z0-9._~/%:?=&-]+')

# Inside the container. The path contains "paperboat" so the log collector picks it up.
LOG_DIR = '/var/log/paperboat-e2e'
DAEMON_LOG = LOG_DIR + '/daemon.log'
DAEMON_PID = LOG_DIR + '/daemon.pid'
DAEMON_EXIT = LOG_DIR + '/daemon.exit'
# Made by `pb daemon --foreground` once the machine is enrolled and the session owner serves.
HOSTD_SOCKET = '/run/paperboat-hostd/hostd.sock'

# Every stock Debian and Ubuntu image has perl-base, which can serve the fixture; most have no python3.
HTTP_SERVER = r'''
use strict; use IO::Socket::INET;
my ($bodyfile, $portfile) = @ARGV;
open my $in, '<:raw', $bodyfile or die "body: $!"; local $/; my $body = <$in>; $/ = "\n";
my $server = IO::Socket::INET->new(LocalAddr => '127.0.0.1', LocalPort => 0, Listen => 64, ReuseAddr => 1) or die "listen: $!";
open my $out, '>', "$portfile.tmp" or die "port: $!"; print $out $server->sockport; close $out;
rename "$portfile.tmp", $portfile or die "port: $!";
$SIG{CHLD} = 'IGNORE'; $SIG{PIPE} = 'IGNORE';
while (1) {
  my $client = $server->accept or next;
  my $pid = fork;
  if (!defined $pid) { close $client; next }
  if ($pid) { close $client; next }
  my $length = 0;
  while (defined(my $line = <$client>)) {
    $length = $1 if $line =~ /^content-length:\s*(\d+)/i;
    last if $line =~ /^\r?\n$/;
  }
  my $left = $length;
  while ($left > 0) { my $got = read($client, my $chunk, $left > 65536 ? 65536 : $left); last unless $got; $left -= $got }
  print $client "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: ", length($body), "\r\nConnection: close\r\n\r\n", $body;
  close $client; exit 0;
}
'''


class ContainerProc(SshProc):
    """A long-running command in the container, held over `ssh host docker exec`."""

    def __init__(self, device, argv, pidfile, command, log):
        super().__init__(argv, command, log)
        self.device, self.pidfile = device, pidfile

    def kill(self):
        # Killing the local ssh leaves the process running in the container, so kill it there by its own pid.
        if self.process.poll() is None:
            self.device.sh(kill_script(self.pidfile), timeout=30)
        super().kill()


def kill_script(pidfile):
    """TERM, up to 5 s to leave, then KILL. Succeeds when the process is gone."""
    return (f'p=$(cat {shlex.quote(pidfile)} 2>/dev/null) || exit 0; kill "$p" 2>/dev/null || exit 0; i=0; '
            'while kill -0 "$p" 2>/dev/null && [ "$i" -lt 50 ]; do sleep 0.1; i=$((i+1)); done; '
            'kill -9 "$p" 2>/dev/null; i=0; while kill -0 "$p" 2>/dev/null && [ "$i" -lt 50 ]; do sleep 0.1; i=$((i+1)); done; '
            '! kill -0 "$p" 2>/dev/null')


class Container(PosixDevice):
    os = 'container'

    def __init__(self, id, host, image, user=None, installer_url=None, server=None, extra_packages=(),
                 docker=('sudo', '-n', 'docker'), attach=None, name='', log=lambda device, result: None):
        """host: SshHost of a lab Linux device. user None is root, the stock image's own user.

        attach names a container that fleet bring-up already installed and paired as `name`; cleanup() then removes
        only what the test made. A container this object created is removed by cleanup().

        extra_packages is for a recorded workaround only (for example to look past an install bug on a second
        device); a lane that sets it must say so in its report, because a stock image does not have them.
        """
        if not IMAGE.fullmatch(image) or (user is not None and not USER.fullmatch(user)):
            raise ValueError(f'bad container image or user: {image!r} {user!r}')
        if not all(re.fullmatch(r'[a-z0-9][a-z0-9.+-]*', package) for package in extra_packages):
            raise ValueError(f'bad package name in {extra_packages!r}')
        self.id, self.host, self.image, self.user = id, host, image, user
        self.installer_url, self.server, self.extra_packages = installer_url, server, tuple(extra_packages)
        self.docker = ' '.join(shlex.quote(part) for part in docker)
        slug = re.sub(r'[^a-z0-9]+', '-', id.lower()).strip('-')[:30] or 'ct'
        if attach is not None and not NAME.fullmatch(attach):
            raise ValueError(f'bad container name {attach!r}')
        self.container = attach or f'pbe2e-{slug}-{secrets.token_hex(3)}'
        self.home = '/root' if user is None else f'/home/{user}'
        self.owned = False  # this object ran the container, so cleanup() removes it
        self.running = attach is not None
        self.name = name
        self._log = lambda result: log(self.id, result)
        self._procs, self._servers = [], []

    @classmethod
    def from_lab(cls, entry, host_entry, log=lambda device, result: None):
        """A lab device: id, platform, host (the id of a linux device in the same lane), image; after fleet bring-up
        also container and name."""
        device = cls(entry['id'], SshHost(host_entry['ssh']), entry['image'], user=entry.get('user'),
                     installer_url=entry.get('installer_url'), server=entry.get('server'),
                     attach=entry.get('container'), name=entry.get('name', ''), log=log)
        device.pb_path = entry.get('pb', 'pb')
        return device

    # ---- transport
    def _docker(self, arguments, timeout=60, input=None):
        return self.host.run(f'{self.docker} {arguments}', timeout=timeout, input=input)

    def _exec_flags(self, root):
        user = None if root else self.user
        home = '/root' if user is None else self.home
        flags = f'-e HOME={shlex.quote(home)}'
        return flags if user is None else f'-u {shlex.quote(user)} {flags}'

    def _prelude(self):
        # Where install.sh puts pb. A `docker exec` shell has no login profile that would add it.
        return 'PATH="$HOME/.local/bin:$PATH"; export PATH\n'

    def probe(self):
        if not self.running:
            return self.host.probe()
        return 'pb-probe-ok' in self._docker(f'exec {self.container} echo pb-probe-ok', timeout=30).stdout

    def sh(self, script, timeout=60, input=None, env=None, root=False):
        """env values travel on stdin, never on a command line (they may be secrets)."""
        body = self._prelude() + script
        data = input.encode() if isinstance(input, str) else input
        if env:
            if not all(ENV_KEY.fullmatch(key) for key in env):
                raise ValueError(f'bad environment names: {sorted(env)}')
            exports = ''.join(f'export {key}={shlex.quote(str(value))}\n' for key, value in env.items()).encode()
            body = f'eval "$(head -c {len(exports)})"\n' + body
            data = exports + (data or b'')
        interactive = '-i ' if data is not None else ''
        # `timeout` inside the container: killing the ssh client alone would leave the command running.
        command = (f'exec {interactive}{self._exec_flags(root)} {self.container} '
                   f'timeout -k 5 {int(timeout)} sh -c {shlex.quote(body)}')
        result = self._docker(command, timeout=timeout + 20, input=data)
        result.command = script
        self._log(result)
        if result.code == 255 and not self.probe():
            raise AssertionError(f'container {self.container} on {self.host.alias} stopped answering during: {script}\n'
                                 f'{result.stderr[-2000:]}')
        return result

    def spawn_pb(self, *args, pty=False):
        pidfile = f'/tmp/pbe2e-proc-{secrets.token_hex(4)}.pid'
        arguments = ''.join(' ' + shlex.quote(str(arg)) for arg in args)
        command = 'pb' + arguments
        inner = f'{self._prelude()}echo $$ > {pidfile}\nexec {shlex.quote(self.pb_path)}{arguments}'
        flags = '-it' if pty else '-i'
        remote = f'{self.docker} exec {flags} {self._exec_flags(False)} {self.container} sh -c {shlex.quote(inner)}'
        # A pty is docker's, over ssh's own (-tt), so the image needs no tool to make one.
        process = ContainerProc(self, self.host.argv(remote, tty=pty), pidfile, command, self._log)
        self._procs.append(process)
        return process

    # ---- lifecycle
    def create(self):
        """A fresh stock container with an init, as `docker run --init`. Nothing here involves pb."""
        info = self.host.run(f'{self.docker} info --format {{{{.ServerVersion}}}}', timeout=60)
        if info.code:
            setup_fail(f'docker is not usable on {self.host.alias} (exit {info.code}): {(info.stderr or info.stdout)[-500:]}')
        # The main process follows the daemon log, so `docker logs` holds what pb daemon printed.
        main = f'mkdir -p {LOG_DIR} && : >> {DAEMON_LOG} && exec tail -n +1 -F {DAEMON_LOG}'
        self.owned = True  # before the run: cleanup must remove a half-made container
        run = self._docker(f'run -d --init --name {self.container} --hostname {self.container} --label pbe2e=1 '
                           f'{shlex.quote(self.image)} sh -c {shlex.quote(main)}', timeout=600)
        if run.code:
            setup_fail(f'stock container {self.image} did not start on {self.host.alias}: {run.stderr[-800:]}')
        self.running = True

    def prepare(self):
        """What a user types in a fresh Debian or Ubuntu container before the one-liner can run."""
        packages = ' '.join(('curl', 'ca-certificates', *self.extra_packages))
        script = ('command -v apt-get >/dev/null || { echo "only Debian and Ubuntu images are supported" >&2; exit 3; }; '
                  'export DEBIAN_FRONTEND=noninteractive; apt-get -qq update && '
                  f'apt-get -qq install -y --no-install-recommends {packages} >/dev/null')
        if self.user is not None:
            script += f' && {{ id -u {self.user} >/dev/null 2>&1 || useradd -m -s /bin/bash {self.user}; }}'
        done = self.sh(script, timeout=600, root=True)
        if done.code:
            setup_fail(f'could not prepare stock {self.image} (apt, before pb): exit {done.code} {done.stderr[-800:]}')

    def install(self, release):
        """`curl -fsSL <installer> | sh -s -- --no-setup`: the published one-liner, install only (pair() adds it)."""
        url = release.get('url') or self.installer_url
        version = release.get('version')
        if not url or not URL.fullmatch(url):
            setup_fail(f'the lab gives no https installer URL for the container (got {url!r})')
        if version and not VERSION.fullmatch(version):
            raise ValueError(f'bad release version {version!r}')
        if not self.running:
            self.create()
            self.prepare()
        options = '--no-setup' + (f' --version {version}' if version else '')
        # The pipe's status is sh's; a failed download leaves sh with nothing to do, so check the result too.
        result = self.sh(f'curl -fsSL {shlex.quote(url)} | sh -s -- {options}', timeout=900)
        if result.code == 0:
            found = self.sh('command -v pb', timeout=30)
            if found.code:
                return Result(1, result.stdout, result.stderr + '\nthe installer exited 0 but left no pb on PATH or in '
                              '~/.local/bin', result.seconds, result.command)
            self.pb_path = found.stdout.strip()
        return result

    def set_hostname(self, name):
        """The foreground enrollment names the machine after the hostname, so set it before the first start."""
        # sethostname(2) needs CAP_SYS_ADMIN, which only this one exec gets; /proc/sys stays read-only.
        script = f'hostname {name} && printf "127.0.1.1 %s\\n" {name} >> /etc/hosts && [ "$(hostname)" = {name} ]'
        done = self._docker(f'exec --privileged {self.container} sh -c {shlex.quote(script)}', timeout=30)
        if done.code:
            setup_fail(f'could not set the container hostname to {name}: {done.stderr[-500:]}')

    def pair(self, name, token, timeout=330):
        """First start of `pb daemon --foreground` with the one-shot token. Code 0 when the service socket serves."""
        if not NAME.fullmatch(name):
            raise ValueError(f'bad machine name {name!r}')
        self.set_hostname(name)
        token_file = f'/root/.pbe2e-enrollment-{secrets.token_hex(4)}'
        self.sh(f'umask 077; cat > {token_file}', input=token, timeout=30, root=True).ok()
        result = self.start_daemon(token_file=token_file, timeout=timeout)
        if result.code == 0:
            self.name = name
        else:
            self.sh(f'rm -f {token_file}', timeout=30, root=True)
        return result

    def start_daemon(self, token_file=None, timeout=120):
        """`pb daemon --foreground` as root, as the product requires. Without a token it is a container restart."""
        credential = ''
        if token_file:
            credential = (f'PAPERBOAT_ENROLLMENT_CREDENTIAL=$(cat {token_file}); export PAPERBOAT_ENROLLMENT_CREDENTIAL; '
                          f'rm -f {token_file}; ')
        if self.server:
            credential += f'PAPERBOAT_CONTROL_URL={shlex.quote(self.server)}; export PAPERBOAT_CONTROL_URL; '
        if self.daemon_running():
            raise AssertionError('pb daemon --foreground is already running in the container')
        # Before the start, so a socket or exit status left by the last run is never read as this run's.
        self.sh(f'rm -f {DAEMON_EXIT} {DAEMON_PID} {HOSTD_SOCKET}', timeout=30, root=True).ok()
        script = (f'{self._prelude()}{credential}'
                  f'{shlex.quote(self.pb_path)} daemon --foreground >> {DAEMON_LOG} 2>&1 & '
                  f'echo $! > {DAEMON_PID}; wait $!; echo $? > {DAEMON_EXIT}')
        started = time.monotonic()
        launch = self._docker(f'exec -d -e HOME=/root {self.container} sh -c {shlex.quote(script)}', timeout=60)
        if launch.code:
            setup_fail(f'docker exec -d failed in {self.container}: {launch.stderr[-500:]}')

        def settled():
            state = self.sh(f'if [ -s {DAEMON_EXIT} ]; then echo "exit $(cat {DAEMON_EXIT})"; '
                            f'elif [ -S {HOSTD_SOCKET} ]; then echo serving; fi', timeout=30, root=True)
            return state.stdout.strip()
        try:
            state = wait_until(settled, timeout, what='pb daemon --foreground to serve or exit')
        except AssertionError as error:
            return Result(124, self.daemon_log(), str(error), time.monotonic() - started, 'pb daemon --foreground')
        if state == 'serving':
            return Result(0, self.daemon_log(), '', time.monotonic() - started, 'pb daemon --foreground')
        code = int(state.split()[-1]) or 1  # a daemon that stopped did not pair, whatever it exited with
        return Result(code, self.daemon_log(), 'pb daemon --foreground exited', time.monotonic() - started,
                      'pb daemon --foreground')

    def stop_daemon(self):
        return self.sh(kill_script(DAEMON_PID) + f' && rm -f {DAEMON_PID}', timeout=90, root=True)

    def daemon_running(self):
        return self.sh(f'kill -0 "$(cat {DAEMON_PID} 2>/dev/null)" 2>/dev/null', timeout=30, root=True).code == 0

    def daemon_log(self, lines=2000):
        return self.sh(f'tail -n {int(lines)} {DAEMON_LOG}', timeout=30, root=True).stdout

    def docker_logs(self, since=None):
        """From the Docker host, for the debug bundle. Works when the container has already stopped."""
        window = f'--since {int(since)} ' if since else ''
        return self._docker(f'logs --timestamps {window}{self.container} 2>&1', timeout=120)

    def unpair(self):
        """The user's own removal: stop the main command, then `pb uninstall`."""
        self.stop_daemon()
        return self.sh(f'{shlex.quote(self.pb_path)} uninstall --confirmation "UNINSTALL PAPERBOAT" '
                       '--hostname "$(hostname)" --json', timeout=300)

    def cleanup(self):
        """After a test: its processes, fixture servers and workdir. A container this object ran is also removed and
        proven gone (the account fixture revokes the machine record)."""
        left = []
        for process in self._procs:
            try:
                process.kill()
            except (OSError, AssertionError) as error:
                left.append(f'process {process.command}: {error}')
        self._procs = []
        if self.owned:
            left += self._remove()
        else:
            for pidfile in self._servers:
                if self.sh(kill_script(pidfile), timeout=30).code:
                    left.append(f'fixture server {pidfile}')
            self._servers = []
            if self._workdir and self.sh('rm -rf -- ' + shlex.quote(self._workdir), timeout=60).code:
                left.append(self._workdir)
            self._workdir = None
        if left:
            raise AssertionError(f'LEFT BEHIND on {self.id}: ' + '; '.join(left))

    def remove(self):
        """Fleet teardown of a container, attached or owned."""
        left = self._remove()
        if left:
            raise AssertionError(f'LEFT BEHIND on {self.id}: ' + '; '.join(left))

    def _remove(self):
        removed = self._docker(f'rm -f -v {self.container}', timeout=180)
        listed = self._docker(f"ps -a -q --filter name='^{self.container}$'", timeout=60)
        if listed.code or listed.stdout.strip():
            return [f'container {self.container} on {self.host.alias} not proven gone: '
                    f'{(removed.stderr or listed.stderr or listed.stdout)[-500:]}']
        self.owned = self.running = False
        self._workdir, self._servers = None, []
        return []

    # ---- test API
    def serve_http(self, body):
        data = body.encode() if isinstance(body, str) else body
        stem = f'/tmp/pbe2e-http-{secrets.token_hex(4)}'
        self.write(stem + '.body', data)
        self.write(stem + '.pl', HTTP_SERVER.encode())
        script = f'echo $$ > {stem}.pid; exec perl {stem}.pl {stem}.body {stem}.port > {stem}.log 2>&1'
        self._servers.append(stem + '.pid')
        launch = self._docker(f'exec -d {self._exec_flags(False)} {self.container} sh -c {shlex.quote(script)}', timeout=60)
        if launch.code:
            setup_fail(f'fixture web server did not launch: {launch.stderr[-500:]}')
        try:
            port = wait_until(lambda: self.sh(f'cat {stem}.port 2>/dev/null', timeout=30).stdout.strip(), 20,
                              what='the fixture web server port')
        except AssertionError as error:
            setup_fail(f'fixture web server is not listening: {error}; log: '
                       + self.sh(f'cat {stem}.log', timeout=30).stdout[-500:])
        return int(port)
