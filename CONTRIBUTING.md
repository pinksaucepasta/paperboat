# Contributing

Thanks for helping. Paperboat is young and changes quickly, so a short conversation first saves wasted work.

- **Bugs:** open an issue with your `pb version`, your system, and what `pb doctor` reports.
- **Security problems:** never in an issue. Follow [SECURITY.md](SECURITY.md).
- **Small fixes** (typos, documentation, obvious bugs): send a pull request.
- **Features and changes in behaviour:** open an issue first and wait for agreement before you write code.

Everyone here follows the [Code of Conduct](CODE_OF_CONDUCT.md).

## Set up

You need the Go release in [.go-version](.go-version) and [Bun](https://bun.sh) in the version `package.json` names. Docker is needed for
`make dev` and for tests that use PostgreSQL.

```sh
make build                     # the programs, in .build/
make test                      # vet and unit tests of every Go module
bun install && bun run check   # web packages: format, lint, types, tests
make hooks                     # once: checks formatting before each commit and push
```

To run one test: `cd cli && go test ./internal/policy -run TestName`, or `bun test lib/name.test.ts` in a web package.

## Run all of it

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

The [README](README.md#how-its-built) says what each folder is. Every package is laid out the same way, and CI checks it:

| Package | At its top level |
|---|---|
| Go programs: `cli`, `server`, `relay`, `edge`, `helper` | `cmd/` programs, `internal/` code, `deploy/` image and installer, and `docs/` and `tools/` where there is something to put in them |
| Web packages | the settings files their tools look for; code in `app/` or `src/`, `components/` and `lib/`; scripts in `tools/`; the image in `deploy/` |

- Code that two Go programs need goes to `shared/`, code that console and admin need to `packages/ui/`. A package used by one program lives in it.
- A script that one package needs lives in its own `tools/`. Root `tools/` is for what several packages or the whole repository use.
- Every package has a README with the headings **What it is**, **How it works**, **Run it**, **Test it**, **Settings**, **Layout** and
  **Licence**, in this order.
- Documentation for users is in `docs/site/`, not in the packages.
- The top level has one of each: `Makefile`, `renovate.json`, `.dockerignore`.

## Pull requests

- One change each. Say what broke or is missing, why, and how you checked the fix.
- A change in behaviour comes with a test that fails without it.
- Something people will notice gets a line in [CHANGELOG.md](CHANGELOG.md).
- Code you copy from elsewhere, or a file you add from another project, gets a row in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
- You may use AI tools. You are responsible for the result: read it, understand it and test it before you send it.
- Accept the [Contributor License Agreement](CLA.md) by ticking its box. You keep your rights in your work.

Every pull request runs the quick checks: format, lint, build and unit tests of what it touches. The full set, for every platform, runs in
the merge queue. A pull request from a fork gets no secrets, and its checks start after a maintainer approves them.

`main` changes only through a pull request with `CI` and `CLA` green and the approval of a [code owner](.github/CODEOWNERS).

## Issues

A new issue is labelled `state: needs triage`. A maintainer changes that to `state: needs info`, `state: confirmed`, `state: duplicate` or
`state: wontfix`. A confirmed issue closes when a pull request that says `Fixes #<number>` merges. [All labels](.github/labels.tsv).

## For maintainers

- While there is only one, a maintainer merges their own work with `gh pr merge <number> --rebase --admin`, once both checks are green.
- A release is a tag `year.month.day.number`, such as `2027.01.05.0`, on a green commit of `main`. `tools/release/release.py` makes it, the
  `release` environment waits for an approval, and the notes are the top section of the changelog. See
  [tools/release](tools/release/README.md).
