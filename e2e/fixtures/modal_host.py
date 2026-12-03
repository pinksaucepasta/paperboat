"""Modal sandboxes as device hosts: a stock Debian or Ubuntu box with sshd, reached over Modal's TCP tunnel.

One sandbox is what one container is on a pool runner (platforms/container.py): the stock image, no systemd, pb run as
`pb daemon --foreground`. The harness reaches it as any host, over ssh as root with the key it uses for the pool; the
`docker` the container driver calls is a small script in the image (fixtures/modal_docker.sh) that does the few verbs
in place. E2E_MODAL=1 turns it on: a cell's container devices (platforms debian/ubuntu) then come from here and no
pool runner is claimed for them.

A sandbox is claimed by starting it and given back by terminating it. It has a hard timeout of its own (the cell's
lease need plus a margin, never more than modal_worker.HARD_TIMEOUT_MAX), so nothing outlives a dead controller by
more than that; `sweep()` ends whatever of our app is still listed.

Credentials: modal_worker.py runs under the Python of the `modal` tool with the default profile (~/.modal.toml). The
harness never reads, prints or passes a token. Only the harness's own app (modal_worker.APP) is ever touched, and the
guard (platforms/guard.py) accepts a `modal-*` name only when its ssh alias leads to a modal.host address.

E2E_MODAL        1: container devices and Linux hosts run in Modal sandboxes (a vm runtime with systemd for a Linux host)
E2E_MODAL_MAX    sandboxes one cell process may hold at a time (default 8)
E2E_MODAL_PYTHON the python of the modal tool (default ~/.local/share/uv/tools/modal/bin/python)
E2E_MODAL_SSH_KEY the private key the harness's ssh uses for pool hosts (default ~/.ssh/winpool_controller)
E2E_MODAL_SSH_DIR where each sandbox's own ssh configuration goes (default ~/.cache/pbe2e-golden/modal-ssh, mode 0700);
                 ssh is always called with `-F` that file, so ~/.ssh/config is neither read nor written for a sandbox.
"""
import json
import os
from pathlib import Path
import re
import subprocess
import threading
import time

from e2e.core import platforms as P, verdict as V
from e2e.platforms import guard
from e2e.platforms.ssh import SshHost

PYTHON = Path(os.environ.get('E2E_MODAL_PYTHON') or Path.home() / '.local' / 'share' / 'uv' / 'tools' / 'modal' / 'bin' / 'python')
WORKER = Path(__file__).with_name('modal_worker.py')
SHIM = Path(__file__).with_name('modal_docker.sh')
SSH_KEY = Path(os.environ.get('E2E_MODAL_SSH_KEY') or Path.home() / '.ssh' / 'winpool_controller')
CONF_DIR = guard.MODAL_SSH_DIR
NAME = guard.MODAL_SANDBOX
IMAGES = {P.DEBIAN: 'debian:13', P.UBUNTU: 'ubuntu:26.04',  # = platforms.CONTAINER_IMAGES; alpine has no apt
          P.LINUX: 'ubuntu:24.04'}  # a Linux host: systemd, user `runner` (modal_worker.linux_image), as a pool runner is
MARGIN = 900            # seconds a sandbox lives past the cell's lease need
CALL_TIMEOUT = 900      # one create: it builds the image the first time (about 90 s) and queues behind other builds
TERMINATE_TRIES = 3
SSH_WAIT = 180          # seconds for ssh to answer once the sandbox exists
LOUD = 'MODAL SANDBOX MAY STILL BE RUNNING AND BILLING'
_held = 0
_lock = threading.Lock()


def enabled():
    return os.environ.get('E2E_MODAL') == '1'


def wants(platform, test=None):
    """E2E_MODAL=1: a container device (debian, ubuntu) or a Linux host is a sandbox, not a pool runner, unless the row's
    plan.ROWS entry says it keeps real hosts (`real`)."""
    from e2e.core import plan
    row = plan.ROWS.get(test.id) if test is not None else None
    return enabled() and platform in IMAGES and not (row and row.real)  # alpine has no image: it runs on a pool host


def limit():
    return max(1, int(os.environ.get('E2E_MODAL_MAX') or 8))


def is_modal(name):
    return isinstance(name, str) and NAME.fullmatch(name) is not None


def call(command, request, timeout):
    """The worker's one JSON answer. SetupError when it gives none or an error."""
    try:
        done = subprocess.run([str(PYTHON), str(WORKER), command, json.dumps(request)], capture_output=True, text=True,
                              timeout=timeout, check=False, stdin=subprocess.DEVNULL)
    except (OSError, subprocess.TimeoutExpired) as problem:
        raise V.SetupError(f'modal {command}: {type(problem).__name__}: {str(problem)[:300]}') from None
    lines = done.stdout.strip().splitlines()
    try:
        answer = json.loads(lines[-1])
    except (IndexError, ValueError):
        raise V.SetupError(f'modal {command}: no answer (exit {done.returncode}): {done.stderr[-300:]}') from None
    if 'error' in answer:
        raise V.SetupError(f'modal {command}: {answer["error"]}')
    return answer


def public_key():
    return ' '.join(SSH_KEY.with_suffix('.pub').read_text().split()[:2])


