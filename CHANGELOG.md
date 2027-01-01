# Changelog

Release notes for Paperboat, newest first; the top section becomes the notes of the next release. Releases are tagged `YYYY.MM.DD.X`; the client, server,
relay and edge are released together. This file starts at the launch release; earlier builds were
pre-release and are not listed.

## Launch release

First public release.

- **Machines:** `pb` for Linux (amd64, arm64), macOS (Apple Silicon) and Windows (amd64, arm64), installed
  with one command and updated automatically from signed release metadata.
- **Terminals and commands:** terminals that survive disconnects and reconnect with replay, `pb exec`,
  managed `pb ssh`, `scp`, `sftp` and `rsync`, all end-to-end encrypted, peer-to-peer where the network
  allows and through a relay where it does not.
- **Files:** resumable transfers between machines and a per-machine Inbox.
- **Tunnels:** `pb tunnel` shares a local app at once or lasts for good, with HTTP, public TCP and UDP, TLS
  pass-through and private routes, custom domains and a request inspector. `pb share` makes a link to files.
- **ENV:** end-to-end encrypted environment variables with personal and team vaults and recovery codes.
- **Teams:** roles, access policy, API tokens, config sync, audit log, and SSO and SCIM on the Team plan.
- **Terminal recordings** for teams, and **MCP** access for agents.
- **Web console** for machines, sessions, tunnels, ENV and teams, and an **Android app**.
- **Self-hosting:** run all of Paperboat on your own machine with `pbh`, or only a relay and edge; a
  machine can also run in a container.
