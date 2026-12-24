# Paperboat containers

`pb daemon --foreground` runs Paperboat as a container's main command (see
[operations](../../docs/operations.md#containers-pb-daemon---foreground)). It is one supervisor in Go,
the only process manager: it checks the state tree, enrolls the machine on the first start from
`PAPERBOAT_ENROLLMENT_CREDENTIAL` (a token from `pb machine add`) and runs `paperboat hostd` as the
user that started it: root in a stock container, or uid N in a container run with `--user N`. There is no
separate service account. It also does what a service install gives hostd: it publishes the session owner
descriptor, runs the session owner as a child and serves hostd's start request for it with the updater's code. Hostd owns managed SSH channels, file
transfers, temporary tunnels and live relay or direct streams; the session owner holds the terminal PTYs. There is no in-container updater: a new version is a new
image or binary and a restart.

Any Linux container works: install `pb` with the one-liner (on a machine without systemd it only
copies the binary) and make `pb daemon --foreground` the main command. The image built from this
directory's `Dockerfile` does the same with `tini` as PID 1 to reap orphaned processes. No Paperboat image is
published to a registry; you build it yourself (see [Building the image](#building-the-image)).

State lives under the service user's home: `$XDG_STATE_HOME` (default `~/.local/state`), in
`paperboat/runtime` (enrollment and sign-in, shared with that user's `pb`) and `paperboat-container`
(hostd's token, session owner descriptors, sockets). Keep it on a volume to keep the same machine
when the container is re-created. The image built from this directory runs as the unprivileged
`paperboat` user (uid `10001`, home `/workspace`) with `XDG_STATE_HOME=/state`, so its
volumes are `/state` and `/workspace`. Never mount them from a less-trusted container,
and never copy the state volume between machines: it holds this machine's identity.

The supervisor rejects unexpected ownership, symlinks and a malformed capability token.

## Running pb commands in the container

Run `pb` as the user the service runs as; terminals open as that user. In a stock container that is
root, so `docker exec <container> pb send ...` (and `pb login`, `pb inbox`, `pb exec`) just work. With
`--user N`, and in the supplied image, `docker exec` without `-u` already is that user. Without
systemd, `pb` starts that user's daemon as a detached process that outlives the `docker exec`.

## Containers without root

A container run with `--user N` or `runAsNonRoot`, and the supplied image, has the same features as any machine,
also when `N` has no entry in `/etc/passwd` (set `HOME` to a directory it can write). What differs:

- **Machine names, `127.100.x.y` addresses and https names** work without firewall rules: Paperboat checks every
  connection instead and serves only programs of the same user id inside this container. A program of another user id,
  or of another container that shares its network (a sidecar), is refused; `pb doctor` names the last one. UDP ports are checked the
  same way, packet by packet: a program that sends one packet and exits at once may be refused, because nobody can tell
  whose it was.
  Containers that also share the process list (`shareProcessNamespace`, `--pid=container:`) count as one container.
- **Sidecars**: containers that share this one's network can still get in its way. One that runs as root with
  `CAP_NET_RAW`, which Docker and most Kubernetes runtimes give root by default, can read the traffic to `127.100.x.y` and forge UDP
  packets: drop that right in sidecars (`--cap-drop NET_RAW`, or `capabilities: {drop: [ALL]}`). Any program can also
  listen first on a `127.100.x.y` port that Paperboat does not hold. SSH and https notice the wrong machine; plain TCP
  and http do not.
- **Kubernetes volumes**: a `runAsNonRoot` pod gets its volumes owned by root and writable by others. Paperboat accepts
  such a volume for its state and as the home directory; mount it only in containers you trust as much as this one.
- **Ports below 1024** (https names use 443) need the kernel's permission. Docker gives it to every user. Where
  rootless Podman (with `--user`) or a Kubernetes runtime does not, set the sysctl `net.ipv4.ip_unprivileged_port_start=0`; `pb doctor` says so.
- **Certificates for https names**: only root can change the system's trust. Programs Paperboat starts (terminals,
  `pb exec`) trust them by themselves; for others, set the variable `pb doctor` prints.
- **`pb ssh` into the container** needs `openssh-server` in the image and an account for `N`: OpenSSH serves no user id
  without one. `pb connect` and `pb exec` need neither.
- **Recipes** (`PB_RECIPE`): the values go to that user's own startup files and config directory instead of `/etc`, so
  other users of the container do not get them.
- **Updates**: a new image, or the install command run again as that user, then a restart.

## Building the image

From the repository root (the cli builds next to the relay and shared modules):

```sh
docker build -f cli/deploy/container/Dockerfile --build-arg PAPERBOAT_VERSION=2026.11.17.1 -t paperboat .
```

## Self-hosted container

Use [../self-hosted/compose.yaml](../self-hosted/compose.yaml). Set `PAPERBOAT_CONTROL_URL` and, for
the first start only, `PAPERBOAT_ENROLLMENT_CREDENTIAL`; remove the credential afterwards. A restart
with the state volume needs neither a token nor a machine ID. No host port is
exposed (the image's sshd listens on the container's loopback only); all connectivity uses normal Paperboat direct
or relay paths.

## Operational boundary

An image replacement, pod eviction, node loss or administrator container restart is
supervisor-class maintenance. Schedule it through the maintenance approval flow when protected
workloads are present, and keep the two volumes attached.
