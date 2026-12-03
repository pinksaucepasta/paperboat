#!/usr/bin/env bash
# The jump host of the test-runner pools: each pool runner opens one reverse tunnel to it as the user winpool
# (`-R 127.0.0.1:PORT:127.0.0.1:<its sshd>`), and the controller reaches the runner through that loopback port. The
# account can do nothing else: no shell or command, no local forward, no listener outside the pool ports.
#
#   pool_jump_host.sh render RUNNER_PUBKEY_FILE OUTDIR   writes OUTDIR/61-pool-tunnel.conf and OUTDIR/authorized_keys
#
# To move the jump host (done by hand, on the new host):
#   sudo useradd --system --user-group --create-home --home-dir /var/lib/winpool --shell /usr/sbin/nologin winpool
#   sudo install -d -o root -g root -m 755 /etc/ssh/pool-tunnel
#   sudo install -o root -g root -m 644 OUTDIR/authorized_keys /etc/ssh/pool-tunnel/authorized_keys
#   sudo install -o root -g root -m 644 OUTDIR/61-pool-tunnel.conf /etc/ssh/sshd_config.d/61-pool-tunnel.conf
#   sudo sshd -t && sudo systemctl reload ssh      # `sshd -T -C user=...` must not change for any other user
# The controller's own login to the jump host (ProxyJump) is limited by `permitopen="127.0.0.1:PORT"` options on its key in
# that host's ~/.ssh/authorized_keys: a new port is refused there ("administratively prohibited") until it is added too.
# Then from another host check that exec, shell, sftp, -W, -L and any -R outside the ports are refused.
# In every runner repository set the secrets WINPOOL_TUNNEL_KEY (a new private key, from stdin, then destroyed),
# WINPOOL_TUNNEL_HOST and WINPOOL_TUNNEL_KNOWN_HOSTS (that host and its ed25519 host key). Never commit them. Point the
# controller's `pool_jump` (local development targets) at an ssh alias of the new host and the runner tool at the same.
# Runners already up keep the old address and key: cancel their runs and start new ones.
set -euo pipefail

# The loopback ports of winpool (1-30), macpool (1-30) and linuxpool (1-80).
ports() { seq 22201 22230; seq 22301 22330; seq 22401 22480; }

die() { echo "pool_jump_host: $*" >&2; exit 1; }

render() {
  local key=${1:-} out=${2:-} type blob comment p listen=''
  [ -s "$key" ] && [ -n "$out" ] || die "usage: pool_jump_host.sh render RUNNER_PUBKEY_FILE OUTDIR"
  [ "$(grep -c . "$key")" = 1 ] || die "$key must hold one public key"
  read -r type blob comment < "$key"
  [[ $type == ssh-ed25519 && $blob =~ ^[A-Za-z0-9+/=]+$ ]] || die "$key is not an ed25519 public key"
  mkdir -p "$out"
  for p in $(ports); do listen+=" 127.0.0.1:$p"; done
  cat > "$out/61-pool-tunnel.conf" <<EOF
# Test-runner reverse tunnels (GitHub/Blacksmith pool hosts). The account can only open the listed loopback listeners.
Match User winpool
    AuthenticationMethods publickey
    PubkeyAuthentication yes
    PasswordAuthentication no
    KbdInteractiveAuthentication no
    AuthorizedKeysFile /etc/ssh/pool-tunnel/authorized_keys
    AllowTcpForwarding remote
    PermitListen$listen
    PermitOpen none
    GatewayPorts no
    AllowStreamLocalForwarding no
    AllowAgentForwarding no
    X11Forwarding no
    PermitTunnel no
    PermitTTY no
    PermitUserRC no
    MaxSessions 0
    ForceCommand /usr/sbin/nologin
    ClientAliveInterval 30
    ClientAliveCountMax 3
EOF
  {
    printf 'restrict,port-forwarding'
    for p in $(ports); do printf ',permitlisten="127.0.0.1:%s"' "$p"; done
    printf ' %s %s%s\n' "$type" "$blob" "${comment:+ $comment}"
  } > "$out/authorized_keys"
}

case ${1:-} in
  render) shift; render "$@" ;;
  *) sed -n '2,19p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
