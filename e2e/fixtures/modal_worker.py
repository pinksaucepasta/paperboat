"""Modal sandbox calls for fixtures/modal_host.py. Runs under the Python of the `modal` tool (uv tool install modal), not
the controller's: `python modal_worker.py create|terminate|list|sweep ARGS-AS-JSON`, one JSON object on stdout.

Credentials: the default Modal profile (~/.modal.toml) through Client.from_env(). This file never reads, prints or
passes a token; nothing here puts one in argv or in the output.

Only the harness's own app is ever touched: every call looks the app up by APP and lists sandboxes by that app's id."""
import base64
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


# A Linux host: what a pool runner is for the Linux driver (platforms/linux.py). systemd is PID 1 of a PID namespace the boot
# script makes (a vm sandbox's own PID 1 is Modal's agent), with sshd one of its services; the user is `runner` with sudo -n,
# lingering; a restart of that init (`systemctl reboot`, `shutdown -r now`) comes back as a new boot with a new boot id.
LINUX_PACKAGES = ('systemd systemd-sysv dbus dbus-user-session libpam-systemd sudo openssh-server procps iproute2 iptables '
                  'nftables curl ca-certificates python3 git rsync unzip jq cron util-linux kmod docker.io bash-completion zsh fish')
LINUX_BOOT = r"""#!/bin/sh
chmod 755 /run; mkdir -p /run/sshd
h=runnervm$(cut -c1-6 /proc/sys/kernel/random/uuid); hostname "$h"; echo "$h" > /etc/hostname
# Modal writes /etc/hosts after the entrypoint starts: add the name once it has, or every sudo says it cannot resolve it
( for i in 1 2 3 4 5 6 7 8 9 10; do sleep 2; grep -q " $h" /etc/hosts || echo "127.0.1.1 $h" >> /etc/hosts; done ) &
while true; do
  unshare -fp -m --kill-child sh -c 'mount -t proc proc /proc; cat /proc/sys/kernel/random/uuid > /var/lib/e2e-bootid;
    mount --bind /var/lib/e2e-bootid /proc/sys/kernel/random/boot_id; exec /sbin/init'
  sleep 2
done
"""
LINUX_MASKED = ('systemd-resolved systemd-networkd systemd-timesyncd systemd-modules-load getty@tty1 serial-getty@ttyS0 '
                'multipathd unattended-upgrades apt-daily.timer apt-daily-upgrade.timer')


def linux_image(request):
    steps = ['export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq --no-install-recommends '
             + LINUX_PACKAGES + ' >/dev/null',
             'ssh-keygen -A', 'systemctl enable ssh', f'systemctl mask {LINUX_MASKED}',
             "printf 'PasswordAuthentication no\\nPermitRootLogin no\\nLogLevel VERBOSE\\n' > /etc/ssh/sshd_config.d/e2e.conf",
             'id runner >/dev/null 2>&1 || useradd -m -s /bin/bash -u 1001 runner', "usermod -p '*' runner",
             "echo 'runner ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/runner && chmod 440 /etc/sudoers.d/runner",
             'usermod -aG docker runner || true', 'mkdir -p /var/lib/systemd/linger && touch /var/lib/systemd/linger/runner',
             'install -d -m 700 -o runner -g runner /home/runner/.ssh',
             'echo ' + base64.b64encode((request['public_key'] + '\n').encode()).decode() + ' | base64 -d > '
             '/home/runner/.ssh/authorized_keys && chown runner:runner /home/runner/.ssh/authorized_keys && '
             'chmod 600 /home/runner/.ssh/authorized_keys',
             'echo ' + base64.b64encode(LINUX_BOOT.encode()).decode() + ' | base64 -d > /usr/local/sbin/e2e-boot && '
             'chmod 755 /usr/local/sbin/e2e-boot']
    return modal.Image.from_registry(request['image']).run_commands(*steps)


def create(request):
    modal_client = client()
    app = app_of(modal_client)
    timeout = min(int(request['timeout']), HARD_TIMEOUT_MAX)
    if request.get('kind') == 'linux':
        sandbox = modal.Sandbox.create('/usr/local/sbin/e2e-boot', app=app, image=linux_image(request), timeout=timeout,
                                       unencrypted_ports=[SSH_PORT], cpu=request.get('cpu', 2),
                                       memory=request.get('memory', 4096), runtime='vm', client=modal_client,
                                       **({'region': request['region']} if request.get('region') else {}))
        return finish(sandbox, request)
    # runtime='vm': a real kernel. A gVisor sandbox (Modal's default) cannot set its host name, which the foreground daemon
    # enrolls the machine under, has no iptables or netlink, and cannot run dockerd (measured 2026-12-03). /run is a fresh
    # tmpfs there, made 1777: pb refuses a world-writable ancestor of its runtime directory, so it is 755 as on a host.
    sandbox = modal.Sandbox.create('sh', '-c', 'mkdir -p /run/sshd && chmod 755 /run && exec /usr/sbin/sshd -D -e', app=app,
                                   image=image_of(request), timeout=timeout, unencrypted_ports=[SSH_PORT],
                                   cpu=request.get('cpu', 1), memory=request.get('memory', 2048),
                                   runtime=request.get('runtime', 'vm'), client=modal_client)
    return finish(sandbox, request)


def finish(sandbox, request):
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
