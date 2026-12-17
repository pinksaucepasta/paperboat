"""t.device and t.machine: a freshly claimed, clean machine per role, and the build under test paired on it."""
import functools
import os
import re
import secrets
import time

from e2e.core import config, platforms as P, verdict as V
from e2e.fixtures import blacksmith, build, durations, hostbudget, hostmark, modal_host, netblock, packed, pool, removal_logs, uninstall
from e2e.platforms import guard
from e2e.platforms.container import ContainerDevice
from e2e.platforms.linux import LinuxDevice
from e2e.platforms.macos import MacDevice
from e2e.platforms.modal import ModalDevice
from e2e.platforms.windows import WindowsDevice

HOST_DRIVERS = {P.LINUX: LinuxDevice, P.MACOS: MacDevice, P.WINDOWS: WindowsDevice}
ONLINE_TIMEOUT = 150     # a freshly paired machine shows Online (heartbeat; offline-after is 90 s)
# (cell tag, host) -> epoch until which the host's first lease check proved the cell's need. A host reserved minutes
# before its use (the cell's shared setup ran in between) owes only what is left of that, not a fresh need: a 1952 s
# circlepool host reserved for 1800 s was refused 286 s later at 1666 s (golden GROUP-pair windows #3, 2026-12-17).
PROMISED = {}


def make(platform, label, host, log):
    if platform in P.CONTAINERS:
        return (ModalDevice if modal_host.is_modal(host.claimed_as) else ContainerDevice)(label, platform, host, log)
    return HOST_DRIVERS[platform](label, platform, host, log)


def ensure_clean(t, device):
    """A fresh device has no pb and no state. What a finished lane left on a runner nobody holds is removed
    (`pb uninstall`, then by hand) and recorded; a machine that stays dirty is rejected. Only on a golden host."""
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


