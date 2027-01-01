# Contributing

Thanks for helping. Paperboat is young and changes quickly, so a short conversation first
saves wasted work.

- **Bugs:** open an issue with your `pb version`, OS, and what `pb doctor` reports. Security problems go the private way
  of [SECURITY.md](SECURITY.md).
- **Small fixes** (typos, docs, obvious bugs): send a pull request.
- **Features or behaviour changes:** open an issue first and wait for agreement before
  writing code.

A new issue is labelled `state: needs triage`; a maintainer replaces that with `state: needs info`, `state: confirmed`,
`state: duplicate` or `state: wontfix`. A confirmed issue closes when the pull request that says `Fixes #<number>` merges.
The labels are listed in [.github/labels.tsv](.github/labels.tsv).

## Developing

Go 1.27 or later; the modules are tied together by `go.work`. `make build` puts the binaries in `.build/`, `make test` runs
vet and the unit tests.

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

## Where things go

- The table in the [README](README.md#how-its-built) names the packages. Code that two of them need goes to `shared/` (Go)
  or `packages/ui/` (web).
- Root `tools/` holds only what several packages or the whole repository use. What one package needs lives in that
  package's own `tools/`. Nothing belongs in both.
- Every package has a README: its name and what it is, then the headings **How it works**, **Run it**, **Test it**,
  **Settings**, **Layout** and **Licence**, in this order. CI checks them.
- Documentation for users is on the documentation site (`docs/site/`), not in the packages.

## Pull requests

- One change per pull request, with a test that fails without it where possible.
- Run `make test` (and `bun run check` in `console/` for console changes) before pushing. `make hooks` checks formatting
  before every commit and push.
- Describe what broke or is missing, the cause, and how you checked the fix.

Every pull request runs the fast checks: format, lint, build and unit tests of what it touches, and the
[Contributor License Agreement](CLA.md) (you keep your rights in your work). `CI` is the one result of them; the full set
for all platforms runs in the merge queue. A pull request from a fork gets no secrets, and its checks start after a
maintainer approves them.

`main` changes only through a pull request with `CI` and `CLA` green and the approval of a code owner
([.github/CODEOWNERS](.github/CODEOWNERS)); nobody force-pushes or deletes it. A repository admin may merge without the
second person, which is how a single maintainer merges their own work: `gh pr merge <number> --rebase --admin`, once both
checks are green.

## Releases

A release is a tag `year.month.day.number` (`2027.01.05.0`) on a green commit of `main`, made by `deploy/release.py`; only
maintainers make or move such tags. The run waits for an approval in the `release` environment before it drafts the
release, whose notes are the top section of [CHANGELOG.md](CHANGELOG.md).

Please follow the [Code of Conduct](CODE_OF_CONDUCT.md).
