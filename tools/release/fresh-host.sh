#!/bin/sh
# Sourced by release-rehearsal.sh: a throwaway privileged systemd container with the packages a stock server image has.
#   needs: docker (command, may be "sudo docker"), base image, optional platform, container name, work dir
#   provides: fresh_host_up, inside (run a shell command as root)
inside() { $docker exec "$name" sh -c "$1"; }

fresh_host_up() { # [extra docker run arguments...]
 cat > "$work/Dockerfile" <<DOCKERFILE
FROM $base
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends systemd systemd-sysv dbus libpam-systemd ca-certificates curl sudo iproute2 iptables nftables kmod procps python3 \\
 && rm -rf /var/lib/apt/lists/* \\
 && systemctl mask getty.target console-getty.service systemd-udevd.service systemd-udevd-kernel.socket systemd-udevd-control.socket systemd-modules-load.service sys-kernel-config.mount sys-kernel-debug.mount sys-kernel-tracing.mount \\
 && rm -f /usr/sbin/policy-rc.d
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
DOCKERFILE
 $docker build -q ${platform:+--platform "$platform"} -t "$name" "$work" >/dev/null
 $docker volume create "$name" >/dev/null
 $docker run -d --name "$name" ${platform:+--platform "$platform"} --privileged --dns-option single-request --cgroupns=host --tmpfs /run --tmpfs /run/lock \
  -v /sys/fs/cgroup:/sys/fs/cgroup:rw -v "$name:/var/lib/docker" "$@" "$name" >/dev/null
 for _ in $(seq 1 30); do inside 'systemctl is-system-running 2>/dev/null | grep -qE "running|degraded"' && break; sleep 1; done
}