def acquire(t, role, platform, among=None, unused=False):
    """The one place a cell claims a machine, Macs included. A Mac is scarce and a Blacksmith VM (macOS or Windows) is
    paid by the minute: neither is ever held while the cell waits for another host. Every other host (the browser
    runner, peers) is claimed before it, and nothing is claimed after it, a second Mac included. A cell that asks anyway
    is a harness bug and gets nothing. So macOS and Windows rows claim the machine of their platform last.

    `among`: the only machines that will do (a row that needs a host in a given place; Linux only). Such a host is not
    part of the cell's Linux reservation and is claimed before it, so that a shared browser host never lands on it: the
    row claims its placed hosts first, always in the same order, and its need is declared as placed:N.

    `unused`: only a Mac or Windows host with no sign that pb was ever installed on it (fixtures/hostmark.py); a used
    one, or one that cannot say, is released untouched and another is claimed."""
    if t.last_host:
        raise V.SetupError(f'harness bug: {t.test.id} asks for a {platform} machine ({role}) while it holds '
                           f'{t.last_host.what}: claim every other host first and that one last')
    if platform not in pool.POOLS:
        raise V.SetupError(f'no device pool for platform {platform!r}')
    if among is not None:
        if platform != P.LINUX:
            raise V.SetupError(f'harness bug: only a Linux host can be asked for by name, not {platform}')
        if t.linux_hosts is not None:
            raise V.SetupError(f'harness bug: {t.test.id} asks for a placed host after its Linux reservation')
    if unused and platform not in (P.MACOS, P.WINDOWS):
        raise V.SetupError(f'harness bug: only a Mac or Windows host says whether it was used, not {platform}')
    purpose = f'golden {t.test.id} {t.platform}#{t.copy} {t.tag} {role} {platform}'  # the cell, then this machine
    need = durations.lease_need(t.test, t.platform)  # every runner of the cell, the browser's too
    lease_ends = {}  # name -> epoch its lease ends; None for a static host

    def check_lease(host, name):
        promised = PROMISED.get((t.tag, name))
        left = pool.require_lease(host, name, need if promised is None else max(0, int(promised - time.time())), t.log)
        PROMISED.setdefault((t.tag, name), time.time() + durations.capped_for(name, need))
        lease_ends[name] = None if left is None else time.time() + left

    def prepare(name, role=role, platform=platform, clean=True):
        label = f'{role}-{name}' if platform not in P.CONTAINERS else f'{role}-{platform}-{name}'
        host = pool.golden_host(name)  # refused names run nothing at all
        if platform == P.WINDOWS:
            device = make(platform, label, host, lambda result: t.command(label, result))
            if not device.probe():
                raise V.SetupError('does not answer over ssh')
        else:
            if not host.probe():
                raise V.SetupError('does not answer over ssh')
            device = make(platform, label, host, lambda result: t.command(label, result))
        guard.require_wipeable(host)  # an az- machine says who it is before anything else touches it
        # before ensure_clean below, which may already remove pb: every removal saves pb's logs into this cell first
        device.keep_logs = functools.partial(removal_logs.save, t)
        if platform not in P.CONTAINERS:
            netblock.sweep(host, name, t.log)  # a block an earlier cell left: lifted and verified, or not this host
        check_lease(host, name)
        if platform in P.CONTAINERS:
            check = host.run(f'{device.docker} info --format {{{{.ServerVersion}}}}', timeout=90)
            if check.code:
                raise V.SetupError(f'docker is not usable: {check.output[-300:]}')
        elif clean:
            if platform in (P.MACOS, P.WINDOWS):
                if unused:
                    hostmark.require_unused(device)  # before ensure_clean, which removes what would say so
                hostmark.mark(device, purpose)  # before anything is cleaned or installed on it
            ensure_clean(t, device)
        return device

    def reservable(claim):
        """What this cell asks of any Linux host it reserves: a clean one, with docker when it runs containers. A shared
        browser host is cleaned only by the cell that opened it: nothing is removed under another cell's feet."""
        slot = isinstance(claim, hostbudget.Slot)
        device = prepare(claim.name, 'reserve', P.LINUX, clean=not slot or claim.first)
        if isinstance(claim, blacksmith.VM):
            normalise_home(t, device.host)
            regenerate_ssh_host_keys(t, device.host)
        if slot:
            claim.set_lease(lease_ends[claim.name])
            if claim.first:
                claim.set_memory(memory_kb(device.host))
        if isinstance(claim, hostbudget.Place) or (t.platform in P.CONTAINERS and not slot):
            limits = f'{hostbudget.PACK_SYSCTL} && ' if isinstance(claim, hostbudget.Place) else ''
            check = device.host.run(f'{limits}{ContainerDevice.docker} info --format {{{{.ServerVersion}}}}', timeout=90)
            if check.code:
                raise V.SetupError(f'docker is not usable: {check.output[-300:]}')

    if among is None:
        reserve_linux(t, need, reservable)  # before the first host of any platform: nothing is held while it queues
    linux = pool.POOLS[platform] == hostbudget.LINUX
    shared = False  # a slot on a browser host that other cells use too
    reserved = t.linux_hosts or []
    # a slot is the browser's alone; with a host per cell (E2E_BROWSER_SLOTS=1) the browser takes a reserved host
    places = [claim for claim in reserved if isinstance(claim, hostbudget.Place)]
    slots = [claim for claim in reserved if isinstance(claim, hostbudget.Slot) and claim not in places]
    hosts = [claim for claim in reserved if claim not in slots and claim not in places]
    wanted = next(iter(slots if role == 'browser' and slots else hosts), None)

    def packed_machine(name):
        host = pool.golden_host(name)
        if not host.probe():
            raise V.SetupError('does not answer over ssh')
        check_lease(host, name)
        label = f'{role}-{name}-{secrets.token_hex(2)}'
        device = packed.machine(platform, label, host, hostbudget.packing(), lambda result: t.command(label, result))
        device.keep_logs = functools.partial(removal_logs.save, t)
        return device

    if among is None and role != 'browser' and modal_host.wants(platform, t.test):  # the browser runner needs Playwright's pool host
        claim = modal_host.take(t, platform, need, purpose)  # a sandbox of its own: no pool host, nothing shared
        try:
            device = prepare(claim.name)
        except BaseException:
            claim.release()
            raise
    elif linux and places and among is None and role != 'browser':
        claim = places[0]
        reserved.remove(claim)
        try:
            device = packed_machine(claim.name)
        except BaseException:
            claim.release()
            raise
    elif linux and wanted and among is None:
        claim = wanted
        reserved.remove(claim)
        shared = isinstance(claim, hostbudget.Slot)
        try:
            device = prepare(claim.name, clean=not shared)
        except BaseException:
            claim.release()  # it passed when reserved: the cell ends here and frees the rest, never waits holding them
            raise
    else:
        if linux and among is None and hostbudget.linux_need(t.test, t.platform):
            t.log(f'harness bug: {t.test.id} claims more Linux hosts than its needs declare ({role})')
        on_demand = blacksmith.OnDemand(t, platform, need, purpose) if platform in blacksmith.KIND else None
        claim, device = pool.claim_prepared(pool.POOLS[platform], need, purpose, prepare, log=t.log,
                                            patience=t.runner_wait, on_demand=on_demand, among=among)
    t.log(f'claimed {claim.name} as {device.label}')
    paid = isinstance(claim, blacksmith.VM)
    answers = device.probe if platform == P.WINDOWS else device.host.probe
    watch = pool.RunnerWatch(claim.name, lease_ends[claim.name], answers, t.log)
    t.watch_runner(watch)

    def release():
        if shared:  # nothing of the host is this cell's but its directory (fixtures/browser.py removes it first)
            return claim.release()
        try:
            uninstall.check(t, device, watch)  # first: on the machine as the test left it
        finally:
            try:
                device.cleanup()
            finally:
                removal_logs.save_after(t, device)  # while it is still held
                # a box has a name of its own, which its block records carry
                stuck = netblock.pending(host=device.host.claimed_as if getattr(device, 'box_on', None) else claim.name)
                if stuck:  # the cell's own cleanup could not lift a block: not a clean host, so not handed back
                    claim.keep('a network block on it is not verified removed')
                    raise AssertionError(netblock.loud(stuck[0], 'the host was not handed back'))
                try:
                    packed.drop(device)
                except BaseException:
                    claim.keep('its container could not be removed')
                    raise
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
    if not shared:  # a shared host's logs and processes are other cells' too: no evidence of the host is taken
        t.devices.append(device)
    t.cleanup(release, f'leave the shared browser host {claim.name}' if shared else f'clean and free {device.label}')
    if platform == P.MACOS or (paid and claim.entry['os'] != 'linux'):  # a Linux VM is one of several: freed with the cell's hosts
        what = f'the Blacksmith VM {claim.name}' if paid else f'the Mac {claim.name}'
        t.hold_last(what, device, release, claim if paid else None)
    if os.environ.get('E2E_BUILD'):
        t.note('build_sha', build.info()['commit'])
    return device


