# Development on one computer

`make dev` runs what a self-hosted Paperboat on one machine has: PostgreSQL, the server, console, admin panel, a node (edge and relay), file
storage, error tracker and watcher, and it builds a `pb` for it. Only backups are left out. It needs Go, [Bun](https://bun.sh) and Docker, on
Linux, macOS or in WSL2, and does not touch a `pb` that is installed.

```sh
make dev          # Ctrl+C stops it and keeps the data
make start        # the same as a release has it: built once, nothing is watched
make dev-info     # addresses and accounts, how to join a computer, phone or container
make dev-code     # the admin's authenticator code now
make dev-logs     # what the parts write; PART=server shows one
make dev-reset    # delete the data and start over
```

- A change to the console or admin panel shows in the open page. A change to a Go part rebuilds and restarts it; when it does not compile, the
  running one stays.
- `make start` again, after a `git pull` or while it runs, rebuilds what changed. It uses the data of `make dev`; only one of the two runs at a time.
- Everything is in `.dev/`, with passwords made for this checkout. The log is `.dev/dev.log`.

## Certificates

Tunnels and browser terminals use https with certificates of `.dev/certificates/ca.pem`. Trust it in your browser, or go past the warning. It is
good only for the development domain. Errors of a page reach the error tracker once the browser trusts it.

## Docker Desktop on a Mac

Turn on "Enable host networking" under Settings, Resources, Network.

## Your own PostgreSQL

`PAPERBOAT_DEV_DATABASE=postgres://… make dev`, with an empty database. Its user must be allowed to make users and databases, because the error tracker
gets its own. On a Mac this also works without Docker, then without file storage and error tracker.

## Other computers and phones

**Join a computer:** copy `.dev/bin/pb` to it, then `./pb install && pb login`. Only one `pb` runs on a computer: where one is installed, use the container
command of `make dev-info`.

They cannot reach `.localhost` names. Point the DNS record `*.dev.example.com` at this computer's address in your network and run
`PAPERBOAT_DEV_DOMAIN=dev.example.com make dev`. Every computer and phone must then trust `.dev/certificates/ca.pem`, unless Let's Encrypt makes the
certificates with an API token of your DNS provider:

```sh
export PAPERBOAT_CERTIFICATES_DNS_PROVIDER=cloudflare
export PAPERBOAT_CERTIFICATES_DNS_SETTINGS='{"api_token":"..."}'
```

## A Linux server in a cloud

Point the DNS record at its public address, also when the cloud keeps that address in front of the server. The sign-in pages and the API are then on the
internet: use `make start` there, and keep the passwords to yourself. Open these ports in the cloud's firewall and the server's own:

| Ports | Protocol | For |
|---|---|---|
| 80, 443, 7272, 7274, 7277 | TCP | web pages, tunnels, relay |
| 443, 7273, 7274, 7275 | UDP | direct connections, relay |
| 10000–59999 | TCP and UDP | TCP and UDP tunnels |

While it runs, two `iptables` rules lead the public address back to the server.
