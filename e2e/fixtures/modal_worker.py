"""Modal sandbox calls for fixtures/modal_host.py. Runs under the Python of the `modal` tool (uv tool install modal), not
the controller's: `python modal_worker.py create|terminate|list|sweep ARGS-AS-JSON`, one JSON object on stdout.

Credentials: the default Modal profile (~/.modal.toml) through Client.from_env(). This file never reads, prints or
passes a token; nothing here puts one in argv or in the output.

Only the harness's own app is ever touched: every call looks the app up by APP and lists sandboxes by that app's id."""
import json
import sys

import modal

APP = 'paperboat-e2e'
SSH_PORT = 22
HARD_TIMEOUT_MAX = 2 * 3600  # a sandbox ends by itself at this age whatever the controller does
PACKAGES = ('openssh-server', 'sudo', 'procps', 'ca-certificates')
# sshd needs /run/sshd; root logs in with the harness's key only. The key is a public key, passed as data.
SSHD_SETUP = (
    'mkdir -p /run/sshd /root/.ssh && chmod 700 /root/.ssh && ssh-keygen -A',
    "printf 'PermitRootLogin prohibit-password\\nPasswordAuthentication no\\nUsePAM no\\n' > /etc/ssh/sshd_config.d/e2e.conf",
)


def client():
    return modal.Client.from_env()


def app_of(modal_client):
    return modal.App.lookup(APP, create_if_missing=True, client=modal_client)


def image_of(request):
    base = request['image']
    packages = ' '.join(PACKAGES)
    steps = ['export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq --no-install-recommends '
             + packages + ' >/dev/null', *SSHD_SETUP,
             'printf %s\\\\n ' + json.dumps(request['public_key']) + ' > /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys']
    image = modal.Image.from_registry(base).run_commands(*steps)
    return image.add_local_file(request['docker_shim'], '/usr/local/bin/docker', copy=True).run_commands(
        'chmod 755 /usr/local/bin/docker')


def create(request):
    modal_client = client()
    app = app_of(modal_client)
    timeout = min(int(request['timeout']), HARD_TIMEOUT_MAX)
    sandbox = modal.Sandbox.create('/usr/sbin/sshd', '-D', '-e', app=app, image=image_of(request), timeout=timeout,
                                   unencrypted_ports=[SSH_PORT], cpu=request.get('cpu', 1),
                                   memory=request.get('memory', 2048), client=modal_client)
    try:
        sandbox.set_tags({'e2e': request.get('purpose', 'e2e')[:100]})
    except Exception:  # tags are only for a human reading `modal` output
        pass
    host, port = sandbox.tunnels()[SSH_PORT].tcp_socket
    key = sandbox.exec('cat', '/etc/ssh/ssh_host_ed25519_key.pub').stdout.read().strip()
    return {'id': sandbox.object_id, 'host': host, 'port': port, 'host_key': key}


def terminate(request):
    sandbox = modal.Sandbox.from_id(request['id'])
    sandbox.terminate()
    return {'id': request['id'], 'terminated': True}


def own_sandboxes(modal_client):
    app = modal.App.lookup(APP, create_if_missing=True, client=modal_client)
    return list(modal.Sandbox.list(app_id=app.app_id))


def list_own(request):
    return {'sandboxes': [sandbox.object_id for sandbox in own_sandboxes(client())]}


def sweep(request):
    modal_client = client()
    ended = []
    for sandbox in own_sandboxes(modal_client):
        sandbox.terminate()
        ended.append(sandbox.object_id)
    return {'terminated': ended, 'left': [sandbox.object_id for sandbox in own_sandboxes(modal_client)]}


COMMANDS = {'create': create, 'terminate': terminate, 'list': list_own, 'sweep': sweep}

if __name__ == '__main__':
    try:
        print(json.dumps(COMMANDS[sys.argv[1]](json.loads(sys.argv[2]) if len(sys.argv) > 2 else {})))
    except Exception as problem:
        print(json.dumps({'error': f'{type(problem).__name__}: {problem}'[:800]}))
        sys.exit(1)
