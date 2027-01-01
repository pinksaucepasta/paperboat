# Paperboat

Access to your own machines from anywhere: terminals that survive disconnects, remote exec, SSH/SCP/rsync, file transfer,
tunnels, and encrypted environment variables. Connections are end-to-end encrypted and peer-to-peer where the network
allows. Paperboat runs in userspace, so it works alongside your VPN instead of replacing it.

![The machines page of the web console](marketing/src/assets/console/machines.png)

Paperboat is in beta, for Linux (amd64 and arm64), macOS (Apple Silicon) and Windows (amd64 and arm64), with an Android
app for your phone.

## Install

Linux and macOS:

```sh
curl -fsSL https://get.pprbt.dev | sh
```

Windows (PowerShell):

```powershell
irm https://get.pprbt.dev | iex
```

The installer starts the background service and signs the computer in. The Android app is `app-release.apk` on the
[latest release](https://github.com/pinksaucepasta/paperboat/releases/latest).

## Quick start

```sh
pb                    # your machines, running sessions, links and files
pb ls                 # list your machines
pb <machine>          # open a terminal on one
pb tunnel 3000        # share a local port with a tunnel that ends by itself
```

## Documentation

The guides for installing, using and self-hosting Paperboat, and every `pb` command, are in `docs/site/`. What changed is in
the [release notes](CHANGELOG.md).

## How it's built

| Directory | What |
|---|---|
| `cli/` | `pb`, the CLI and the background service that runs on each machine |
| `server/` | control plane: accounts, teams, authorization |
| `relay/` | relay used when a direct connection is not possible |
| `edge/` | edge for tunnels |
| `helper/` | `pbh`, installs and manages a self-hosted Paperboat, or only a relay and edge for one |
| `shared/` | Go packages used by more than one of the above |
| `console/` | web console (Next.js) |
| `admin/` | admin panel of whoever runs the server (Next.js) |
| `packages/ui/` | what console and admin share |
| `app/` | Android app (Flutter) |
| `marketing/` | website (Astro) |
| `status/` | status page (Cloudflare Worker) |
| `brand/` | logos, colours and fonts |
| `docs/` | the documentation site |
| `deploy/` | the gated release of a hosted Paperboat |
| `e2e/` | a walk through the product on machines you name |
| `tools/` | scripts that several packages use; what one package needs is in its own `tools/` |

Each package's README says how it works and how to run and test it.

Go and Next.js, with an Astro website and a Flutter app. `make dev` runs all of it on your computer; see
[CONTRIBUTING.md](CONTRIBUTING.md#developing).

Report bugs in [issues](https://github.com/pinksaucepasta/paperboat/issues) and security problems privately, see
[SECURITY.md](SECURITY.md).

## License

`server/`, `console/` and `admin/` are AGPL-3.0, except `server/ee/`, which needs a commercial subscription in production
([its licence](server/ee/LICENSE)). Everything else is MIT. See [LICENSE](LICENSE).

If you copy MIT code from here, keep "Copyright (c) 2026 Paperboat contributors" and the permission notice with it; if you
use `server/`, `console/` or `admin/`, keep their notices and offer your source, including changes, under AGPL-3.0, also to
people who only use it over a network. The name and logo are not licensed: see [TRADEMARKS.md](TRADEMARKS.md).
