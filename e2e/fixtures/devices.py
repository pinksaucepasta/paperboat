"""t.device and t.machine: a freshly claimed, clean machine per role, and the build under test paired on it."""
import functools
import os
import secrets

from e2e.core import config, platforms as P, verdict as V
from e2e.fixtures import build, claims, netblock, removal_logs, uninstall
from e2e.platforms import guard
from e2e.platforms.container import ContainerDevice
from e2e.platforms.linux import LinuxDevice
from e2e.platforms.macos import MacDevice
from e2e.platforms.windows import WindowsDevice

HOST_DRIVERS = {P.LINUX: LinuxDevice, P.MACOS: MacDevice, P.WINDOWS: WindowsDevice}
ONLINE_TIMEOUT = 150     # a freshly paired machine shows Online (heartbeat; offline-after is 90 s)


def make(platform, label, host, log):
    if platform in P.CONTAINERS:
        return ContainerDevice(label, platform, host, log)
    return HOST_DRIVERS[platform](label, platform, host, log)


def ensure_clean(t, device):
    """A fresh device has no pb and no state. What a finished run left on a machine nobody holds is removed
    (`pb uninstall`, then by hand) and recorded; a machine that stays dirty is rejected. Only on a listed machine."""
    guard.require_wipeable(getattr(device, 'host', None))
    found = device.leftovers()
    if not found:
        return
    t.note(f'cleaned {device.label}', '; '.join(found)[:800])
    removed = device.uninstall()
    if removed.code or device.leftovers():
        device.purge()
    remaining = device.leftovers()
    if remaining:
        raise V.SetupError(f'earlier pb state would not go: {remaining}')


def acquire(t, role, platform, among=None):
    """The one place a cell claims a machine, Macs included. A Mac is the scarcest: it is never held while the cell waits
    for another machine. Every other one (the browser runner, peers) is claimed before it, and nothing is claimed after
    it, a second Mac included. A cell that asks anyway is a harness bug and gets nothing. So macOS rows claim the machine
    of their platform last.

    `among`: the only machines that will do (a row that needs a machine in a given place; Linux only). Such a machine is
    not part of the cell's Linux reservation and is claimed before it, so that the browser runner never lands on it: the
    row claims its placed machines first, always in the same order, and its need is declared as placed:N."""
    if t.last_host:
        raise V.SetupError(f'harness bug: {t.test.id} asks for a {platform} machine ({role}) while it holds '
                           f'{t.last_host.what}: claim every other machine first and that one last')
    if platform not in P.HOSTS + P.CONTAINERS:
        raise V.SetupError(f'no machine for platform {platform!r}')
    if among is not None:
        if platform != P.LINUX:
            raise V.SetupError(f'harness bug: only a Linux machine can be asked for by name, not {platform}')
        if t.linux_hosts is not None:
            raise V.SetupError(f'harness bug: {t.test.id} asks for a placed machine after its Linux reservation')

    def prepare(name, role=role, platform=platform):
        label = f'{role}-{name}' if platform not in P.CONTAINERS else f'{role}-{platform}-{name}'
        host = claims.golden_host(name)
        if platform == P.WINDOWS:
            device = make(platform, label, host, lambda result: t.command(label, result))
            if not device.probe():
                raise V.SetupError('does not answer over ssh')
        else:
            if not host.probe():
                raise V.SetupError('does not answer over ssh')
            device = make(platform, label, host, lambda result: t.command(label, result))
        guard.require_wipeable(host)
        # before ensure_clean below, which may already remove pb: every removal saves pb's logs into this cell first
        device.keep_logs = functools.partial(removal_logs.save, t)
        if platform in P.CONTAINERS:
            check = host.run(f'{device.docker} info --format {{{{.ServerVersion}}}}', timeout=90)
            if check.code:
                raise V.SetupError(f'docker is not usable: {check.output[-300:]}')
        else:
            netblock.sweep(host, name, t.log)  # a block an earlier cell left: lifted and verified, or not this machine
            ensure_clean(t, device)
        return device

    def reservable(name):
        """What this cell asks of any Linux machine it reserves: a clean one, with docker when it runs containers."""
        device = prepare(name, 'reserve', P.LINUX)
        if t.platform in P.CONTAINERS:
            check = device.host.run(f'{ContainerDevice.docker} info --format {{{{.ServerVersion}}}}', timeout=90)
            if check.code:
                raise V.SetupError(f'docker is not usable: {check.output[-300:]}')

    if among is None:
        reserve_linux(t, reservable)  # before the first machine of any platform: nothing is held while it queues
    linux = claims.served_by(platform) == P.LINUX
    if linux and among is None and t.linux_hosts:
        # a reboot cell's `reboot` machines come first: the browser runner takes the last, leaving them to the devices
        claim = t.linux_hosts.pop(-1 if role == 'browser' else 0)
        try:
            device = prepare(claim.name)
        except BaseException:
            claim.release()  # it passed when reserved: the cell ends here and frees the rest, never waits holding them
            raise
    else:
        if linux and among is None and claims.linux_need(t.test, t.platform):
            t.log(f'harness bug: {t.test.id} claims more Linux machines than its needs declare ({role})')
        [(claim, device)] = claims.claim(platform, 1, prepare, claims.held(t.runner_wait), t.log, among=among)
    t.log(f'claimed {claim.name} as {device.label}')

    def release():
        try:
            uninstall.check(t, device)  # first: on the machine as the test left it
        finally:
            try:
                device.cleanup()
            finally:
                removal_logs.save_after(t, device)  # while it is still held
                stuck = netblock.pending(host=claim.name)
                if stuck:  # the cell's own cleanup could not lift a block: not a clean machine, so not handed back
                    claim.keep('a network block on it is not verified removed')
                    raise AssertionError(netblock.loud(stuck[0], 'the machine was not handed back'))
                claim.release()

    def record_problem(what, text):
        path = t.dir / f'problem-{device.label}-{secrets.token_hex(2)}.log'
        path.write_text(t.redact(text), encoding='utf-8')
        t.note(f'{what} on {device.label}', f'{path.name}: {text[:700]}')

    device.record_problem = record_problem
    seen_logs = set()

    def ignored_log(path):
        """A plain log left by pb's removal is no failure (platforms/base.py): it stays visible in the evidence."""
        if path in seen_logs:
            return
        seen_logs.add(path)
        line = f'ignored plain log: {path}'
        t.log(f'{device.label}: {line}')
        try:
            directory = t.dir / 'evidence'
            directory.mkdir(exist_ok=True)
            with open(directory / f'ignored-plain-logs-{device.label}.log', 'a', encoding='utf-8') as out:
                out.write(t.redact(line) + '\n')
        except OSError as problem:
            t.log(f'could not keep {line}: {problem}')
        if len(seen_logs) == 1:
            t.note(f'ignored_plain_logs_{device.label}', 'see evidence/ignored-plain-logs-%s.log' % device.label)

    device.ignored_log = ignored_log
    t.devices.append(device)
    t.cleanup(release, f'clean and free {device.label}')
    if platform == P.MACOS:
        t.hold_last(f'the Mac {claim.name}', device, release)
    if os.environ.get('E2E_BUILD'):
        t.note('build_sha', build.info()['commit'])
    return device


