#!/bin/bash
# A systemd container NAME on HOST (an ssh target with Docker) with PB installed and paired as machine NAME.
# TOKEN_CMD prints one fresh enrollment token for the name given as its last argument; the token is piped in, never shown.
# usage: TOKEN_CMD='...' paired_container.sh HOST NAME PB      (SMOKE_CT_DOCKER and SMOKE_CT_USER as in ct_env.sh)
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
. "$here/ct_env.sh"
host=$1 name=$2 bin=$3 image=paperboat-e2e-machine
on() { ssh -o BatchMode=yes "$host" "$1"; }
as_user() { on "$CT_DOCKER exec -u $CT_USER -e HOME=$CT_HOME -w $CT_HOME $name $1"; }
on "$CT_DOCKER build -q -t $image -" <"$here/../../server/ee/e2e/multi/machine.Dockerfile"
on "$CT_DOCKER rm -f $name >/dev/null 2>&1; $CT_DOCKER run -d --name $name --hostname $name --memory 768m --privileged \
  --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock $image /sbin/init" </dev/null
for _ in $(seq 30); do on "$CT_DOCKER exec $name systemctl is-system-running --wait" </dev/null >/dev/null 2>&1 && break; sleep 2; done
# every container of the image starts with the same SSH host keys; Paperboat refuses a clone's keys
on "$CT_DOCKER exec $name sh -c 'rm -f /etc/ssh/ssh_host_*; ssh-keygen -A >/dev/null; systemctl restart ssh'" </dev/null
on "$CT_DOCKER exec -i $name sh -c 'cat >$CT_HOME/pb && chmod 755 $CT_HOME/pb && chown $CT_USER:$CT_USER $CT_HOME/pb'" <"$bin"
as_user "./pb install" </dev/null
sh -c "$TOKEN_CMD $name" | on "$CT_DOCKER exec -i $name sh -c 'umask 077; cat >$CT_HOME/token; chown $CT_USER $CT_HOME/token'"
trap 'as_user "rm -f $CT_HOME/token" </dev/null' EXIT
as_user "/usr/local/bin/pb pair --enrollment-token-file $CT_HOME/token --name $name --json" </dev/null | head -c 400; echo
