#!/bin/sh
# One-time setup of a canary machine (R-06): a systemd container on HOST ('local' or an ssh target) paired as
# machine NAME with the given pb build. With 'origin', the machine also gets the canary origin (a system service
# running as pbt that serves ~/canary-www on CANARY_PORT) and the permanent canary tunnel to it; the tunnel's URL is printed last.
# The tunnel it creates is named `canary`, one per account: a node's own is canary-<node> (anvit/README.md, with the after-recreate checklist).
#   TOKEN_CMD  prints one fresh enrollment token for the name given as its last argument, on stdout only
#              (it is piped into the container, never shown), e.g. 'ssh Linux test VM python3 laneh/gettoken.py'
# usage: TOKEN_CMD='...' canary-setup.sh <host> <container> <machine-name> <pb-binary> [origin]
# pb is installed once for the computer: /usr/local/bin/pb with systemd system services and the operator gate (pbt is the operator; only pbt
# and root may use it). The /home/pbt/pb copied in below is only the installer's source; `./pb install` run by pbt elevates with sudo.
# Updating pb later is the same two steps (deploy/release.py `clients`): put the new build at /home/pbt/pb, run `./pb install` as pbt.
set -eu
host=$1 ct=$2 name=$3 bin=$4 origin=${5:-} port=${CANARY_PORT:-18099}
#   TOKEN_CMD empty: install the daemon only (the account probe's pair host adds itself by browser approval, tools/probe/account.py)
#   CANARY_DOCKER_ARGS  extra `docker run` arguments, e.g. '--network pb-probe -v pb-canary-b-relays:/home/pbt/.local/state/paperboat/runtime/peer-network'
#   CANARY_PROBE_KEY    a public key file; the host's probe containers (tools/probe/anvit) then run commands on the machine over ssh as pbt
#   CANARY_SERVER  control plane URL for install and pair when the pb build's default is another server
here=$(cd "$(dirname "$0")" && pwd)
on() { if [ "$host" = local ]; then sh -c "$1"; else ssh -o BatchMode=yes "$host" "$1"; fi; }
as_pbt() { on "sudo -n docker exec -i -u pbt -e HOME=/home/pbt -w /home/pbt $ct $1"; }
on "sudo -n docker build -q -t pb-canary -" <"$here/canary.Dockerfile"
on "sudo -n docker rm -f $ct >/dev/null 2>&1; sudo -n docker run -d --name $ct --hostname $name --restart unless-stopped \
  --memory ${CANARY_MEMORY:-768m} ${CANARY_DOCKER_ARGS:-} --privileged --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock pb-canary"
for _ in $(seq 30); do on "sudo -n docker exec $ct systemctl is-system-running --wait" >/dev/null 2>&1 && break; sleep 2; done
# every container of the image starts with the same baked SSH host keys; Paperboat refuses a clone's keys
on "sudo -n docker exec $ct sh -c 'rm -f /etc/ssh/ssh_host_*; ssh-keygen -A >/dev/null; systemctl restart ssh'"
if [ -n "${CANARY_PROBE_KEY:-}" ]; then
  on "sudo -n docker exec -i $ct sh -c 'cat >/etc/ssh/probe_authorized_keys && printf \"Match User pbt\n  AuthorizedKeysFile .ssh/authorized_keys /etc/ssh/probe_authorized_keys\n\" >/etc/ssh/sshd_config.d/10-probe.conf && systemctl restart ssh'" <"$CANARY_PROBE_KEY"
fi
# a volume mounted below the home (CANARY_DOCKER_ARGS) makes docker create its parent directories as root, mode 755; pb needs them 700
on "sudo -n docker exec $ct sh -c 'mkdir -p /home/pbt/.local && chown -R pbt:pbt /home/pbt/.local && chmod -R go-rwx /home/pbt/.local'"
on "sudo -n docker exec -i $ct sh -c 'cat >/home/pbt/pb && chmod 755 /home/pbt/pb && chown pbt:pbt /home/pbt/pb'" <"$bin"
on "sudo -n docker exec -i $ct sh" <"$here/canary-sentry-env.sh" # before pb install: the machine's reports are environment canary from the first start
as_pbt "./pb install${CANARY_SERVER:+ --server $CANARY_SERVER}"
on "sudo -n docker exec -i $ct python3 -" <"$here/sweep_daemons.py"
[ -n "${TOKEN_CMD:-}" ] || exit 0
sh -c "$TOKEN_CMD $name" | on "sudo -n docker exec -i $ct sh -c 'umask 077; cat >/home/pbt/token; chown pbt /home/pbt/token'"
as_pbt "/usr/local/bin/pb pair${CANARY_SERVER:+ --server $CANARY_SERVER} --enrollment-token-file /home/pbt/token --name $name --json" | head -c 400; echo
as_pbt "rm -f /home/pbt/token"
[ "$origin" = origin ] || exit 0
as_pbt "sh -c 'mkdir -p canary-www && echo ok >canary-www/index.html'"
on "sudo -n docker exec $ct sh -c 'printf \"%s\n\" \
  \"[Service]\" \"User=pbt\" \"ExecStart=/usr/bin/python3 -m http.server $port --bind 127.0.0.1 --directory /home/pbt/canary-www\" \
  \"Restart=always\" \"[Install]\" \"WantedBy=multi-user.target\" >/etc/systemd/system/canary-origin.service && \
  systemctl daemon-reload && systemctl enable --now canary-origin.service'"
as_pbt "/usr/local/bin/pb tunnel create canary --port $port --wait --json" |
  python3 -c 'import json,sys; d=json.load(sys.stdin); d=d.get("data",d); print("CANARY_TUNNEL_URL=" + d["tunnel"]["stable_endpoint"])'
