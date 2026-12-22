#!/usr/bin/env bash
# Linux "boxes": privileged systemd containers on one claimed pool host, each registered as a static Linux machine
# (az-box-<host>-<i>) that the E2E harness claims and uses exactly like a real host (ssh user runner, sudo -n, systemd as
# PID 1, sshd, iptables/nft/tc, docker). Rows that need a real machine (plan.ROWS `real`: reboot, placed hosts) never get one.
#
#   boxpool.sh up [K]       claim a free CircleCI host (circlepool.sh start), start K boxes on it (default: from its CPUs and RAM)
#   boxpool.sh reap         end every box host whose boxes are all free and hand the host back (run after the cells ended)
#   boxpool.sh list         box hosts and their boxes
#   boxpool.sh box HOST NAME     one box NAME on HOST, a pool host the caller holds (a packed E2E cell's own machine)
#   boxpool.sh unbox HOST NAME   remove it and its registration
#
# One flavour only: a privileged systemd container. Plain unprivileged Docker is what pb needs to run, but Linux rows install
# pb as system services and use iptables/nft and docker, which need systemd as PID 1 and the
# capabilities; one image then covers every container-capable row. Docker inside a box keeps its images on volumes
# (/var/lib/docker, /var/lib/containerd): on the box's own overlayfs every inner mount fails with "invalid argument".
# The host is a pool runner locked under session SESSION; reap takes every box's lock first, so a cell that is starting cannot lose its box, then removes them and frees the host.
set -euo pipefail
. "$(dirname "$0")/ct_env.sh" # CT_DOCKER: how this fleet runs docker (SMOKE_CT_DOCKER)

STATE=${BOXPOOL_STATE:-$HOME/.cache/paperboat-e2e/boxpool}
STATIC=${E2E_STATIC_HOSTS:-$HOME/.config/paperboat-dev/static-hosts.tsv}
CONF=$HOME/.ssh/boxpool.conf
KNOWN=$HOME/.ssh/boxpool_known_hosts
KEY=${BOXPOOL_KEY:-$HOME/.ssh/winpool_controller}
SESSION=${BOXPOOL_SESSION:-e2e-boxpool}
RUNNER=${BOXPOOL_RUNNER:-$HOME/bin/runner}
IMAGE=e2e-box:1
HOLD=60
mkdir -p "$STATE" "$(dirname "$STATIC")"

die() { echo "boxpool: $*" >&2; exit 1; }
runner() { T3CODE_THREAD_ID=$SESSION "$RUNNER" "$@"; }
on() { ssh -o BatchMode=yes -o ConnectTimeout=20 "$1" "${@:2}"; }

# One box per ~2 GB of RAM above 1.5 GB for the host, and at most 1.5 per vCPU (2 vCPU / 8 GB: 3).
capacity() {
  local cpu mem_mb by_cpu by_mem
  read -r cpu mem_mb < <(on "$1" 'echo $(nproc) $(( $(awk "/MemTotal/{print \$2}" /proc/meminfo) / 1024 ))')
  by_cpu=$((cpu * 3 / 2)); by_mem=$(((mem_mb - 1500) / 2000))
  echo $((by_cpu < by_mem ? by_cpu : by_mem))
}

DOCKERFILE=$(cat <<'EOF'
FROM ubuntu:24.04
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends systemd systemd-sysv dbus dbus-user-session libpam-systemd sudo openssh-server procps iproute2 iptables nftables curl ca-certificates python3 git rsync unzip jq cron util-linux kmod docker.io bash-completion zsh fish iputils-ping >/dev/null \
 && ssh-keygen -A && systemctl enable ssh \
 && systemctl mask systemd-resolved systemd-networkd systemd-timesyncd systemd-modules-load getty@tty1 serial-getty@ttyS0 multipathd unattended-upgrades apt-daily.timer apt-daily-upgrade.timer \
 && printf 'PasswordAuthentication no\nPermitRootLogin no\n' > /etc/ssh/sshd_config.d/e2e.conf \
 && (id runner >/dev/null 2>&1 || useradd -m -s /bin/bash -u 1101 runner) && usermod -p '*' runner && usermod -aG docker runner \
 && echo 'runner ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/runner && chmod 440 /etc/sudoers.d/runner \
 && install -d -m 700 -o runner -g runner /home/runner/.ssh
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
EOF
)

configure() {
  [ -f "$KEY" ] || die "missing $KEY"
  touch "$CONF" "$KNOWN" "$HOME/.ssh/config"; chmod 600 "$CONF" "$KNOWN" "$HOME/.ssh/config"
  grep -qxF 'Include boxpool.conf' "$HOME/.ssh/config" || sed -i '1i Include boxpool.conf' "$HOME/.ssh/config"
}

register() { # HOST NAME PORT: the ssh alias and the static-hosts line, each file under its own lock
  local host=$1 name=$2 port=$3
  ( flock 8
    printf 'Host %s\n  HostName 127.0.0.1\n  Port %s\n  User runner\n  ProxyJump %s\n  IdentityFile %s\n  IdentitiesOnly yes\n  UserKnownHostsFile %s\n  StrictHostKeyChecking accept-new\n  HostKeyAlias %s\n  LogLevel ERROR\n' \
      "$name" "$port" "$host" "$KEY" "$KNOWN" "$name" >> "$CONF"
    printf '%s\t%s\tlinux\n' "$name" "$name" >> "$STATIC" ) 8>"$STATE/files.lock"
}

unregister() { # NAME
  ( flock 8
    sed -i "/^$1\t/d" "$STATIC"
    sed -i "/^Host $1\$/,/^  LogLevel ERROR\$/d" "$CONF"
    ssh-keygen -q -R "$1" -f "$KNOWN" >/dev/null 2>&1 || true ) 8>"$STATE/files.lock"
}

