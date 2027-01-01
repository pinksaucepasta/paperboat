# Paperboat

Use every machine like it's right in front of you.

![The machines page of the web console](marketing/src/assets/front/machines.png)

- **Terminals** that survive disconnects, from any computer, browser or phone
- **SSH, commands and files** on every machine, without opening a port
- **Tunnels** that put a local app on a public address, or only on your own machines
- **Encrypted secrets, and config** that stays in sync across your computers

Connections between your machines are end-to-end encrypted, and direct where the network allows. Paperboat runs next to
your VPN and does not replace it.

It is in public alpha for Linux, macOS (Apple Silicon) and Windows, with an app for Android. Use
[our cloud](https://paperboat.cloud), or [host it yourself](docs/site/self-hosting.mdx).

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
the [release notes](CHANGELOG.md), and what comes next in the [roadmap](ROADMAP.md).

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
| `e2e/` | a walk through the product on machines you name |
| `tools/` | scripts that several packages use; what one package needs is in its own `tools/` |

Each package's README says how it works and how to run and test it.

Go and Next.js, with an Astro website and a Flutter app. `make dev` runs all of it on your computer; see
[CONTRIBUTING.md](CONTRIBUTING.md#run-all-of-it).

Report bugs in [issues](https://github.com/pinksaucepasta/paperboat/issues) and security problems privately, see
[SECURITY.md](SECURITY.md).

## Licence

| Part | Licence |
|---|---|
| `server/`, `console/`, `admin/` | [AGPL-3.0](server/LICENSE): use, change and host it; if others use your changed version, also over a network, offer them its source |
| `server/ee/` | [commercial](server/ee/LICENSE): what only the hosted service needs; not part of a self-hosted server |
| everything else | [MIT](LICENSE) |

Code of others that is part of Paperboat is listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md). The name and logo are not licensed:
see [TRADEMARKS.md](TRADEMARKS.md).
