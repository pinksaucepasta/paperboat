"""The machines of a packed cell (plan.cell_env): containers on a pool host the cell shares with others
(hostbudget.Place), each with its own network address, hostname and ssh host keys, removed with the cell.

A cell whose rows allow it gets pb's container mode (platforms/container.py PackedDevice); one whose rows install the
system services gets a privileged systemd container reached over ssh (tools/device-smoke/boxpool.sh `box`), which the
harness drives exactly as a Linux host."""
import secrets
import subprocess
import time
from pathlib import Path

from e2e.core import config, platforms as P, verdict as V
from e2e.fixtures import pool
from e2e.platforms import ssh
from e2e.platforms.container import ContainerDevice, PackedDevice
from e2e.platforms.linux import LinuxDevice


# the file boxpool.sh pins each box's ssh host key in (its KNOWN), under the box's name
BOX_KNOWN_HOSTS = Path.home() / '.ssh' / 'boxpool_known_hosts'


def forget_host_key(device):
    """After a row changed a box's sshd host keys on purpose: the controller still pins the old key, so ssh would refuse
    the box from then on. Anything that is not a box: nothing to do."""
    if not getattr(device, 'box_on', None):
        return
    done = subprocess.run(['ssh-keygen', '-q', '-f', str(BOX_KNOWN_HOSTS), '-R', device.host.claimed_as],
                          capture_output=True, text=True, timeout=30, check=False, stdin=subprocess.DEVNULL)
    if done.returncode:
        raise V.SetupError(f'could not forget the old host key of {device.host.claimed_as}: {done.stderr[-300:]}')


def boxpool(*arguments, timeout=900):
    return subprocess.run(['bash', str(config.DEVICE_SMOKE / 'boxpool.sh'), *arguments], capture_output=True, text=True,
                          timeout=timeout, check=False, stdin=subprocess.DEVNULL)


def machine(platform, label, host, kind, log):
    """The device for one Place on `host`. A container device is made by its first use (create); a box is made here."""
    if platform in P.CONTAINERS:
        return ContainerDevice(label, platform, host, log)
    if kind == 'plain':
        return PackedDevice(label, P.UBUNTU, host, log)
    for attempt in range(ssh.REFUSED_RETRIES + 1):
        name = f'{pool.CELL_BOX_PREFIX}{secrets.token_hex(5)}'
        try:
            done = boxpool('box', host.alias, name)
        except subprocess.TimeoutExpired:
            drop_box(host.alias, name)
            raise V.SetupError(f'no systemd container on {host.alias} within 900s') from None
        if not done.returncode:
            break
        drop_box(host.alias, name)
        said = done.stdout + done.stderr
        # boxpool.sh's plain ssh met the busy jump host's channel refusal (ssh.REFUSED; golden G-35 windows #1,
        # 2026-12-17): the box is dropped and made again, as SshHost.run asks that refusal again
        if attempt < ssh.REFUSED_RETRIES and all(text.decode() in said for text in ssh.REFUSED):
            time.sleep(ssh.REFUSED_BACKOFF)
            continue
        raise V.SetupError(f'could not start a systemd container on {host.alias}: {said[-800:]}')
    device = LinuxDevice(label, P.LINUX, pool.golden_host(name), log)
    device.box_on = host.alias
    return device


def drop_box(host, name):
    """-> what went wrong, or ''."""
    done = boxpool('unbox', host, name, timeout=300)
    return '' if not done.returncode else (done.stdout + done.stderr)[-500:] or f'exit {done.returncode}'


def drop(device):
    """After the device's own cleanup: a box goes with it (a container device already removed itself)."""
    if getattr(device, 'box_on', None):
        problem = drop_box(device.box_on, device.host.claimed_as)
        if problem:
            raise AssertionError(f'LEFT BEHIND on {device.box_on}: the container {device.host.claimed_as}: {problem}')
