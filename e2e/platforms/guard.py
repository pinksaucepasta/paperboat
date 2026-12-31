"""Which machines the harness may claim and wipe. Fails closed: anything not proven golden is refused.

The machines named by `live_hosts` (development targets, outside the repository) run live installations: cleaning,
uninstalling or purging one destroys real state. Golden devices are only
  * pool runners, claimed and reached under exactly `linuxpool-N`, `circlepool-N`, `macpool-N` or `winpool-N`, and
  * our dedicated test machines, whose board name starts `az-` and which call themselves `az-...`.
Without `live_hosts` no `az-` machine is golden, because a live machine could not be told apart.
A refusal is a SetupError naming the machine, and nothing is executed on it. Three layers, none of which a caller can
leave out:
  1. no claim, and no SshHost at all for a live host's alias (the one transport every device command goes through);
  2. every Device subclass's uninstall, purge and cleanup, and ensure_clean, first demand a host claimed as golden;
  3. an `az-` entry cannot disguise a live host: not by its ssh alias, not by the HostName ssh would connect to
     (`ssh -G`, which runs nothing remote), and not by an address: before anything else the machine must itself
     answer `hostname` with an az- name.
"""
import functools
import os
from pathlib import Path
import re
import subprocess

from e2e.core import config, verdict as V

POOL_RUNNER = re.compile(r'(?:linux|circle|mac|win)pool-[0-9]+')
MODAL_SANDBOX = re.compile(r'modal-[a-z0-9]{8,26}')  # a sandbox of our own Modal app (fixtures/modal_host.py)
MODAL_ADDRESS = '.modal.host'
# The harness's own ssh configuration of its sandboxes, one file each (fixtures/modal_host.py). The user's ~/.ssh/config
# is never read for them nor written: every ssh call for a sandbox passes `-F` this file.
MODAL_SSH_DIR = Path(os.environ.get('E2E_MODAL_SSH_DIR') or Path.home() / '.cache' / 'pbe2e-golden' / 'modal-ssh')
OWN_PREFIX = 'az-'
DESTRUCTIVE = ('uninstall', 'purge', 'cleanup')
RULE = 'only pool runners, Modal sandboxes of our app and az-* test machines may be golden devices'


def refuse(machine, why):
    raise V.SetupError(f'refusing {machine}: {why} ({RULE})')


def _short(host):
    """The first label of `user@host.domain`'s host part."""
    return host.rsplit('@', 1)[-1].strip().rstrip('.').split('.')[0]


def live_hosts():
    """The starts of the names of the operator's live machines."""
    return tuple(name.lower() for name in config.get_setting('live_hosts', []) if name)


def is_live_host(label):
    return label.lower().startswith(live_hosts())


def refuse_live_alias(alias):
    if not isinstance(alias, str) or not alias or alias.startswith('-'):
        refuse(repr(alias)[:80], 'that is not an ssh alias')
    if is_live_host(_short(alias)):
        refuse(alias, 'it has a live installation')


def modal_ssh_options(name):
    """ssh options that make a Modal sandbox's own configuration the only one used; none for any other machine."""
    return ['-F', str(MODAL_SSH_DIR / f'{name}.conf')] if isinstance(name, str) and MODAL_SANDBOX.fullmatch(name) else []


def configured_hostname(alias, options=()):
    """The HostName ssh would connect to for `alias`, from the local ssh configuration. Connects nowhere."""
    try:
        done = subprocess.run(['ssh', '-G', *options, alias], capture_output=True, text=True, timeout=30, check=False,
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
        refuse(repr(alias)[:80], 'it was not claimed as a golden device')
    if POOL_RUNNER.fullmatch(name):
        if alias != name:
            refuse(name, 'a pool runner is reached only under its own name')
        return
    if MODAL_SANDBOX.fullmatch(name):  # throwaway by construction: only its own alias, only a Modal tunnel address
        if alias != name:
            refuse(name, 'a Modal sandbox is reached only under its own name')
        if not configured_hostname(alias, modal_ssh_options(name)).endswith(MODAL_ADDRESS):
            refuse(name, f'its own ssh configuration does not lead to a {MODAL_ADDRESS} address')
        return
    if not name.startswith(OWN_PREFIX):
        refuse(name, 'it is neither a pool runner, a Modal sandbox nor an az-* machine')
    if not live_hosts():
        refuse(name, 'live_hosts is not set in the development targets, so a live machine cannot be told apart')
    refuse_live_alias(alias)
    hostname = configured_hostname(alias)
    if is_live_host(_short(hostname)):
        refuse(name, 'its ssh alias leads to a machine with a live installation')


def require_wipeable(host):
    """Before anything that changes or destroys state: `host` (an SshHost) was claimed as a golden device, and one of
    our own machines has said that it is one."""
    name = getattr(host, 'claimed_as', None)
    require_golden(name, getattr(host, 'alias', None))
    if POOL_RUNNER.fullmatch(name) or MODAL_SANDBOX.fullmatch(name) or getattr(host, 'identity_confirmed', False) is True:
        return
    answer = host.run('hostname', timeout=40)
    lines = answer.stdout.strip().splitlines()
    reported = lines[-1].strip() if lines else ''
    if answer.code or not reported.lower().startswith(OWN_PREFIX) or is_live_host(_short(reported)):
        refuse(name, f'the machine behind {host.alias} did not answer `hostname` with an az- name '
                     f'(exit {answer.code}, {reported[:60]!r})')
    host.identity_confirmed = True


def wipes(method):
    """A Device method that destroys state: refused unless the device's host is a golden one."""
    @functools.wraps(method)
    def guarded(device, *args, **kwargs):
        require_wipeable(getattr(device, 'host', None))
        return method(device, *args, **kwargs)
    guarded.wipe_guarded = True
    return guarded