# A Blacksmith VM's image leaves $HOME, ~/.config and others world-writable (mode 777), which pb's service and socket
# checks (cli/internal/ownerpath: every ancestor of a private directory must be ours or root's and not writable by another
# account) rightly refuse. A pool host has them as a login makes them. So a VM gets what a pool host has before pb is
# installed: no group or other write on the directories of $HOME that pb's directories live under; then every ancestor of
# what pb creates is checked the way the product does, so an unfixable one is named now and not by `pb install`.
NORMALISE_HOME = r'''set -u
me=$(id -u)
for d in "$HOME" "$HOME/.config" "$HOME/.local" "$HOME/.local/share" "$HOME/.local/state" "$HOME/.cache"; do
  if [ -d "$d" ] && [ ! -L "$d" ] && [ "$(stat -c %u "$d")" = "$me" ]; then chmod go-w "$d" || true; fi
done
find "$HOME" -maxdepth 3 -type d -user "$me" -perm /022 -exec chmod go-w {} + 2>/dev/null || true
bad=''
for leaf in "$HOME/.config/paperboat" "$HOME/.local/state/paperboat" "$HOME/.local/share/paperboat" "$HOME/.cache/paperboat"; do
  p=$(dirname "$leaf")
  while :; do
    if [ -d "$p" ]; then
      mode=$(stat -c %a "$p"); owner=$(stat -c %u "$p")
      if { [ "$owner" != "$me" ] && [ "$owner" != 0 ]; } || { [ $((0$mode & 2)) != 0 ] && ! { [ "$owner" = 0 ] && [ $((0$mode & 01000)) != 0 ]; }; }; then
        bad="$bad $p(owner $owner mode $mode)"
      fi
    fi
    [ "$p" = / ] && break
    p=$(dirname "$p")
  done
done
echo "PBE2E-HOME-NORMALISED bad:${bad:- none} home=$(stat -c %a "$HOME") config=$(stat -c %a "$HOME/.config" 2>/dev/null || echo -)"
[ -z "$bad" ]
'''


