# Paperboat

Access to your own machines from anywhere: terminals that survive disconnects, remote
exec, SSH/SCP/rsync, file transfer, tunnels, and encrypted environment
variables. Connections are end-to-end encrypted and peer-to-peer where the network allows.
Paperboat runs in userspace, so it works alongside your existing VPN instead of replacing it.

Paperboat is in beta. Linux (amd64 and arm64), macOS (Apple Silicon) and Windows (amd64 and arm64) are supported,
with an Android app for your phone.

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
[self-hosting](docs/self-hosting.md); to add a relay and tunnel edge of your own, see [`helper/`](helper/README.md).
Release notes are in [CHANGELOG.md](CHANGELOG.md).

## Repository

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
| `docs/` | contracts between the packages |
| `deploy/` | the gated release of a hosted Paperboat |
| `e2e/` | a walk through the product on machines you name |
| `tools/` | scripts that several packages use; what one package needs is in its own `tools/` |

Each package's README says how it works and how to run and test it.

## Building

Go 1.27 or later. The Go modules are tied together by `go.work`.

```sh
make build    # binaries in .build/
make test     # vet and unit tests
```

## Developing

`make dev` runs on this computer what a self-hosted Paperboat on one machine has: PostgreSQL, the server, console, admin panel, a
node (edge and relay), file storage (Garage), error tracker (GlitchTip) and the watcher, and builds a `pb` for it. Only backups are
left out. It needs Go, [Bun](https://bun.sh) and Docker, on Linux, macOS or in WSL2, and does not touch a `pb` that is installed.

```sh
make dev          # Ctrl+C stops it and keeps the data
make start        # the same without development mode
make dev-code     # the admin's authenticator code now
make dev-info     # all addresses and accounts, how to join a computer, phone or container
make dev-logs     # what the parts write; PART=server shows one
make dev-reset    # delete the data and start over
```

It prints where to sign in and with what; `make dev-info` has the rest. The passwords are made for this checkout. What the parts
write is in `.dev/dev.log`; a part that ends by itself shows its last lines in the terminal. A change to console or admin panel shows in the open page; a change to a Go part
rebuilds and restarts that part, and an error leaves the running one alone. Everything is in `.dev/`, except what Next.js and
`bun install` write.

`make start` builds console, admin panel and programs once, as a release has them, and watches nothing. After a `git pull` run it
again, also while it runs: it stops the old one, rebuilds what changed and starts. It has the data of `make dev`; only one of the
two runs at a time.

- **Browser**: tunnels and browser terminals are https with certificates of `.dev/certificates/ca.pem`. Trust it in your browser,
  or go past the warning. It is only good for the development domain.
- **Errors** of all parts arrive in the error tracker; those of a page in your browser do once it trusts that certificate.
- **Docker Desktop** (macOS): turn on "Enable host networking" under Settings, Resources, Network.
- **Own PostgreSQL**: `PAPERBOAT_DEV_DATABASE=postgres://… make dev`, with an empty database. Its user must be allowed to make users
  and databases: the error tracker gets its own beside it. On a Mac this also works without Docker, then without file storage and
  error tracker.
- **Other computers and phones** cannot reach `.localhost` names. Make the DNS record `*.dev.example.com` lead to this computer's
  address in your network and run `PAPERBOAT_DEV_DOMAIN=dev.example.com make dev` (or `make start`). With the key of your DNS company Let's Encrypt
  makes the certificates and nothing has to be trusted by hand:

  ```sh
  export PAPERBOAT_CERTIFICATES_DNS_PROVIDER=cloudflare
  export PAPERBOAT_CERTIFICATES_DNS_SETTINGS='{"api_token":"..."}'
  ```

  Without it, every computer, browser and phone must trust `.dev/certificates/ca.pem` first.
- **A cloud server** (Linux) works the same way with its public address in the DNS record, also when the cloud keeps that address
  in front of the server. Open TCP 80, 443, 7272, 7274 and 7277 and UDP 443, 7273, 7274 and 7275 in the cloud's firewall and the
  server's own, and 10000-59999 for TCP and UDP tunnels. The sign-in pages and the API are then on the internet, so use
  `make start` there and keep the passwords to yourself. While it runs, two `iptables` rules lead the public address back to the server.
- **Join a computer**: copy `.dev/bin/pb` to it, then `./pb install && pb login`. On a computer that already has `pb`, use the
  container command instead: only one `pb` runs on a computer.

## Bugs and security

Report bugs in [issues](https://github.com/pinksaucepasta/paperboat/issues). Report security problems privately, see [SECURITY.md](SECURITY.md).

## License

`server/`, `console/` and `admin/` are AGPL-3.0, except `server/ee/`, which needs a commercial subscription in
production ([its licence](server/ee/LICENSE)). Everything else is MIT. See [LICENSE](LICENSE).
