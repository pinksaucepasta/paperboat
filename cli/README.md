# cli

## What it is

`pb`, the Paperboat command, and the service it installs on every machine. It opens terminals, runs commands, moves
files and publishes tunnels, and on the machine itself it serves those requests.

## How it works

```
pb (your computer) ──── end-to-end encrypted, direct or through a relay ──── pb daemon (your machine)
      └────────────── control plane: sign-in, machines, authorization ─────────────┘
```

- One binary is both: `pb <command>` is the client, `pb daemon` is the service that owns terminals, tunnels, the
  Inbox and updates.
- The control plane decides who may reach a machine. Terminal, file and private tunnel traffic goes between the two
  ends, never through it.
- Secrets are kept in the operating system's credential store.
- The menu bar and tray app (`cmd/pb-tray`) rides inside `pb`; `appcore/` is the core of the Android app.
- [docs/threat-model.md](docs/threat-model.md) says what is trusted and what each server can see.

## Run it

People install `pb` with the installer or a command from the console; the user guide is the documentation site
(`docs/site/`). From `cli/`:

```sh
make build          # bin/pb
bin/pb --help
make install        # install bin/pb and the man pages under PREFIX, by default /usr/local
```

The release workflow builds one `pb` per platform and architecture and signs it with TUF metadata and
`SHA256SUMS`. The installers (`tools/install.sh`, `tools/install.ps1`) verify the signature before they run anything.
`make dev` at the repository root runs a server to point your build at.

A machine can also be a container (`deploy/self-hosted/compose.yaml`). Build its image from the repository root:

```sh
docker build -f cli/deploy/container/Dockerfile --build-arg PAPERBOAT_VERSION=<release> -t paperboat .
```

## Test it

From `cli/`, with `ripgrep` installed:

```sh
make test       # all tests
make race       # with the race detector
make check      # dependencies, source rules, metrics, formatting, generated code, vet, tests and build
make cli-docs   # rewrite the man pages after changing help text
make generate   # regenerate database code
```

Windows tests need a normal user's logon session, so they run in CI, not over SSH.

## Settings

`pb config` shows and changes settings, and the console's address comes from the server. A build takes the server's
address and version from `-ldflags` (`DEFAULT_SERVER_URL` and `VERSION` in the [Makefile](Makefile)).

## Layout

| Path | What |
|---|---|
| `cmd/pb/` | the commands |
| `cmd/pb-tray/`, `cmd/*-wasm/` | the menu bar app, and the console's terminal and ENV engines |
| `internal/hostruntime/` | the service on a machine |
| `internal/peertransport/`, `internal/tunnel/` | connections between machines |
| `internal/config/`, `internal/preferences/` | local configuration and personal preferences |
| `appcore/` | the Android app's Go core |
| `tools/` | installers, release builders and checks |
| `deploy/` | running a machine in a container |
| `docs/` | the man pages and the threat model |
| `upstream/` | [code taken from other projects](upstream/NOTICE.md) |

## Licence

MIT, see [LICENSE](LICENSE). Code from other projects keeps its own licence (`upstream/licenses/`).
