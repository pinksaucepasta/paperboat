"""pb in a stock distro container on a claimed Linux pool runner. No image of ours, no systemd, root as in
`docker run -it debian`.

Two ways in, both as a user would end up after installing:
- build (default): the build under test is copied in and `pb install` places it, with the packages the published
  installer itself adds when they are missing (curl, CA certificates, ssh-keygen).
- published: the published one-liner, unchanged.
On a machine without systemd pb's own instruction is to run `pb daemon --foreground`, which enrolls from
PAPERBOAT_ENROLLMENT_CREDENTIAL on its first start, so that is how this driver pairs. Nothing else is assumed to
exist in the image or added to it.
"""
import contextlib
import json
from pathlib import Path
import re
import secrets
import shlex
import subprocess
import time

from e2e.core import platforms as P, verdict as V
from e2e.platforms import pblogs
from e2e.platforms.base import LIMIT, MACHINE_ID, NAME, PosixDevice, Result
from e2e.platforms.linux import stage
from e2e.platforms.ssh import SshProc

ENV_KEY = re.compile(r'[A-Za-z_][A-Za-z0-9_]*')
URL = re.compile(r'https://[A-Za-z0-9._~/%:?=&-]+')
BINARIES = {'x86_64': 'pb-linux-amd64', 'aarch64': 'pb-linux-arm64'}

# What install.sh itself installs when missing (cli/tools/install.sh install_packages).
PACKAGES = {
    P.DEBIAN: 'export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq ca-certificates curl openssh-client >/dev/null',
    P.UBUNTU: 'export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq ca-certificates curl openssh-client >/dev/null',
    P.ALPINE: 'apk add --no-cache -q ca-certificates curl openssh-keygen',
}
# Only what a user types before the published one-liner can run at all: a downloader and the CA bundle.
PUBLISHED_PACKAGES = {
    P.DEBIAN: 'export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq ca-certificates curl >/dev/null',
    P.UBUNTU: 'export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq ca-certificates curl >/dev/null',
    P.ALPINE: 'apk add --no-cache -q ca-certificates curl',
}

SYSTEM_PB = '/usr/local/bin/pb'  # the machine's one pb, whoever installs it
SUDOERS = '/etc/sudoers.d/pbe2e'
SUDO_RETRY = 'Run `sudo pb uninstall` to finish removing Paperboat.'  # cli/cmd/pb/errors_types.go uninstallRetryHint
# The other refusal an ordinary user's uninstall meets first, at the admin socket: the exact elevated command pb
# prints (cli/internal/adminclient Command). Either wording means: told to re-run with sudo, so do, and judge that run.
ADMIN_RETRY = 'This needs an administrator. Run: sudo -- '
SUDO_RETRIES = (SUDO_RETRY, ADMIN_RETRY)

# Inside the container.
DAEMON_LOG = '/var/log/pbe2e/daemon.log'
DAEMON_PID = '/var/log/pbe2e/daemon.pid'
DAEMON_EXIT = '/var/log/pbe2e/daemon.exit'
# hostd's directory in the host child (cli statedir.RuntimeDir()/hostd): the foreground daemon runs as root here, so the
# state is the system layout's.
HOST_SOCKET_DIR = '/var/lib/paperboat/user/runtime/hostd'


def host_sockets(directory):
    """Lists hostd's generation sockets, one `path:inode:mtime:ctime` line each. A generation binds its own
    hostd.sock.<pid> once the machine is enrolled and it serves (cli hostruntimecmd.HostdPrivateSocket); the fixed
    hostd.sock.handover passes between generations, so it never means a new one serves."""
    return (f'for s in {directory}/hostd.sock.[0-9]*; do [ -S "$s" ] && stat -c "%n:%i:%Y:%Z" "$s"; done 2>/dev/null; '
            'true')


HOST_SOCKETS = host_sockets(HOST_SOCKET_DIR)

