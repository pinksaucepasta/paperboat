# Contributing

Thanks for helping. Paperboat is young and changes quickly, so a short conversation first saves wasted work.

- **Bugs:** open an issue with your `pb version`, your system, and what `pb doctor` reports.
- **Ideas:** look at the [roadmap](ROADMAP.md) first, then open an issue.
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

`make dev` runs all of Paperboat on this computer, as a self-hosted server on one machine has it, and rebuilds what you change. It needs Docker, on Linux,
macOS or in WSL2, and does not touch a `pb` that is installed.

```sh
make dev          # Ctrl+C stops it and keeps the data
make dev-info     # addresses and accounts, how to join a computer, phone or container
make dev-logs     # what the parts write; PART=server shows one
make dev-reset    # delete the data and start over
```

It prints where to sign in and with what. [docs/development.md](docs/development.md) has the rest: certificates, your own PostgreSQL, other computers and
phones, and running it on a cloud server.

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

A release is a tag `year.month.day.number`, such as `2027.01.05.0`, on a green commit of `main`. `tools/release/release.py` makes it, the
`release` environment waits for an approval, and the notes are the top section of the changelog. See [tools/release](tools/release/README.md).
