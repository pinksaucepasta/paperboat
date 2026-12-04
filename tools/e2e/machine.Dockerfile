# A machine of both end-to-end jobs (tools/ci-job.sh e2e: TestE2ECore and tools/e2e/run.sh): the device-smoke systemd image
# (tools/device-smoke/test-systemd.Dockerfile) plus an OpenSSH server, which managed SSH (pb ssh) bridges to.
FROM ubuntu:24.04
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update -qq && apt-get install -y -qq systemd systemd-sysv dbus sudo python3 curl ca-certificates iproute2 iptables procps openssh-client openssh-server nftables libnss3-tools \
 && apt-get clean && rm -rf /var/lib/apt/lists/* && systemctl enable ssh
RUN (userdel -r ubuntu 2>/dev/null || true) && useradd -m -u 1000 -s /bin/bash pbt && echo "pbt ALL=(ALL) NOPASSWD:ALL" > /etc/sudoers.d/pbt && chmod 440 /etc/sudoers.d/pbt
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
