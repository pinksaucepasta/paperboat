# Changelog

What changed for people who use Paperboat, newest first. `pb`, the server, relay, edge, console, admin panel and app are released together under
one version, `year.month.day.number`.

<!--
How to write here
- The top section is the next release. Its text becomes the release notes, word for word. When the release is out, its heading becomes
  the version and the day, `## 2027.01.05.0 (5 January 2027)`, and a new "## Next release" goes above it.
- Add your line in the pull request that makes the change, under Added, Changed, Fixed, Removed or Security.
- One line for one change, from the reader's side: what they can do now, or what no longer goes wrong. Start with the part in bold.
- Say what they have to do themselves, if anything. Leave out refactoring, tests and anything they cannot notice.
-->

## First release

- **Machines:** `pb` for Linux (amd64, arm64), macOS (Apple Silicon) and Windows (amd64, arm64), installed with one command
  and kept up to date from signed releases.
- **Terminals and commands:** terminals that survive a lost connection, `pb exec`, and `pb ssh`, `scp`, `sftp` and `rsync` without managing
  keys. End-to-end encrypted, directly between the machines where the network allows, through a relay where it does not.
- **Files:** transfers that continue after an interruption, and an Inbox on every machine.
- **Tunnels:** a link to a local app, for an hour or for good, with HTTP, TCP, UDP and TLS, own domains and a request inspector.
  `pb share` makes a link to files.
- **Services:** an app, a device or a whole network near a machine under a private name, and a machine as exit node for your browser.
- **ENV:** end-to-end encrypted environment variables, with personal and team vaults and recovery codes.
- **Teams:** roles, access policy, API tokens, config sync, audit log and terminal recordings; single sign-on and SCIM on the Team plan.
- **Agents:** an MCP server and a skill for AI agents.
- **Web console and Android app.**
- **Self-hosting:** all of Paperboat on your own server with `pbh`, or only a relay and an edge. A machine can also run in a container.