def conf_path(name):
    return CONF_DIR / f'{name}.conf'


def write_alias(name, answer, user='root'):
    """The ssh alias `name`: root at the tunnel's address, the harness key, the sandbox's own host key pinned (read
    over Modal's API, so nothing is trusted on first use)."""
    CONF_DIR.mkdir(mode=0o700, parents=True, exist_ok=True)
    # a Linux host is a pool runner for the rows: G-13 changes its sshd host keys on purpose, and the harness must still
    # reach it; the key is pinned at the start, a change afterwards is accepted (the tunnel address is this sandbox's alone)
    strict = 'yes' if user == 'root' else 'no'
    known = CONF_DIR / f'{name}.known'
    private(known, f'[{answer["host"]}]:{answer["port"]} {answer["host_key"]}\n')
    private(conf_path(name), f'Host {name}\n  HostName {answer["host"]}\n  Port {answer["port"]}\n  User {user}\n'
            f'  IdentityFile {SSH_KEY}\n  IdentitiesOnly yes\n  UserKnownHostsFile {known}\n  StrictHostKeyChecking {strict}\n'
            + ('' if strict == 'yes' else '  LogLevel ERROR\n'))


def private(path, text):
    """A 0600 file (the key's path and the sandbox's address are not for others)."""
    descriptor = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(descriptor, 'w') as out:
        out.write(text)


def remove_alias(name):
    for path in (conf_path(name), CONF_DIR / f'{name}.known'):
        path.unlink(missing_ok=True)


class Sandbox:
    """The claim of one sandbox: the interface of a pool claim (name, release, keep) so that devices.acquire holds it
    like any host."""
    deferred = False

    def __init__(self, t, name, sandbox_id):
        self.t, self.name, self.id, self.done = t, name, sandbox_id, False
        self.started = time.monotonic()
        self._releasing = threading.RLock()

    def keep(self, why):
        self.t.log(f'NOT ending {self.name}: {why} (it ends by itself at its own timeout)')

    def release(self):
        with self._releasing:
            if self.done:
                return
            outcome = ''
            for attempt in range(TERMINATE_TRIES):
                try:
                    call('terminate', {'id': self.id}, 120)
                    outcome = ''
                    break
                except V.SetupError as problem:
                    outcome = str(problem)
                    time.sleep(2 * (attempt + 1))
            self.done = True
            global _held
            with _lock:
                _held -= 1
            remove_alias(self.name)
            minutes = (time.monotonic() - self.started) / 60
            if outcome:
                message = (f'{LOUD}: {self.name} ({self.id}) after {minutes:.1f} min: {outcome}. It ends by itself at its '
                           'timeout; `python3 -m e2e.fixtures.modal_host sweep` ends every sandbox of our app.')
                self.t.leftovers.append(self.t.redact(message))
                self.t.log(message)
            else:
                self.t.log(f'Modal {self.name}: terminated after {minutes:.1f} min')


def take(t, platform, need, purpose, region=''):
    """A started Sandbox whose ssh answers, for a container device of `platform`. SetupError when none can be had
    (over the cap, Modal refused, ssh never answered); a sandbox that was started is ended first."""
    global _held
    if platform not in IMAGES:
        raise V.SetupError(f'no Modal image for the platform {platform!r}')
    with _lock:
        if _held >= limit():
            raise V.SetupError(f'this process already holds its {limit()} Modal sandboxes (E2E_MODAL_MAX)')
        _held += 1
    started = time.monotonic()
    try:
        request = {'image': IMAGES[platform], 'public_key': public_key(), 'docker_shim': str(SHIM),
                   'timeout': int(need) + MARGIN, 'purpose': purpose[:100]}
        if platform == P.LINUX:
            request.update(kind='linux', **({'region': region} if region else {}))
        answer = call('create', request, CALL_TIMEOUT)
    except (OSError, V.SetupError):
        with _lock:
            _held -= 1
        raise
    name = 'modal-' + re.sub(r'[^a-z0-9]', '', answer['id'].lower().removeprefix('sb-'))[-12:]
    claim = Sandbox(t, name, answer['id'])
    try:
        write_alias(name, answer, 'runner' if platform == P.LINUX else 'root')
        host = SshHost(name, options=guard.modal_ssh_options(name))
        deadline = time.monotonic() + SSH_WAIT
        while not host.probe():
            if time.monotonic() > deadline:
                raise V.SetupError(f'{name} did not answer over ssh within {SSH_WAIT}s')
            time.sleep(3)
    except BaseException:
        claim.release()
        raise
    claim.started = started
    t.note(f'modal_claim_seconds_{name}', f'{time.monotonic() - started:.1f}')
    t.log(f'claimed Modal sandbox {name} ({answer["id"]}) in {time.monotonic() - started:.1f} s')
    return claim


def sweep():
    """End every sandbox of our app; the ids that were ended and any still listed. Their ssh files go too."""
    answer = call('sweep', {}, 600)
    for path in CONF_DIR.glob('modal-*') if CONF_DIR.is_dir() else ():
        path.unlink(missing_ok=True)
    return answer


if __name__ == '__main__':
    import sys
    print(json.dumps(sweep() if sys.argv[1:] == ['sweep'] else call('list', {}, 120)))
