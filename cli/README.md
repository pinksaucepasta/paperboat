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
([`docs/site/`](../docs/site) at the repository root). From `cli/`, with the Go release `.go-version` names:

```sh
go build -o bin/pb ./cmd/pb                   # bin/pb
bin/pb --help
sudo bin/pb __man-pages --directory /usr/local/share/man --no-customization   # its man pages
```

Source names no server. A build reaches one with `--server`, the configuration, or an address stamped at build time:
`-ldflags "-X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.DefaultServerURL=https://api.example.test"`.

The release workflow builds one `pb` per platform and architecture with `tools/build-release-asset.sh` and signs it
with TUF metadata and `SHA256SUMS`. The installers (`tools/install.sh`, `tools/install.ps1`) verify the signature
before they run anything. `make dev` at the repository root runs a server to point your build at.

### A machine in a container

Build the image from the repository root, then start it. The enrollment token is only for the first start
(`pb machine add` prints one); the state volume keeps the enrollment.

```sh
docker build -f cli/deploy/container/Dockerfile --build-arg PAPERBOAT_VERSION=<release> -t paperboat .
PAPERBOAT_IMAGE=paperboat PAPERBOAT_CONTROL_URL=<server address> PAPERBOAT_ENROLLMENT_CREDENTIAL=<token> \
  docker compose -f cli/deploy/container/compose.yaml up -d
```

`<release>` has the form `2026.01.02.3`.

## Test it

From `cli/`, with `ripgrep` installed:

```sh
go vet ./...
go test -timeout 12m ./...
go test -race -p 1 -timeout 12m ./...
```

Windows tests need a normal user's logon session, so they run in CI, not over SSH. Files named
`<release>-*.json` under `testdata/` hold what that earlier release wrote, which the tests read again.

### Checks

```sh
sh tools/verify-peer-dependencies.sh            # pinned modules and import rules
sh ../tools/checks/verify-source-policy.sh cli
sh tools/verify-tidy.sh                         # go.mod and go.sum are tidy
sh tools/verify-container-image.sh && sh tools/verify-container-compose.sh
sh ../tools/checks/verify-static-analysis.sh cli
sh ../tools/checks/verify-vulnerabilities.sh cli
sh ../tools/checks/verify-licenses.sh cli
sh tools/run-fuzz-targets.sh                    # every fuzz target, FUZZ_TIME each
LDFLAGS= sh tools/verify-binary-sizes.sh        # release binaries against tools/binary-size-baseline.tsv
```

### Generated files

From `cli/`:

| Files | Command |
|---|---|
| `internal/manpages/man/`, `../docs/site/reference/pb.mdx` | `go test ./cmd/pb -run TestCLIReference -update-cli-docs` |
| `docs/metrics.json` | `go run ./tools/metric-schema -write docs/metrics.json` |
| `internal/hostruntime/store/storesqlc/` | `go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.30.0 generate` |
| `internal/machineguard/wfp/zsyscall_windows.go` | `go run golang.org/x/sys/windows/mkwinsyscall -output internal/machineguard/wfp/zsyscall_windows.go internal/machineguard/wfp/syscall_windows.go` |
| `internal/daemonrpc/proto/*.pb.go` | in that folder, with `protoc` 3.21.12, `protoc-gen-go` v1.36.12 and `protoc-gen-go-grpc` v1.6.2: `protoc --go_out=. --go_opt=paths=source_relative --go-grpc_out=. --go-grpc_opt=paths=source_relative daemon.proto` |
| `cmd/pb/windows_manifest_windows_*.syso` | `go run ./tools/mkwinres -arch amd64 -out cmd/pb/windows_manifest_windows_amd64.syso` (and `arm64`); committed, so that a plain `go build` links the Windows manifest |

## Settings

`pb config` shows and changes settings, and the console's address comes from the server.

## Layout

| Path | What |
|---|---|
| `cmd/pb/` | the commands |
| `cmd/pb-tray/`, `cmd/*-wasm/` | the menu bar app, and the console's terminal and ENV engines |
| `internal/hostruntime/` | the service on a machine |
| `internal/peertransport/`, `internal/tunnel/` | connections between machines |
| `internal/config/`, `internal/preferences/` | local configuration and personal preferences |
| `internal/manpages/` | the man pages and how `pb` installs them |
| `appcore/` | the Android app's Go core |
| `deploy/container/` | the image and compose file that run a machine in a container |
| `docs/` | the threat model and the metrics list |
| `testdata/` | CLI output contracts |
| `tools/` | installers, release builders and checks |
| `upstream/` | [licences of code taken from other projects](upstream/NOTICE.md) |
| `sqlc.yaml` | configuration of the database code generator |

### tools/

| For | Files |
|---|---|
| Installers people run, and their tests | `install.sh`, `install.ps1`, `install*_test.go`, `container_install_linux_test.go`, `test-install-container.sh`, `test-macos-install-preservation.sh` |
| Release: build, sign, publish (`.github/workflows/`) | `build-release-asset.sh`, `package-smoke.sh`, `package-smoke.ps1`, `mkwinres/`, `sign-release-assets.sh`, `release-plan/`, `releaseplan/`, [`tuf-repository/`](tools/tuf-repository/README.md), `publish-tuf-origin.sh`, `test-publish-tuf-origin.sh`, `publication_shell_linux_test.go` |
| Checks (above and CI) | `verify-*.sh`, `verify-license-exceptions.py`, `test_verify_license_exceptions.py`, `binary-size-baseline.tsv`, `run-fuzz-targets.sh` |
| CI test helpers | `root-tests.sh`, `win-test-exec/`, `windows-s4u-qualification.ps1`, `net-blip-refusal/` (golden E2E) |
| Generators | `metric-schema/`, `mkmakers.py` (`internal/lanscan/makers.bin`) |
| Run by hand | `guard-fdstore-check.sh` (before a change to the machine guard), `origin-proxy-matrix.sh` with `origin-proxy-matrix/` |

## Licence

MIT, see [LICENSE](LICENSE). These folders hold code under other licences, listed in
[upstream/NOTICE.md](upstream/NOTICE.md):

| Folder | Licence |
|---|---|
| `internal/peertransport/mesh/` | BSD-3-Clause (Tailscale, Tailcat) |
| `internal/anonymize/` | BSD-3-Clause (NetBird), [LICENSE](internal/anonymize/LICENSE) |
| `internal/machineguard/wfp/` | MIT (WireGuard) |
| `internal/devicedetect/` (its tables) | MIT (T3 Code) |