def reserve_linux(t, prepare):
    """Once per cell: all its Linux machines, taken together. Those it never uses are freed by its first cleanup, which
    runs last."""
    if t.linux_hosts is not None:
        return
    count = claims.linux_need(t.test, t.platform)
    found = claims.claim(P.LINUX, count, prepare, claims.queued(t.runner_wait), t.log) if count else []
    held = [claim for claim, _ in found]
    t.linux_hosts = list(held)
    if held:
        t.cleanup(lambda: claims.release(held, t.log), 'free reserved Linux machines the cell never used')


def published():
    return os.environ.get('E2E_CONTAINER_INSTALL') == 'published'


def published_install(t, device, url, user=None, **how):
    """The published installer on `device` (as `user` in a container), with the revision that ran noted in the result
    per kind of user, whether or not the install worked."""
    if user:
        how['user'] = user
    done = device.install_published(url, **how)
    kind = 'user' if user or device.os != 'container' else 'root'
    t.note(f'installer_sha256_{kind}', done.installer_sha256 or 'unavailable')
    return done


def published_paired_install(t, device, url, name, token, environment=None):
    """The console's Add-machine command in PowerShell (console/lib/enrollment.ts installCommand): $env:PB_TOKEN and
    $env:PB_NAME, then `irm URL | iex`, which installs and pairs in one go. (Without a token the one-liner ends in
    `pb login`, which waits for someone to approve it.) The token travels as every secret does here, inside the script
    sent on ssh's stdin, never on a command line or in the logged command; it is registered before it travels, and
    the answer is redacted before anything can cut or quote it."""
    t.secret(token)
    done = published_install(t, device, url, environment=dict(environment or {}, PB_TOKEN=token, PB_NAME=name))
    done.stdout, done.stderr = t.redact(done.stdout), t.redact(done.stderr)
    if done.code == 0:
        device.name = name
    return done


def install(t, device):
    """The build under test (or, in a published run, the one-liner in a stock image)."""
    if device.platform in P.CONTAINERS and published():
        release = build.check_published(t)
        t.note('install', f'published {release}')
        return published_install(t, device, config.install_url())
    t.note('install', 'build')
    return device.install_build(build.manifest())


def find_machine(account, name):
    """The account's machine record named `name`, or None."""
    for item in account.machines():
        if name in (item.get('alias'), item.get('name')):
            return item
    return None


def wait_online(t, account, name, timeout=ONLINE_TIMEOUT, error=V.CheckFailed):
    def probe():
        machines = account.machines()
        item = next((m for m in machines if name in (m.get('alias'), m.get('name'))), None)
        if item and item.get('online') is True:
            return item
        # A miss names what the list holds (alias, name, id), so a server or listing bug shows in the transcript.
        listed = [(m.get('alias'), m.get('name'), m.get('id')) for m in machines]
        raise AssertionError(f'{name}: ' + (f'not in the machine list {listed}' if not item else
                                             f'online={item.get("online")} state={item.get("state")}'))
    return t.wait_until(probe, timeout, f'machine {name} Online', interval=3.0, error=error)


def provision(t, device, account, name):
    """Install the build under test, pair to `account` under `name`, and wait until the account sees it Online."""
    if device.os == 'container':
        device.hostname = name  # `docker run --hostname`, which the foreground enrollment names the machine after
    install(t, device).ok()
    token = t.secret(account.enrollment_token())
    device.pair(name, token).ok()
    item = wait_online(t, account, name)
    device.name = name
    device.machine_id = item.get('id') or device.machine_id
    t.log(f'{device.label} is Online as {name} ({device.machine_id})')
    return device
