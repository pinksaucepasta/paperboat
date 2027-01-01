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
go build -ldflags "-X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.DefaultServerURL=<server address>" -o bin/pb ./cmd/pb
bin/pb --help
sudo install -m 0755 bin/pb /usr/local/bin/pb
sudo install -m 0644 docs/man/man1/pb*.1 /usr/local/share/man/man1/
```

The release workflow builds one `pb` per platform and architecture and signs it with TUF metadata and
`SHA256SUMS`. The installers (`tools/install.sh`, `tools/install.ps1`) verify the signature before they run anything.
`make dev` at the repository root runs a server to point your build at.

A machine can also be a container (`deploy/self-hosted/compose.yaml`). Build its image from the repository root:

```sh
docker build -f cli/deploy/container/Dockerfile --build-arg PAPERBOAT_VERSION=<release> \
  --build-arg PAPERBOAT_COMMIT="$(git rev-parse HEAD)" -t paperboat .
```

From `cli/`, `tools/verify-container-image.sh` and `tools/verify-container-compose.sh` check the image and compose files.

## Test it

From `cli/`, with `ripgrep` installed:

```sh
go test -count=1 -timeout 12m ./...                        # all tests
go test -race -p 1 -count=1 -timeout 12m ./...             # with the race detector
go test ./cmd/pb -run TestCLIReference -args -update-cli-docs   # rewrite the man pages after changing help text
go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.30.0 generate && go generate ./...   # regenerate database code
go run ./tools/metric-schema -write docs/metrics.json     # rewrite the metric list after a metric changes
```

Windows tests need a normal user's logon session, so they run in CI, not over SSH.

## Settings

`pb config` shows and changes settings, and the console's address comes from the server. A build takes the server's
address and version from `-ldflags` (`tools/build-release-asset.sh` sets all of them for a release).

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
| `docs/` | the man pages, the metric list and the threat model |
| `upstream/` | [code taken from other projects](upstream/NOTICE.md) |

## Licence

MIT, see [LICENSE](LICENSE). Code from other projects keeps its own licence (`upstream/licenses/`).
