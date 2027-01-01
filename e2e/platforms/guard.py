"""Which machines the harness may wipe: only those of the machine list (core/machines.py). Fails closed: anything else is
refused, and nothing is executed on it. Two layers no caller can leave out:
  1. every Device subclass's uninstall, purge and cleanup, and ensure_clean, first demand a host claimed from the list;
  2. the claimed name and the ssh alias it is reached by must be one line of the list, as it reads now.
"""
import functools
import subprocess

from e2e.core import machines, verdict as V

DESTRUCTIVE = ('uninstall', 'purge', 'cleanup')


def refuse(machine, why):
    raise V.SetupError(f'refusing {machine}: {why} (only the machines listed in {machines.path()} are used)')


def require_alias(alias):
    """An alias that would be read by ssh as an option is none."""
    if not isinstance(alias, str) or not alias or alias.startswith('-'):
        refuse(repr(alias)[:80], 'that is not an ssh alias')


def configured_hostname(alias):
    """The HostName ssh would connect to for `alias`, from the local ssh configuration. Connects nowhere."""
    try:
        done = subprocess.run(['ssh', '-G', alias], capture_output=True, text=True, timeout=30, check=False,
                              stdin=subprocess.DEVNULL)
    except (OSError, subprocess.TimeoutExpired) as problem:
        refuse(alias, f'its ssh configuration cannot be read: {type(problem).__name__}')
    for line in done.stdout.splitlines():
        key, _, value = line.partition(' ')
        if key == 'hostname' and value and not done.returncode:
            return value
    refuse(alias, 'its ssh configuration cannot be read')


def require_golden(name, alias):
    """Local checks only (nothing runs on the machine): `name` as claimed, reached as `alias`."""
    if not isinstance(name, str) or not name:
        refuse(repr(alias)[:80], 'it was not claimed')
    machine = machines.read().get(name)
    if machine is None:
        refuse(name, 'it is not in the list')
    if machine.alias != alias:
        refuse(name, 'it is reached only by the ssh alias on its line')


def require_wipeable(host):
    """Before anything that changes or destroys state: `host` (an SshHost) was claimed as a machine of the list."""
    require_golden(getattr(host, 'claimed_as', None), getattr(host, 'alias', None))


def wipes(method):
    """A Device method that destroys state: refused unless the device's host is a claimed one."""
    @functools.wraps(method)
    def guarded(device, *args, **kwargs):
        require_wipeable(getattr(device, 'host', None))
        return method(device, *args, **kwargs)
    guarded.wipe_guarded = True
    return guarded