image() { # HOST: built once, under the host's own lock (several cells ask at the same moment)
  on "$1" "flock /tmp/pbe2e-box-image.lock sh -c '$CT_DOCKER image inspect $IMAGE >/dev/null 2>&1 || $CT_DOCKER build -q -t $IMAGE -'" <<<"$DOCKERFILE" >/dev/null
}

# HOST NAME: a running box with ssh host keys of its own (pb refuses two machines with the same ones), registered
start_box() {
  local host=$1 name=$2 port pub
  pub=$(on "$host" 'cat ~/.ssh/authorized_keys')
  on "$host" "$CT_DOCKER run -d --name $name --hostname $name --privileged --cgroupns=host --restart=no \
    -v /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run:mode=755 --tmpfs /run/lock -v /var/lib/docker -v /var/lib/containerd \
    -p 127.0.0.1::22 $IMAGE >/dev/null"
  port=$(on "$host" "$CT_DOCKER port $name 22/tcp" | sed -n '1s/.*://p')
  [[ $port =~ ^[0-9]+$ ]] || die "$name has no ssh port"
  printf '%s\n' "$pub" | on "$host" "$CT_DOCKER exec -i $name sh -c 'cat > /home/runner/.ssh/authorized_keys && chown runner:runner /home/runner/.ssh/authorized_keys && chmod 600 /home/runner/.ssh/authorized_keys'"
  on "$host" "$CT_DOCKER exec $name sh -c 'rm -f /etc/ssh/ssh_host_* && ssh-keygen -A >/dev/null && for i in \$(seq 60); do systemctl restart ssh 2>/dev/null && exit 0; sleep 1; done; exit 1'" \
    || die "$name: sshd did not start"
  register "$host" "$name" "$port"
  for _ in $(seq 60); do ssh -o BatchMode=yes -o ConnectTimeout=10 "$name" 'sudo -n true' </dev/null >/dev/null 2>&1 && { echo "$port"; return 0; }; sleep 3; done
  die "$name did not answer over ssh"
}

box() { # HOST NAME
  [[ ${1:-} =~ ^[a-z]+pool-[0-9]+$ && ${2:-} =~ ^az-box-c[0-9a-f]+$ ]] || die 'usage: box <pool host> az-box-c<hex>'
  configure
  image "$1"
  start_box "$1" "$2" >/dev/null
}

unbox() { # HOST NAME
  [[ ${1:-} =~ ^[a-z]+pool-[0-9]+$ && ${2:-} =~ ^az-box-c[0-9a-f]+$ ]] || die 'usage: unbox <pool host> az-box-c<hex>'
  configure
  unregister "$2"
  on "$1" "$CT_DOCKER rm -f -v $2 >/dev/null 2>&1 || ! $CT_DOCKER inspect $2 >/dev/null 2>&1"
}

up() {
  local want=${1:-} host short k i name port purpose
  configure
  purpose="boxpool: boxes for the E2E $(date +%H%M)"
  host=$(runner take --min 30 circlepool 60 "$purpose" | tail -n1) || die 'no free circlepool host (circlepool.sh start 1)'
  [[ $host =~ ^[a-z]+pool-[0-9]+$ ]] || die "the runner tool named no host: $host"
  # from here on every way out hands the host back
  trap 'runner free "$host" >/dev/null 2>&1 || true' ERR
  short=${host//[^0-9]/}; short=$(printf 'b%s' "$short")
  k=${want:-$(capacity "$host")}; [ "$k" -ge 1 ] || die "$host is too small for a box"
  image "$host"
  : > "$STATE/$host"
  echo "$purpose" > "$STATE/$host.purpose"
  for i in $(seq "$k"); do
    name=az-box-$short-$i
    port=$(start_box "$host" "$name")
    echo "$name $port" >> "$STATE/$host"
    echo "$name"
  done
  trap - ERR
}

teardown() { # HOST: remove its boxes, their registration, and free the host. The boxes' locks are held by the caller.
  local host=$1 name port
  while read -r name port <&3; do
    on "$host" "$CT_DOCKER rm -f -v $name >/dev/null 2>&1 || true" || true
    unregister "$name"
    runner free "$name" >/dev/null 2>&1 || true
  done 3< "$STATE/$host"
  rm -f "$STATE/$host" "$STATE/$host.purpose"
  runner free "$host" || echo "boxpool: could not free $host (its lock ends by itself)" >&2
}

reap() {
  local host name port taken ok
  configure
  for host in $(cd "$STATE" && ls | grep -E '^[a-z]+pool-[0-9]+$' || true); do
    taken=(); ok=1
    while read -r name port <&3; do
      if runner take "$name" 5 'boxpool: reap' >/dev/null 2>&1; then taken+=("$name"); else ok=0; break; fi
    done 3< "$STATE/$host"
    if [ "$ok" = 1 ]; then echo "boxpool: all boxes of $host are free: ending them and the host"; teardown "$host"
    else for name in "${taken[@]}"; do runner free "$name" >/dev/null 2>&1 || true; done; echo "boxpool: $host still has a box in use"; fi
  done
}

list() { for host in $(cd "$STATE" && ls | grep -E '^[a-z]+pool-[0-9]+$' || true); do echo "$host: $(cut -d' ' -f1 "$STATE/$host" | tr '\n' ' ')"; done; }

case ${1:-} in
  up) shift; up "$@" ;;
  reap) reap ;;
  list) list ;;
  box) shift; box "$@" ;;
  unbox) shift; unbox "$@" ;;
  *) sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