# The Blacksmith image is cloned: every VM has the same /etc/ssh/ssh_host_* keys, and pb refuses to publish managed ssh
# for a second machine with the same identity (server ssh_host_key_in_use; "SSH host keys are identical to ..."). The
# GitHub-hosted pool hosts have keys of their own (checked on four of them), so only a VM gets new ones. The harness
# reaches the host through the runner's own sshd on 127.0.0.1:2222 (linuxpool.yml): neither its process nor its host key
# is touched, and it is not the service restarted here.
REGENERATE_HOST_KEYS = r'''set -u
sudo -n rm -f /etc/ssh/ssh_host_* || exit 1
sudo -n ssh-keygen -A >/dev/null || exit 1
for unit in ssh sshd; do
  if systemctl is-active --quiet "$unit" 2>/dev/null; then sudo -n systemctl restart "$unit" || exit 1; fi
done
test -s /etc/ssh/ssh_host_ed25519_key.pub || exit 1
echo "PBE2E-SSH-HOSTKEYS-REGENERATED $(ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub | cut -d' ' -f2)"
'''


def regenerate_ssh_host_keys(t, host):
    """Give a Blacksmith VM sshd host keys of its own, before pb is installed; logged. SetupError (the VM is
    destroyed) when it cannot."""
    done = host.run(REGENERATE_HOST_KEYS, timeout=120)
    last = (done.output or '').strip().splitlines()[-1:] or ['']
    t.log(f'Blacksmith VM system sshd host keys regenerated (exit {done.code}): {last[0]}'[:600])
    if done.code:
        raise V.SetupError(f'the Blacksmith VM\'s ssh host keys cannot be regenerated: {done.output[-300:]}'[:600])


def normalise_home(t, host):
    """Make a Blacksmith VM's home what pb's directory checks accept (above); logged. SetupError (the VM is destroyed)
    when an ancestor of pb's directories is still one another account could change."""
    done = host.run(NORMALISE_HOME, timeout=90)
    last = (done.output or '').strip().splitlines()[-1:] or ['']
    t.log(f'Blacksmith VM home normalised for pb\'s directory checks (exit {done.code}): {last[0]}'[:600])
    if done.code:
        raise V.SetupError(f'the Blacksmith VM\'s home cannot be made private: {last[0]}'[:600])


def memory_kb(host):
    """The host's MemTotal in kB, or None when it cannot be read."""
    done = host.run('grep MemTotal: /proc/meminfo', timeout=60)
    found = re.search(r'^MemTotal:\s+(\d+) kB', str(done.output), re.MULTILINE)
    return int(found.group(1)) if done.code == 0 and found else None


def reserve_linux(t, need, prepare):
    """Once per cell: all its Linux hosts, taken together (fixtures/hostbudget.py). Those it never uses are freed by
    its first cleanup, which runs last."""
    if t.linux_hosts is not None:
        return
    count = hostbudget.linux_need(t.test, t.platform)
    if not count:
        t.linux_hosts = []
        return
    browser = hostbudget.wants_browser(t.test)
    machines, weight = 0, 1
    if hostbudget.packing():  # the cell's machines are containers on shared hosts; only the browser keeps its own
        machines, count = count - int(browser), int(browser)
        weight = 1 if t.platform in P.CONTAINERS else hostbudget.UNITS[hostbudget.packing()]
    purpose = f'golden {t.test.id} {t.platform}#{t.copy} {t.tag} linux x{count}'
    packed_places = {'machines': machines, 'weight': weight} if machines else {}
    claims = list(hostbudget.reserve(t, count, need, purpose, prepare, browser=browser, **packed_places))
    t.linux_hosts = claims
    t.cleanup(lambda: hostbudget.release(claims, t.log), 'free reserved Linux hosts the cell never used')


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
