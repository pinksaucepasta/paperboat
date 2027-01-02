# helper

## What it is

`pbh` installs and manages Paperboat on your own Linux machine: the whole server under your own domain, some of its
parts, or only a node. A node is a relay and a tunnel edge.

## How it works

`pbh` reads one settings file and makes the machine match it: PostgreSQL, the server, console, admin panel, file
storage and proxy as containers, a node beside them, all under one systemd service.

```
/etc/paperboat/paperboat.env ── pbh apply ──> containers ── paperboat-selfhost.service
```

### Upgrades

`pbh update` never replaces the serving server in place.

1. The new server image checks the settings against the database; nothing has changed yet.
2. pbh prints a restore point and runs the migrations the old server can run beside.
3. The new server starts beside the old one and must answer `/readyz`.
4. The proxy moves traffic over in steps, watching health and errors, with no restart and no dropped connection.
5. The old server drains and stops, then the remaining migrations run.

A failed check before step 5 sends everything back to the old server.

## Run it

Supported hosts are Ubuntu and Debian on amd64 or arm64 with systemd; the installer adds Docker. The installer is
`deploy/install.sh`, served by the control plane's download host:

```sh
curl -fsSL <installer address>/selfhost | sh
```

To add a node to an account, copy the command the console shows (Network, your region, Add node). From a checkout,
`go build ./cmd/pbh` in `helper/` builds the program.

### Install the server

```sh
sudo pbh                # asks what to set up and writes the settings file
sudo pbh apply --check  # says whether the settings are good, changes nothing
sudo pbh apply
sudo pbh admin link     # a one-time link into the admin panel
```

`pbh help` lists every command and `pbh <command> --help` its flags; `man pbh` has the same text. The user guide is on
the documentation site ([`docs/site/`](../docs/site) at the repository root).

## Test it

From `helper/`:

```sh
go vet ./...
go test ./...
go test ./cmd/pbh -run TestCLIReference -update-cli-docs   # rewrite the man pages and the site's pbh page after changing help text
bash deploy/test-install-args.sh                           # the installer's arguments, every tool stubbed
```

`deploy/test-one-machine.sh` and `deploy/test-two-machines.sh` install for real: run them only on throwaway machines,
as CI does. `deploy/test-selfhost-database.sh` and `deploy/test-selfhost-restore.sh` run PostgreSQL, the backups and a
restore in Docker containers (they need Docker and sudo). Files named `<release>-*` under `testdata/` hold what that
earlier release wrote, which the tests read again.

## Settings

Everything is one file, `/etc/paperboat/paperboat.env`, root only. The server's settings in it are described in
[`../server/deploy/.env.example`](../server/deploy/.env.example); `PAPERBOAT_PARTS` says what runs on the machine.
A name nothing reads is refused, so a typo is caught before anything changes.

## Layout

| Path | What |
|---|---|
| `cmd/pbh/` | the command |
| `cmd/paperboat-dev-services/` | file storage, error tracker and watcher for `make dev` |
| `cmd/paperboat-dev-node/` | the node of `make dev`: one edge and one relay |
| `internal/selfhost/` | a node's installation: claim, settings and the supervisor of its relay and edge |
| `internal/reportcause/` | error report causes |
| `internal/containers/` | the containers of every part |
| `internal/database/` | PostgreSQL, its backups and restore |
| `internal/settings/` | the settings file |
| `internal/proxycert/` | the certificate of the machine's HTTPS proxy |
| `internal/selfupdate/` | checks and unpacks a signed pbh |
| `internal/report/` | what the machine reports to the server |
| `internal/steps/` | what an installation is doing, one line per step |
| `internal/manpages/` | the man pages built into pbh |
| `deploy/` | `install.sh` (the installer), `package-selfhost.sh` (the release's packages; `build-pbh.sh` builds pbh for them) and their tests |

The relay and edge programs are in [`../relay`](../relay/README.md) and [`../edge`](../edge/README.md).

## Licence

MIT, see [LICENSE](LICENSE).
