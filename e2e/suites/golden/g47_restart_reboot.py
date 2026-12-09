"""G-47: a daemon restart, a host reboot and sleep/wake leave exec, ssh and the machine working.

Wraps tools/device-smoke exec_ssh_after_restart.py (exec and ssh to self and peer, each from its own cold daemon) on every
claimed host, tunnel_reboot.py (a public tunnel and the machine survive a Windows reboot) on the Windows host, and a plain
reboot of the other host: the boot id changes, the host answers, pb doctor is healthy and exec works again. Sleep/wake is
recorded as SKIP: no runner here can put a claimed host to sleep and wake it from the controller. Each reboot runs last;
the row reboots its own claimed hosts only, so it is OWN."""
from e2e.core import platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import pool, smoke_g47 as smoke
from e2e.suites.golden import common

BOOT_ID = 'sysctl -n kern.boottime 2>/dev/null || cat /proc/sys/kernel/random/boot_id'
REBOOT = {P.LINUX: 'sudo -n systemctl reboot', P.MACOS: 'sudo -n shutdown -r now'}
SLEEP_WAKE_SKIP = ('SKIP: sleep/wake is not run. The Linux hosts are cloud VMs that cannot suspend, and the macOS and '
                   'Windows runners have no wake path the controller can drive (no wake-on-LAN, no console), so a sleep '
                   'would strand the cell\'s own machine. Presence flip and keep-awake are covered by machine_lifecycle.py '
                   'availability (F2-06) and xpc_daily.py.')
REBOOT_BOUND = 360  # seconds for the host to go down and answer again; with HEALTHY_BOUND a reboot is within the 10 min target
HEALTHY_BOUND = 240  # seconds for pb doctor to be healthy after the host answers


def plain_host(devices):
    """The machine the plain reboot step reboots: the first one that is not Windows (the Windows host reboots inside
    tunnel_reboot.py). A Linux or macOS cell's first machine; a Windows cell's Linux peer."""
    return next(device for device in devices if not device.is_windows)


def survives_reboot(device, tagged=None):
    """True when the machine's host comes back after a reboot: a static host tagged `reboot` (fixtures/pool.py). A pool
    runner's job ends when it reboots, so it is never rebooted: that reboot is reported as not covered (SETUP-FAIL)."""
    name = getattr(getattr(device, 'host', None), 'claimed_as', None) or getattr(device, 'claimed_as', None)
    return bool(name) and name in (pool.reboot_hosts() if tagged is None else tagged)


def other(devices, device):
    """The machine that is not `device` (the peer its exec and ssh legs run to)."""
    return next(candidate for candidate in devices if candidate is not device)


@golden('G-47', title='daemon restart, host reboot and sleep/wake: exec and ssh survive, the machine comes back healthy',
        platforms=P.HOSTS,
        asserts=['after each daemon restart, `pb exec` and `pb ssh` to the machine itself and to its peer work within 5 s and 10 s, '
                 'answered by the remote side (exec_ssh_after_restart.py)',
                 'Windows: a public tunnel created before a reboot serves its URL again, with the same id, and the Windows service '
                 'set is Running/Automatic, doctor healthy and the machine online after the reboot (tunnel_reboot.py)',
                 'Linux or macOS: the host reboots by itself, the boot id changes, it answers within 6 min, `pb doctor` is healthy '
                 'within 4 min and exec and ssh from its peer work again',
                 'the enrolled identity is unchanged by the restarts and the reboot',
                 'sleep/wake is recorded as SKIP with its reason, never as PASS'],
        timeout=3600, needs=['account', 'devices:2'],
        breaks={'target-offline': 'the peer is taken offline before the restart checks',
                'reboot-skipped': 'the reboot command is never sent, so the boot id never changes'})
def run(t):
    account = t.account()
    directions = common.pairs(t, account)
    devices = list(dict.fromkeys(device for pair in directions for device in pair))
    with t.setup('copy the smoke checks to the claimed machines'):
        staged = {device.label: smoke.stage(device, 'exec_ssh_after_restart') for device in devices}
    if t.broken('target-offline'):
        directions[0][1].go_offline()

    for client, target in directions:
        label = f'{client.platform} -> {target.platform}'
        with t.step(f'exec and ssh work after each daemon restart ({label})', independent=True):
            found = smoke.run(t, client, staged[client.label], 'exec_ssh_after_restart', [target.name],
                              'exec-ssh-after-restart', 400)
            t.equal(found.get('deadline_s', {}).get('exec'), 5, 'exec deadline the check measured against (s)')
            if not client.is_windows:
                t.equal(found.get('enrollment_unchanged'), True, 'enrolled identity unchanged')

    not_covered = []  # reboots of hosts that would not come back: never sent, the cell ends SETUP-FAIL naming them
    windows = next((device for device in devices if device.is_windows), None)
    if windows is not None and not survives_reboot(windows):
        not_covered.append(f'the Windows reboot ({windows.label} is no reboot host)')
    elif windows is not None:
        with t.step('a public tunnel and the Windows machine survive a reboot (tunnel_reboot.py)'):
            found = smoke.run(t, windows, '', 'tunnel_reboot', [], 'tunnel-reboot', 1500, judged=smoke.outcome)
            t.check(found.get('boot_post') != found.get('boot_pre'), 'the Windows boot time did not change')
            t.check(bool(found.get('tunnel_id')), 'the tunnel id was not reported')

    host = plain_host(devices)
    if not survives_reboot(host):
        not_covered.append(f'the {host.platform} reboot ({host.label} is no reboot host)')
        report_not_covered(t, not_covered)
        return
    with t.step(f'the {host.platform} host reboots and answers again ({host.label})'):
        before = host.sh(BOOT_ID, timeout=30).output.strip()
        t.check(before, 'the boot id could not be read before the reboot')
        if not t.broken('reboot-skipped'):
            host.sh(f'(sleep 3; {REBOOT[host.platform]}) >/dev/null 2>&1 </dev/null &', timeout=30)

        def new_boot():
            result = host.sh(BOOT_ID, timeout=20)
            return result.code == 0 and bool(result.output.strip()) and result.output.strip() != before

        t.wait_until(new_boot, REBOOT_BOUND, f'{host.label} answers with a new boot id', interval=5)
        t.note('reboot_boot_id_changed', True)

    with t.step(f'pb doctor is healthy and exec and ssh work after the reboot ({host.label})'):
        t.wait_until(lambda: host.pb('doctor', '--json', timeout=120).code == 0, HEALTHY_BOUND,
                     f'pb doctor healthy on {host.label}', interval=10)
        found = smoke.run(t, host, staged[host.label], 'exec_ssh_after_restart', [other(devices, host).name],
                          'exec-ssh-after-restart', 400)
        t.equal(found.get('enrollment_unchanged'), True, 'enrolled identity unchanged by the reboot')

    report_not_covered(t, not_covered)


def report_not_covered(t, not_covered):
    t.note('sleep_wake', SLEEP_WAKE_SKIP)
    t.log(SLEEP_WAKE_SKIP)
    if not_covered:
        t.note('reboot_not_covered', '; '.join(not_covered))
        raise V.SetupError('not covered: ' + '; '.join(not_covered) + '. Only static hosts tagged `reboot` (Azure VMs) '
                           'come back from a reboot; none was claimed for it')
