# Paperboat

Access to your own machines from anywhere: terminals that survive disconnects, remote
exec, SSH/SCP/rsync, file transfer, tunnels, and encrypted environment
variables. Connections are end-to-end encrypted and peer-to-peer where the network allows.
Paperboat runs in userspace, so it works alongside your existing VPN instead of replacing it.

Paperboat is in beta. Linux (amd64 and arm64), macOS (Apple Silicon) and Windows (amd64 and arm64) are supported.

## Using

Install with the command shown in the web console, then:

```sh
pb login              # sign in and add this computer
pb                    # your machines, running sessions, links and files
pb ls                 # list your machines
pb <machine>          # open a terminal on one
pb tunnel 3000       # share a local port with a tunnel that ends by itself
```

The [install guide](cli/docs/install.md), [CLI guide](cli/docs/cli.md) and
[command reference](cli/docs/cli/README.md) cover the rest; [how Paperboat protects your machines](cli/docs/threat-model.md)
says what is encrypted and what is not. To run all of Paperboat on your own machine, see
[self-hosting](docs/self-hosting.md); to host only the relay or the edge, see [`helper/`](helper/README.md).
Release notes are in [CHANGELOG.md](CHANGELOG.md).

## Repository

| Directory | What |
|---|---|
| `cli/` | `pb`, the CLI and the background service that runs on each machine |
| `server/` | control plane: accounts, teams, authorization |
| `relay/` | relay used when a direct connection is not possible |
| `edge/` | edge for tunnels |
| `helper/` | `pbh`, installs and manages a self-hosted relay and edge |
| `shared/` | Go packages used by more than one of the above |
| `console/` | web console (Next.js) |
| `marketing/` | website (Astro) |

## Building

Go 1.27 or later. The Go modules are tied together by `go.work`.

```sh
make build    # binaries in .build/
make test     # vet and unit tests
```

## Bugs and security

Report bugs in [issues](https://github.com/pinksaucepasta/paperboat/issues). Report security problems privately, see [SECURITY.md](SECURITY.md).

## License

`server/`, `console/` and `admin/` are AGPL-3.0, except `server/ee/`, which needs a commercial subscription in
production ([its licence](server/ee/LICENSE)). Everything else is MIT. See [LICENSE](LICENSE).
