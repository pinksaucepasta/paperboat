# Paperboat containers

`pb daemon --foreground` runs Paperboat as a container's main command (see
[operations](../../docs/operations.md#containers-pb-daemon---foreground)). It is one supervisor in Go,
the only process manager: it checks the state tree, enrolls the machine on the first start from
`PAPERBOAT_ENROLLMENT_CREDENTIAL` (a token from `pb machine add`) and runs `paperboat hostd` as the
user that started it: root in a stock container, or uid N in a container run with `--user N`. There is no
separate service account. It also does what a service install gives hostd: it publishes the session owner
descriptor, runs the session owner as a child and serves hostd's start request for it with the updater's code. Hostd owns managed SSH channels, file
transfers, previews and live relay or direct streams; the session owner holds the terminal PTYs. There is no in-container updater: a new version is a new
image or binary and a restart.

Any Linux container works: install `pb` with the one-liner (on a machine without systemd it only
copies the binary) and make `pb daemon --foreground` the main command. The image built from this
directory's `Dockerfile` does the same with `tini` as PID 1 to reap orphaned processes. No Paperboat image is
published to a registry; you build it yourself (see [Building the image](#building-the-image)).

State lives under the service user's home: `$XDG_STATE_HOME` (default `~/.local/state`), in
`paperboat/runtime` (enrollment and sign-in, shared with that user's `pb`) and `paperboat-container`
(hostd's token, session owner descriptors, sockets). Keep it on a volume to keep the same machine
when the container is re-created. The image built from this directory runs as the unprivileged
`paperboat` user (uid `10001`, home `/workspace`) with `XDG_STATE_HOME=/var/lib/paperboat`, so its
volumes are `/var/lib/paperboat` and `/workspace`. Never mount them from a less-trusted container,
and never copy the state volume between machines: it holds this machine's identity.

The supervisor rejects unexpected ownership, symlinks and a malformed capability token.

## Running pb commands in the container

Run `pb` as the user the service runs as; terminals open as that user. In a stock container that is
root, so `docker exec <container> pb send ...` (and `pb login`, `pb inbox`, `pb exec`) just work. With
`--user N` (the supplied image: `paperboat`), use `docker exec -u N <container> pb ...`. Without
systemd, `pb` starts that user's daemon as a detached process that outlives the `docker exec`.

## Building the image

From the repository root (the cli builds next to the relay and shared modules):

```sh
docker build -f cli/deploy/container/Dockerfile --build-arg PAPERBOAT_VERSION=2026.11.17.1 -t paperboat .
```

## Self-hosted container

Use [../self-hosted/compose.yaml](../self-hosted/compose.yaml). Set `PAPERBOAT_CONTROL_URL` and, for
the first start only, `PAPERBOAT_ENROLLMENT_CREDENTIAL`; remove the credential afterwards. A restart
with the state volume needs neither a token nor a machine ID. No SSH daemon or host port is exposed;
all connectivity uses normal Paperboat direct or relay paths.

## Operational boundary

An image replacement, pod eviction, node loss or administrator container restart is
supervisor-class maintenance. Schedule it through the maintenance approval flow when protected
workloads are present, and keep the two volumes attached.
