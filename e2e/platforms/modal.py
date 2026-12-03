"""A Modal sandbox as the stock container device (fixtures/modal_host.py), with pb used the way pb tells a user to.

Once `pb daemon --foreground` has enrolled the machine, the CLI refuses `pb login` and `pb send` as root ("Root cannot
sign in or send in this container ... run it as the service user paperboat: docker exec -u paperboat -e HOME=/workspace"),
and the signed-in session is the service user's. So every pb command a person types on the machine runs as that user,
here; ssh as root stays the transport, and install, daemon and uninstall stay root's. Rows need nothing of their own."""
import contextlib
import gzip
from pathlib import Path

from e2e.core import verdict as V
from e2e.platforms.container import BINARIES, PACKAGES, ContainerDevice

SERVICE_USER = 'paperboat'
SERVICE_HOME = '/workspace'
ROOT_ONLY = {'daemon', 'install', 'uninstall', 'doctor', 'inbox', 'update', 'version', '--version', '--help', 'help'}


class ModalDevice(ContainerDevice):
    docker = 'docker'  # the sandbox's shim, called as root over ssh: no sudo (its host name is not in /etc/hosts until a pair)

    def __init__(self, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self.plain_users.add(SERVICE_USER)  # `-u paperboat`: _flags below adds the service HOME
        self._service = False

    def _flags(self, user=None):
        return f'-u {SERVICE_USER} -e HOME={SERVICE_HOME}' if user == SERVICE_USER else super()._flags(user)

    def _service_user_exists(self):
        """The runtime's service account is made by the first enrollment; until it exists root is the only user."""
        self._service = self._service or self.sh(f'id -u {SERVICE_USER}', timeout=30).code == 0
        return self._service

    def _as_service(self, args):
        if self.user is None and args and str(args[0]) not in ROOT_ONLY and self._service_user_exists():
            return self.as_user(SERVICE_USER)
        return contextlib.nullcontext()

    def enrolled(self):
        """Inside the block commands are the enrolled user's, as the CLI's own are: a smoke check reads that user's state."""
        return self.as_user(SERVICE_USER) if self.user is None and self._service_user_exists() else contextlib.nullcontext()

    def pb(self, *args, **kwargs):
        with self._as_service(args):
            return super().pb(*args, **kwargs)

    def spawn_pb(self, *args, pty=False):
        with self._as_service(args):
            return super().spawn_pb(*args, pty=pty)

    def _copy_build(self, manifest):
        """The build's binary for this arch at /tmp/pb-new, over the sandbox's own ssh (-F its configuration), as the
        container driver does with `docker cp`: the shared staging script calls a bare `ssh alias` and would need the
        user's ssh configuration."""
        self.create()
        self._packages(PACKAGES)
        machine = self.sh('uname -m', timeout=60).ok().stdout.strip()
        if machine not in BINARIES:
            raise V.SetupError(f'no linux build for {machine!r} in {self.platform}')
        source = Path(manifest).parent / BINARIES[machine]
        packed = Path(f'{source}.gz')
        data = packed.read_bytes() if packed.is_file() and packed.stat().st_mtime >= source.stat().st_mtime \
            else gzip.compress(source.read_bytes())
        self.host.run('gunzip > /tmp/pb-new && chmod 755 /tmp/pb-new', input=data, timeout=1200).ok()
