"""A Modal sandbox as the stock container device (fixtures/modal_host.py), with pb used the way pb tells a user to.

Once `pb daemon --foreground` has enrolled the machine, the CLI refuses `pb login` and `pb send` as root ("Root cannot
sign in or send in this container ... run it as the service user paperboat: docker exec -u paperboat -e HOME=/workspace"),
and the signed-in session is the service user's. So every pb command a person types on the machine runs as that user,
here; ssh as root stays the transport, and install, daemon and uninstall stay root's. Rows need nothing of their own."""
import contextlib

from e2e.platforms.container import ContainerDevice

SERVICE_USER = 'paperboat'
SERVICE_HOME = '/workspace'
ROOT_ONLY = {'daemon', 'install', 'uninstall', 'doctor', 'inbox', 'update', 'version', '--version', '--help', 'help'}


class ModalDevice(ContainerDevice):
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

    def pb(self, *args, **kwargs):
        with self._as_service(args):
            return super().pb(*args, **kwargs)

    def spawn_pb(self, *args, pty=False):
        with self._as_service(args):
            return super().spawn_pb(*args, pty=pty)
