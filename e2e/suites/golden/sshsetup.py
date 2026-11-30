"""What G-13 and G-14 need on a target before managed SSH can work: a running sshd, as on any real machine."""
from e2e.core import platforms as P

# What a user types in a stock container to make it reachable over SSH.
CONTAINER_SSHD = {
    P.DEBIAN: 'export DEBIAN_FRONTEND=noninteractive; apt-get -qq update && '
              'apt-get -qq install -y --no-install-recommends openssh-server openssh-client rsync >/dev/null',
    P.UBUNTU: 'export DEBIAN_FRONTEND=noninteractive; apt-get -qq update && '
              'apt-get -qq install -y --no-install-recommends openssh-server openssh-client rsync >/dev/null',
    P.ALPINE: 'apk add --no-progress -q openssh rsync',
}


def ensure_sshd(t, device):
    """Linux, macOS and Windows runners already serve SSH (the harness reaches them over it). Containers do not."""
    if device.platform not in CONTAINER_SSHD:
        return
    with t.setup(f'sshd in the {device.platform} container'):
        device.sh(CONTAINER_SSHD[device.platform], timeout=600).ok()
        device.sh('mkdir -p /run/sshd && ssh-keygen -A >/dev/null && "$(command -v sshd || echo /usr/sbin/sshd)"',
                  timeout=60).ok()


CLIENT_TOOLS = {
    P.DEBIAN: 'export DEBIAN_FRONTEND=noninteractive; apt-get -qq update && '
              'apt-get -qq install -y --no-install-recommends openssh-client rsync >/dev/null',
    P.UBUNTU: 'export DEBIAN_FRONTEND=noninteractive; apt-get -qq update && '
              'apt-get -qq install -y --no-install-recommends openssh-client rsync >/dev/null',
    P.ALPINE: 'apk add --no-progress -q openssh-client rsync',
}


def ensure_client_tools(t, device):
    """ssh, scp, sftp and rsync on the client, which a stock image may lack."""
    if device.platform in CLIENT_TOOLS:
        with t.setup(f'OpenSSH client and rsync in the {device.platform} container'):
            device.sh(CLIENT_TOOLS[device.platform], timeout=600).ok()