# Fixture web server. Debian and Ubuntu images have perl-base; Alpine has busybox nc.
PERL_SERVER = r'''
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
NC_RESPONDER = r'''#!/bin/sh
dir=$(dirname "$0")
cr=$(printf '\r')
while IFS= read -r line; do [ "$line" = "$cr" ] || [ -z "$line" ] && break; done
printf 'HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %s\r\nConnection: close\r\n\r\n' "$(wc -c < "$dir/body" | tr -d ' ')"
cat "$dir/body"
'''


RUNNING_SCRIPT = (f'p=$(cat {DAEMON_PID} 2>/dev/null); '
                  'case "$p" in ""|*[!0-9]*) p=;; esac; '
                  'if [ -n "$p" ] && tr "\\0" " " < "/proc/$p/cmdline" 2>/dev/null | grep -q -- "daemon --foreground"; then exit 0; fi; '
                  f'rm -f {DAEMON_PID}; exit 1')


def kill_script(pidfile):
    """TERM, up to 15 s to leave, then KILL. Succeeds when the process is gone."""
    return (f'p=$(cat {shlex.quote(pidfile)} 2>/dev/null) || exit 0; kill "$p" 2>/dev/null || exit 0; i=0; '
            'while kill -0 "$p" 2>/dev/null && [ "$i" -lt 150 ]; do sleep 0.1; i=$((i+1)); done; '
            'kill -9 "$p" 2>/dev/null; i=0; while kill -0 "$p" 2>/dev/null && [ "$i" -lt 50 ]; do sleep 0.1; i=$((i+1)); done; '
            '! kill -0 "$p" 2>/dev/null')


class ContainerProc(SshProc):
    """A long-running command in the container, held over `ssh host docker exec`."""

    def __init__(self, device, argv, pidfile, command, log):
        super().__init__(argv, command, log)
        self.device, self.pidfile = device, pidfile

    def kill(self):
        # Killing the local ssh leaves the process running in the container, so kill it there by its own pid.
        if self.process.poll() is None:
            self.device.sh(kill_script(self.pidfile), timeout=40)
        super().kill()


class ContainerDevice(PosixDevice):
    os = 'container'
    docker = 'sudo -n docker'

    def __init__(self, label, platform, host, log=lambda result: None):
        """host: SshHost of a claimed Linux pool runner."""
        super().__init__(label, platform, log)
        self.host = host
        self.image = P.CONTAINER_IMAGES[platform]
        self.container = f'pbe2e-{platform}-{secrets.token_hex(4)}'
        self.pb_path = 'pb'  # resolved on PATH until an install says where it is
        self.user = None  # the account commands run as; None is root, as in `docker run -it`
        self.run_uid = None  # set before the first command: the container is `docker run --user` with this uid
        self.plain_users = set()  # a plain `docker exec -u` for these: HOME is the image's own, not /home/<user>
        self.owner = None  # the account this box's pb was installed for, whose evidence collect() gathers
        self.hostname = self.container
        self.created = False

    # ---- transport
    def _docker(self, arguments, timeout=60, input=None):
        return self.host.run(f'{self.docker} {arguments}', timeout=timeout, input=input)

    def exec_words(self):
        """What follows `ssh <host>` to run a command in this container, as root: for the smoke scripts that are given
        a machine as a command line of their own (one remote string, which the host's shell reads)."""
        return [*self.docker.split(), 'exec', '-i', '-e', 'HOME=/root', self.container]

    def _root_flag(self):
        """What makes a `docker exec` root's: nothing, unless the container itself runs as someone else."""
        return '' if self.run_uid is None else '-u 0 '

    def _flags(self, user=None):
        if user in self.plain_users:
            return f'-u {user}'
        return f'{self._root_flag()}-e HOME=/root' if user is None else f'-u {user} -e HOME={self.home(user)}'

    @staticmethod
    def home(user):
        """An account's home, or the one made for a bare `uid:gid` that has no account."""
        return '/home/' + user.split(':')[0]

    def _prelude(self):
        # Where pb is installed. A `docker exec` shell has no login profile that would add it.
        return 'PATH="/usr/local/bin:$PATH"; export PATH\n'

    @contextlib.contextmanager
    def as_user(self, user):
        """Every command and pb process inside the block is that account's, as in `docker exec -it -u user`."""
        before, self.user = self.user, user
        try:
            yield self
        finally:
            self.user = before

    def sh(self, script, timeout=60, input=None, env=None, user=None):
        """As root, as in `docker run -it`; `user` runs it as that account instead. env values travel on stdin, never
        on a command line (they may be secrets)."""
        user = user or self.user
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
        command = (f'exec {interactive}{self._flags(user)} {self.container} '
                   f'timeout -k 5 {int(timeout)} sh -c {shlex.quote(body)}')
        result = self._docker(command, timeout=timeout + 30, input=data)
        result.command = script
        self._log(result)
        return result

    def spawn_pb(self, *args, pty=False):
        pidfile = f'/tmp/pbe2e-proc-{secrets.token_hex(4)}.pid'
        arguments = ''.join(' ' + shlex.quote(str(arg)) for arg in args)
        inner = f'{self._prelude()}echo $$ > {pidfile}\nexec {self.pb_path}{arguments}'
        flags = '-it' if pty else '-i'
        remote = f'{self.docker} exec {flags} {self._flags(self.user)} -e TERM=xterm {self.container} sh -c {shlex.quote(inner)}'
        # The pty is docker's, over ssh's own (-tt), so the image needs no tool to make one.
        process = ContainerProc(self, self.host.argv(remote, tty=pty), pidfile, 'pb' + arguments, self._log)
        self._procs.append(process)
        return process

    @property
    def workdir(self):
        """Visible to pb's own shells: they run as the runtime user, which cannot enter /root; the harness's docker
        exec runs as root. The container has no PrivateTmp."""
        if self._workdir is None:
            self._workdir = self.sh('d=$(mktemp -d /tmp/pbe2e.XXXXXX) && chmod 0777 "$d" && echo "$d"').ok().stdout.strip()
        return self._workdir

    # ---- lifecycle
    def create(self):
        """A fresh stock container with an init, as `docker run --init`. Nothing here involves pb."""
        if self.created:
            return
        info = self.host.run(f'{self.docker} info --format {{{{.ServerVersion}}}}', timeout=90)
        if info.code:
            raise V.SetupError(f'docker is not usable on {self.host.alias} (exit {info.code}): {info.output[-500:]}')
        self._fetch_image()
        # The main process follows the daemon log, so `docker logs` holds what pb daemon printed.
        main = f'mkdir -p /var/log/pbe2e && : >> {DAEMON_LOG} && exec tail -n +1 -f {DAEMON_LOG}'
        self.created = True  # before the run: cleanup must remove a half-made container
        as_whom = ''
        if self.run_uid is not None:  # it cannot make the log's directory: root does, below; tail waits for the file
            as_whom, main = f'--user {self.run_uid}:{self.run_uid} ', f'exec tail -F -n +1 {DAEMON_LOG}'
        run = self._docker(f'run -d --init {as_whom}--name {self.container} --hostname {self.hostname} --label pbe2e=1 '
                           f'{shlex.quote(self.image)} sh -c {shlex.quote(main)}', timeout=300)
        if run.code:
            raise V.SetupError(f'stock container {self.image} did not start on {self.host.alias}: {run.stderr[-800:]}')
        if self.run_uid is not None:
            self.sh(f'mkdir -p /var/log/pbe2e && : >> {DAEMON_LOG}', timeout=60).ok()
        digest = self._docker(f"image inspect --format '{{{{index .RepoDigests 0}}}}' {shlex.quote(self.image)}")
        self.image_digest = digest.stdout.strip()

    def _fetch_image(self):
        pull = self._docker(f'pull -q {shlex.quote(self.image)}', timeout=600)
        if pull.code:
            raise V.SetupError(f'could not pull {self.image} on {self.host.alias}: {pull.stderr[-800:]}')

    def _packages(self, table):
        done = self.sh(table[self.platform], timeout=600)
        if done.code:
            raise V.SetupError(f'could not prepare stock {self.image} (packages, before pb): exit {done.code} '
                               f'{done.output[-800:]}')

    def _copy_build(self, manifest):
        """The build's binary for this arch at /tmp/pb-new in the container, mode 755."""
        self.create()
        self._packages(PACKAGES)
        machine = self.sh('uname -m', timeout=60).ok().stdout.strip()
        if machine not in BINARIES:
            raise V.SetupError(f'no linux build for {machine!r} in {self.platform}')
        source = Path(manifest).parent / BINARIES[machine]
        staged = f'/tmp/pbe2e-bin-{self.container}'
        stage(source, self.host.alias, staged, self.host.options)
        copied = self._docker(f'cp {staged} {self.container}:/tmp/pb-new', timeout=300)
        self.host.run(f'rm -f {staged}', timeout=60)
        if copied.code:
            raise V.SetupError(f'docker cp failed: {copied.stderr[-500:]}')
        self.sh('chmod 755 /tmp/pb-new').ok()

    def install_build(self, manifest):
        """The build under test, copied in and installed with `pb install` the way the installer does it."""
        self._copy_build(manifest)
        done = self.sh('/tmp/pb-new install --json; rc=$?; rm -f /tmp/pb-new; exit $rc', timeout=300)
        if done.code == 0:
            self.pb_path = SYSTEM_PB
            self.installed()
        return done

    def add_user(self, user):
        """An ordinary account with a home and no sudo, as the image's own tools make one."""
        uid = '' if self.run_uid is None else f'-u {self.run_uid} '  # the account the container already runs as
        make = f'adduser -D {uid}{user}' if self.platform == P.ALPINE else f'useradd -m {uid}-s /bin/sh {user}'
        self.sh(f'id -u {user} >/dev/null 2>&1 || {make}', timeout=120).ok()

    def allow_sudo(self, user):
        """The system-wide install, and its removal, need root: the account gets sudo, which a stock image lacks."""
        package = ('apk add --no-cache -q sudo' if self.platform == P.ALPINE else
                   'export DEBIAN_FRONTEND=noninteractive; apt-get install -y -qq sudo >/dev/null')
        self.sh(f'{package} && mkdir -p /etc/sudoers.d && echo "{user} ALL=(ALL) NOPASSWD:ALL" > {SUDOERS} && '
                f'chmod 440 {SUDOERS}', timeout=600).ok()

    def install_build_as_user(self, manifest, user):
        """The same, run by an ordinary user who may sudo: pb install asks for root itself (its privileged step
        sudo-escalates inside pb, unlike uninstall's printed refusal), and the NOPASSWD rule allow_sudo grants is
        that step's passwordless sudo. Plain on purpose: the ordinary-user install with no terminal is what
        G-07 proves, and wrapping it in sudo would stop proving it."""
        self._copy_build(manifest)
        self.add_user(user)
        self.allow_sudo(user)
        self.owner, self.pb_path = user, SYSTEM_PB
        done = self.sh('/tmp/pb-new install --json', timeout=300, user=user)
        self.sh('rm -f /tmp/pb-new', timeout=60)
        if done.code == 0:
            self.installed(user)
        return done

    def install_build_as_uid(self, manifest, user):
        """The same for a bare `uid:gid` without an account: pb goes to its ~/.local/bin, and nothing asks for root."""
        self._copy_build(manifest)
        self.make_home(user)
        self.owner, self.pb_path = user, f'{self.home(user)}/.local/bin/pb'
        done = self.sh('/tmp/pb-new install --json', timeout=300, user=user)
        self.sh('rm -f /tmp/pb-new', timeout=60)
        if done.code == 0:
            self.installed(user)
        return done

    def make_home(self, user):
        self.sh(f'mkdir -p {self.home(user)} && chown {user} {self.home(user)}', timeout=60).ok()

    def install_published(self, url, options='', environment=None, user=None):
        """`curl -fsSL URL | sh`, the published one-liner, in the stock image (as root, or as `user`)."""
        if not URL.fullmatch(url):
            raise V.SetupError(f'not an https installer URL: {url!r}')
        self.create()
        # an ordinary user cannot install packages: the administrator has put the installer's own needs there
        self._packages(PACKAGES if user else PUBLISHED_PACKAGES)
        bare = bool(user) and ':' in user  # a uid without an account
        if bare:
            self.make_home(user)
        elif user:
            self.add_user(user)
            self.allow_sudo(user)
        if user:
            self.owner = user
        result = self.piped_installer(url, options, environment, user=user)
        if result.code == 0:
            found = self.sh(f'command -v {self.home(user)}/.local/bin/pb' if bare else 'command -v pb', timeout=60,
                            user=user).stdout.strip()
            if not found.startswith('/'):
                return Result(1, result.stdout, result.stderr + '\nthe installer exited 0 but left no pb on PATH',
                              result.seconds, result.command, result.installer_sha256)
            self.pb_path = found
            self.installed(user)
        return result

    def installed_binary(self):
        return self.sh('command -v ' + self.pb_path, timeout=60).ok().stdout.strip()

    def set_hostname(self, name):
        """The foreground enrollment names the machine after the hostname, so it is set before the first start."""
        if name == self.hostname:
            return
        if not NAME.fullmatch(name):
            raise ValueError(f'bad machine name {name!r}')
        # Docker 29 keeps the container's seccomp filter on `exec --privileged`, so sethostname(2) is refused inside: the
        # host sets it in the container's UTS namespace. The pid check keeps it off the host's own name.
        done = self.host.run(f'pid=$({self.docker} inspect -f "{{{{.State.Pid}}}}" {self.container}) && '
                             f'[ "$pid" -gt 1 ] && sudo -n nsenter -t "$pid" -u hostname {name}', timeout=60)
        if not done.code:
            script = f'printf "127.0.1.1 %s\\n" {name} >> /etc/hosts && [ "$(hostname)" = {name} ]'
            done = self._docker(f'exec {self._root_flag()}{self.container} sh -c {shlex.quote(script)}', timeout=60)
        if done.code:
            raise V.SetupError(f'could not set the container hostname to {name}: {done.stderr[-500:]}')
        self.hostname = name

    def pair(self, name, token, timeout=330):
        """First start of `pb daemon --foreground` with the one-shot token. Code 0 when the service socket serves."""
        if not NAME.fullmatch(name):
            raise ValueError(f'bad machine name {name!r}')
        self.set_hostname(name)
        token_file = f'/root/.pbe2e-enrollment-{secrets.token_hex(4)}'
        self.sh(f'umask 077; cat > {token_file}', input=token, timeout=60).ok()
        result = self.start_daemon(token_file=token_file, timeout=timeout)
        if result.code == 0:
            self.name = name
            found = MACHINE_ID.findall(result.stdout)
            if found:
                self.machine_id = found[-1]
        else:
            self.sh(f'rm -f {token_file}', timeout=30)
        return result

    def start_daemon(self, token_file=None, timeout=120, extra_env=None):
        """`pb daemon --foreground` as root. Without a token it is the restart of an enrolled machine. Code 0 when it
        serves; its exit code when it stopped instead; 124 when it did neither within `timeout`."""
        credential = ''
        if token_file:
            credential = (f'PAPERBOAT_ENROLLMENT_CREDENTIAL=$(cat {token_file}); export PAPERBOAT_ENROLLMENT_CREDENTIAL; '
                          f'rm -f {token_file}; ')
        for key, value in (extra_env or {}).items():
            credential += f'export {key}={shlex.quote(str(value))}; '
        if self.daemon_running():
            raise V.CheckFailed('pb daemon --foreground is already running in the container')
        # A socket left by an earlier run is not removed (the product must cope); it just does not count as serving.
        before = set(self.sh(f'rm -f {DAEMON_EXIT} {DAEMON_PID}; {HOST_SOCKETS}', timeout=30).ok().stdout.split())
        script = (f'{self._prelude()}{credential}'
                  f'{self.pb_path} daemon --foreground >> {DAEMON_LOG} 2>&1 & '
                  f'echo $! > {DAEMON_PID}; wait $!; echo $? > {DAEMON_EXIT}')
        offset = self.sh(f'wc -c < {DAEMON_LOG}', timeout=30).stdout.strip() or '0'
        started = time.monotonic()
        launch = self._docker(f'exec -d -e HOME=/root {self.container} sh -c {shlex.quote(script)}', timeout=60)
        if launch.code:
            raise V.SetupError(f'docker exec -d failed in {self.container}: {launch.stderr[-500:]}')
        state, code, note = '', 124, f'neither serving nor exited within {timeout}s'
        while time.monotonic() - started < timeout:
            probe = self.sh(f'if [ -s {DAEMON_EXIT} ]; then echo "exit $(cat {DAEMON_EXIT})"; else {HOST_SOCKETS}; fi',
                            timeout=30).stdout.strip()
            if probe.startswith('exit'):
                state = probe
                break
            if set(probe.split()) - before:
                state = 'serving'
                break
            time.sleep(1)
        if state == 'serving':
            code, note = 0, ''
        elif state.startswith('exit'):
            code, note = int(state.split()[-1]) or 1, 'pb daemon --foreground exited'  # stopped = did not serve
        output = self.sh(f'tail -c +{int(offset) + 1} {DAEMON_LOG} | tail -n 500', timeout=30).stdout
        return Result(code, output, note, time.monotonic() - started, 'pb daemon --foreground')

    # A `pb daemon --foreground` supervisor this harness did not start has no pid file: one `pb daemon start`
    # spawns detached (cli/internal/daemoncmd/daemon_start_linux.go). argv[1] and argv[2] are compared, so the
    # shell running this script never matches itself.
    FOREGROUND = ('for p in /proc/[0-9]*; do [ "$(tr "\\0" "\\n" < "$p/cmdline" 2>/dev/null | sed -n "2,3p" | tr "\\n" " ")" '
                  '= "daemon --foreground " ] && echo "${p#/proc/}"; done; true')

    def foreground_pids(self):
        return [int(word) for word in self.sh(self.FOREGROUND, timeout=30).ok().stdout.split() if word.isdigit()]

    def daemon_running(self):
        """The pid file's process is really `pb daemon --foreground` (busybox `kill -0 ""` succeeds, so the process's
        own command line decides), or any `pb daemon --foreground` process runs. A pid file naming anything else is
        dropped."""
        return self.sh(RUNNING_SCRIPT, timeout=30).code == 0 or bool(self.foreground_pids())

    # `pb daemon --foreground` runs paperboatd, whose host child is `pb daemon __host` (its `worker` child has a fourth
    # argument). argv[1] to argv[3] are compared, so the shell running this script never matches itself.
    HOST = ('for p in /proc/[0-9]*; do [ "$(tr "\\0" "\\n" < "$p/cmdline" 2>/dev/null | sed -n "2,4p" | tr "\\n" " ")" '
            '= "daemon __host " ] && echo "${p#/proc/}"; done; true')

    def host_state(self):
        pids = [int(word) for word in self.sh(self.HOST, timeout=30).ok().stdout.split() if word.isdigit()]
        return {'pid': min(pids, default=0),
                'detail': f'host child processes in the container: {pids}' if pids
                else 'no `pb daemon __host` process in the container'}

    def daemon_stop(self):
        """What Ctrl+C / SIGTERM does to the foreground daemon: the harness-started one by its pid file, then any
        `pb daemon --foreground` still running (one `pb daemon start` spawned has no pid file)."""
        self.sh(kill_script(DAEMON_PID) + f' && rm -f {DAEMON_PID}', timeout=90).ok()
        for pid in self.foreground_pids():
            self.sh(f'kill {pid} 2>/dev/null || true; i=0; '
                    f'while kill -0 {pid} 2>/dev/null && [ "$i" -lt 150 ]; do sleep 0.1; i=$((i+1)); done; '
                    f'kill -9 {pid} 2>/dev/null; i=0; '
                    f'while kill -0 {pid} 2>/dev/null && [ "$i" -lt 50 ]; do sleep 0.1; i=$((i+1)); done; '
                    f'! kill -0 {pid} 2>/dev/null', timeout=90).ok()

    # ---- switched off: the foreground daemon is the whole machine
    def running(self):
        return [line for line in self.installed_leftovers() if line.startswith('process ')]

    def _services(self):
        return ['pb daemon --foreground'] if self.daemon_running() else []

    def _stop_services(self, services):
        self.daemon_stop()

    def _start_services(self, services):
        self.daemon_start()

    def _not_started(self, services):
        return [] if self.daemon_running() else services

    def _kill_processes(self):
        self.sh('for p in /proc/[0-9]*; do case "$(cat "$p/comm" 2>/dev/null)" in pb|paperboat*) kill -9 "${p#/proc/}";; esac; done; true',
                timeout=60)

    def launch_user_foreground(self, user, token):
        """`pb daemon --foreground` run by an ordinary user (the container's own with `run_uid`): detached, its output
        in the daemon log. The caller decides whether it serves (the account's view); foreground_exit() says if it left."""
        token_file = f'{self.home(user)}/.pbe2e-enrollment-{secrets.token_hex(4)}'
        self.sh(f'umask 077; cat > {token_file}', input=token, timeout=60, user=user).ok()
        self.sh(f'rm -f {DAEMON_EXIT} && chmod 0777 /var/log/pbe2e && chmod 0666 {DAEMON_LOG}', timeout=30).ok()
        script = (f'PAPERBOAT_ENROLLMENT_CREDENTIAL=$(cat {token_file}); export PAPERBOAT_ENROLLMENT_CREDENTIAL; '
                  f'rm -f {token_file}; {self.pb_path} daemon --foreground >> {DAEMON_LOG} 2>&1; echo $? > {DAEMON_EXIT}')
        launch = self._docker(f'exec -d {self._flags(user)} {self.container} sh -c {shlex.quote(script)}', timeout=60)
        if launch.code:
            raise V.SetupError(f'docker exec -d failed in {self.container}: {launch.stderr[-500:]}')

    def foreground_exit(self):
        """The exit code of a launched foreground daemon that has stopped; None while it runs."""
        text = self.sh(f'cat {DAEMON_EXIT} 2>/dev/null; true', timeout=30).stdout.strip()
        return int(text) if text.isdigit() else None

    def daemon_start(self):
        self.start_daemon().ok()

    def daemon_restart(self):
        self.daemon_stop()
        self.daemon_start()

    def restart_container(self):
        """`docker restart`: every process dies, the container's filesystem stays. pb is not started again here."""
        done = self._docker(f'restart -t 60 {self.container}', timeout=180)
        if done.code:
            raise V.SetupError(f'docker restart failed: {done.stderr[-500:]}')

    def daemon_log(self, lines=2000):
        return self.sh(f'tail -n {int(lines)} {DAEMON_LOG}', timeout=60).stdout

    def collect(self, directory, since):
        if not self.created:
            return
        directory = Path(directory)
        logs = self._docker(f'logs --timestamps --since {int(since)} {self.container} 2>&1', timeout=120)
        (directory / f'{self.label.replace(":", "-")}.docker.log').write_text(logs.stdout[-LIMIT:], errors='replace')
        # as the box's own user, with that user's HOME and PATH: root's view says nothing about a non-root install
        with self.as_user(self.owner):
            self._collect(directory, {
                'daemon': f'tail -c {LIMIT} {DAEMON_LOG} 2>&1; echo; echo "exit: $(cat {DAEMON_EXIT} 2>/dev/null)"',
                'diagnostics': 'for f in /var/lib/paperboat/user/logs/diagnostics/* "$HOME"/.local/state/paperboat*/diagnostics/*; do '
                               '[ -f "$f" ] && { echo "== $f"; tail -c 200000 "$f"; }; done; true',
                # the foreground daemon's own runtime logs: why it did not come up is only there
                'runtime': 'find /var/lib/paperboat/user/logs /var/lib/paperboat/user/runtime "$HOME/.local/state/paperboat-container" /run/paperboat-machineguard -type f -size -2000k 2>/dev/null | head -60 | '
                           'while read -r f; do case "$f" in *.log|*.ndjson|*.txt) echo "== $f"; tail -c 100000 "$f";; '
                           '*) echo "-- $f";; esac; done; true',
                # "invalid machine identity store" after an accepted enrollment (golden G-15/G-21 windows, 2026-12-17):
                # the identity's key id beside the one the registration names, with owner, mode and times; no seed
                'identity': 'for f in /var/lib/paperboat/user/runtime/machine-identity.json '
                            '/var/lib/paperboat/user/runtime/machine-registration.json; do '
                            'stat -c "%n %U:%G %a %s bytes mtime %y ctime %z" "$f" 2>&1; '
                            'grep -o \'"\\(key_id\\|public_key_id\\|created_at\\|machine_id\\)": *"[^"]*"\' "$f" 2>/dev/null; done; true',
                'doctor': f'{self.pb_path} doctor --json 2>&1; true',
                'status': f'{self.pb_path} status 2>&1; {self.pb_path} daemon status --json 2>&1; true',
                'state': 'cat /etc/os-release; echo; id; echo "HOME=$HOME PATH=$PATH"; '
                         'ps -o pid,ppid,user,args 2>/dev/null || ps 2>/dev/null; '
                         'for p in /proc/[0-9]*; do printf "%s " "${p#/proc/}"; tr "\\0" " " < "$p/cmdline"; echo; done 2>/dev/null; '
                         'ls -la /var/lib/paperboat /run/paperboat /usr/local/bin/pb "$HOME/.local/state" '
                         '"$HOME/.local/state/paperboat-container" "$HOME/.config/paperboat" 2>&1; true',
            })

    # ---- pb's logs before it is removed, or the container with it
    def logs_reachable(self):
        """The runner answers: an exited container's `docker logs` can still be read."""
        return self.created and self.host.probe()

    def has_pb_state(self):
        return self.created and bool(self.installed_leftovers())

    def logs_survive(self):
        return self.created  # a removed container was read before `docker rm`

    def removal_streams(self, since):
        def inside(script, seconds):
            with self.as_user(None):  # root's, whoever the row is acting as
                return self.sh(script, timeout=seconds)

        def outside(script, seconds):
            return self.host.run(script, timeout=seconds)
        return {'docker': pblogs.posix_stream(outside, f'{self.docker} logs --timestamps --since {int(since)} '
                                                       f'{self.container}'),
                'daemon': pblogs.posix_stream(inside, pblogs.one_file_script(DAEMON_LOG)),
                **pblogs.posix_file_streams(inside, also=(DAEMON_LOG,))}

    def leftovers(self):
        if not self.created:
            return []
        listed = self._docker(f"ps -a -q --filter name='^{self.container}$'", timeout=60)
        if listed.code or listed.stdout.strip():
            return [f'container {self.container} on {self.host.alias}']
        return []

    INSIDE = ('for p in /usr/local/bin/pb; do [ -e "$p" ] && echo "binary $p"; done; '
              'for d in /usr/lib/paperboat /var/lib/paperboat /etc/paperboat /etc/profile.d/paperboat-env.sh /etc/fish/conf.d/paperboat-env.fish /run/paperboat /run/paperboat-machineguard /root/.config/paperboat '
              '/root/.local/state/paperboat /home/*/.config/paperboat /home/*/.local/state/paperboat '
              # an ordinary user's sockets: $XDG_RUNTIME_DIR/paperboat (by default under /run/user), else /tmp/paperboat-<uid>
              '/run/user/[1-9]*/paperboat "${XDG_RUNTIME_DIR:+$XDG_RUNTIME_DIR/paperboat}" '
              '$(for t in /tmp/paperboat-*; do case "${t#/tmp/paperboat-}" in 0|*[!0-9]*|"") ;; *) echo "$t";; esac; done); '
              'do [ -e "$d" ] && echo "state $d $(find "$d" 2>/dev/null | wc -l) entries"; done; '
              'for p in /proc/[0-9]*; do c=$(cat "$p/comm" 2>/dev/null); '
              'case "$c" in pb|paperboat*) echo "process ${p#/proc/} $c";; esac; done; true')

    def installed_leftovers(self):
        """What pb still has inside the container."""
        found = [line for line in self.sh(self.INSIDE, timeout=60).ok().stdout.splitlines() if line.strip()]
        return self.without_plain_logs(found, lambda line: re.sub(r' \d+ entries$', '', line[len('state '):]).strip())

    def answers(self):
        """The runner answers and the box itself runs: in an exited container there is no uninstall to run."""
        if not self.host.probe():
            return False
        state = self._docker(f"inspect -f '{{{{.State.Running}}}}' {self.container}", timeout=60)
        return state.code == 0 and state.stdout.strip() == 'true'

    def uninstall_installs(self):
        """pb uninstall as each account that installed it, as that account; root last. An account whose uninstall cannot
        remove the system's pb is told to run `sudo pb uninstall`: it does that, and that run is the one judged."""
        results = []
        before = self.pb_path
        for user, path in sorted(self.pb_installs.items(), key=lambda item: item[0] is None):
            self.pb_path = path
            with self.as_user(user):
                done, who = self.uninstall(), user or 'root'
                if user and done.code and any(retry in done.output for retry in SUDO_RETRIES):
                    done, who = self.uninstall(sudo=True), f'{user}, then with sudo as pb said'
                results.append((f' as {who}', done))
        self.pb_path = before
        return results

    def remaining_after_uninstall(self, sessions=0):
        self.wait_after_uninstall()
        return self.installed_leftovers()

    def uninstall(self, sudo=False):
        """The user's own removal: `pb uninstall`, with nothing stopped first. A running `pb daemon --foreground` is
        left to it: stopping that is pb's job. That daemon is never the container's PID 1 here (PID 1 is the init of
        `docker run --init`, and every daemon is started by `docker exec`)."""
        return self.sh(f'{"sudo -n -- " if sudo else ""}{self.pb_path} uninstall --confirmation "UNINSTALL PAPERBOAT" '
                       '--hostname "$(hostname)" --json', timeout=300)

    # ---- test API
    def serve_http(self, body):
        data = body.encode() if isinstance(body, str) else body
        directory = f'/tmp/pbe2e-http-{secrets.token_hex(4)}'
        self.sh(f'mkdir -p {directory}').ok()
        self.write(directory + '/body', data)
        if self.platform == P.ALPINE:
            port = 20000 + secrets.randbelow(20000)
            self.write(directory + '/respond.sh', NC_RESPONDER.encode())
            script = (f'echo $$ > {directory}/pid; chmod 755 {directory}/respond.sh; '
                      f'exec nc -lk -s 127.0.0.1 -p {port} -e {directory}/respond.sh > {directory}/log 2>&1')
            ready = f'grep -qi ":{port:04X} 00000000:0000 0A" /proc/net/tcp && echo {port}'
        else:
            self.write(directory + '/server.pl', PERL_SERVER.encode())
            script = (f'echo $$ > {directory}/pid; exec perl {directory}/server.pl {directory}/body {directory}/port '
                      f'> {directory}/log 2>&1')
            ready = f'cat {directory}/port 2>/dev/null'
        launch = self._docker(f'exec -d {self._flags()} {self.container} sh -c {shlex.quote(script)}', timeout=60)
        if launch.code:
            raise V.SetupError(f'fixture web server did not launch: {launch.stderr[-500:]}')
        deadline = time.monotonic() + 30
        while time.monotonic() < deadline:
            value = self.sh(ready + '; true', timeout=30).stdout.strip()
            if value.isdigit():
                self._servers[int(value)] = directory
                return int(value)
            time.sleep(0.3)
        raise V.SetupError('fixture web server is not listening: ' + self.sh(f'cat {directory}/log', timeout=30).stdout[-500:])

    def stop_http(self, port):
        directory = self._servers.pop(port)
        self.sh(kill_script(directory + '/pid'), timeout=40).ok()

    def cleanup(self):
        """The container goes, and is proven gone (the account fixture removes the machine record)."""
        left = self._kill_procs()
        if self.created:
            # always: the container's logs go with it, and they hold what was written while pb was uninstalled
            self.save_logs_before('docker rm', force=True)
            removed = self._docker(f'rm -f -v {self.container}', timeout=180)
            if self.leftovers():
                left.append(f'container {self.container} on {self.host.alias} not proven gone: {removed.output[-500:]}')
            else:
                self.created = False
                self.pb_installs = {}
        if left:
            raise AssertionError(f'LEFT BEHIND on {self.label}: ' + '; '.join(left))


# The machine a packed cell gets where it asked for a Linux one: pb's container mode (no systemd), on an image that has
# what a Linux row finds on a server (sudo, python3, sshd, the usual tools). The container rows keep stock images.
PACK_IMAGE = 'pbe2e-plain:1'
PACK_PACKAGES = ('ca-certificates curl openssh-client openssh-server sudo python3 rsync procps iproute2 iputils-ping '
                 'bash-completion zsh fish git jq unzip')
PACK_DOCKERFILE = (f'FROM {P.CONTAINER_IMAGES[P.UBUNTU]}\n'
                   'RUN export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && '
                   f'apt-get install -y -qq --no-install-recommends {PACK_PACKAGES} >/dev/null && rm -f /etc/ssh/ssh_host_*\n')


class PackedDevice(ContainerDevice):
    def __init__(self, label, platform, host, log=lambda result: None):
        super().__init__(label, platform, host, log)
        self.image = PACK_IMAGE

    def _fetch_image(self):
        """Built once per host, under the host's own lock: the cells that share it ask at the same moment."""
        build = f'{self.docker} image inspect {PACK_IMAGE} >/dev/null 2>&1 || {self.docker} build -q -t {PACK_IMAGE} - >/dev/null'
        done = self.host.run(f'flock /tmp/pbe2e-pack-image.lock sh -c {shlex.quote(build)}', timeout=900,
                             input=PACK_DOCKERFILE.encode())
        if done.code:
            raise V.SetupError(f'could not build {PACK_IMAGE} on {self.host.alias}: {done.output[-800:]}')

    def _packages(self, table):
        """Already in the image; an sshd host key of this machine's own, as every server has."""
        self.sh('ssh-keygen -A >/dev/null', timeout=120).ok()
