# Using the Paperboat CLI

The [complete command reference](cli/README.md) documents every public `pb` command,
including terminal sessions, SSH/SCP/SFTP/rsync, tunnels, authentication,
configuration, environment variables and vaults, teams, sends, hosted edges, diagnostics,
updates, and runtime management. Each page includes usage, local and inherited
flags with defaults, and links to its parent and children. Commands with examples
in their help include those examples in both formats.

## Read help and man pages

```sh
pb --help
pb tunnel --help
pb tunnel create --help
pb config customize --help
pb tunnel create --help --json
```

The checked-in [man pages](man/man1) use section 1. Spaces in command names become
hyphens: `pb tunnel create` is `pb-tunnel-create(1)`. On systems with a man reader,
from the `cli/` directory of the repository:

```sh
man -l docs/man/man1/pb.1
man -l docs/man/man1/pb-tunnel.1
# Install for your own account, without root:
make install-man MANDIR="$HOME/.local/share/man"
man -M "$HOME/.local/share/man" pb
man -M "$HOME/.local/share/man" pb-tunnel-create
```

The installer's `pb install` step installs the bundled manuals automatically, under
`/usr/local/share/man` on Linux and macOS. The pages come from the verified
executable; no additional download is needed. Re-running the installer repairs and
refreshes installed pages.

`make install` also installs man pages under `PREFIX/share/man`. `install-man`
supports `MANDIR` and `DESTDIR` for system packages or staging. Copying a raw binary
by hand does not extract its bundled manuals. Windows users can read the Markdown
reference or use built-in `--help`; a Unix man reader is not required.

Managed `pb update` refreshes manuals from the verified committed executable.
Manuals remain unchanged if a candidate rolls back before
commit. If extraction fails after commit, the healthy runtime remains active and
the update stays pending while recovery retries; correct directory permissions or
free disk space, then retry `pb update`. Partial page writes are repaired on retry.

## Interactive use

Run `pb` in a terminal for home: running sessions and machines first, then everything else.
Type to filter, move with arrow keys, select with Enter, list a row's actions with Tab, share
a port with Ctrl+S, send files with Ctrl+T, see every key with `?`, and return with Escape.
Every command in this reference also runs directly from the shell. Nested actions retain explicit
`--config` and `--server` settings. Input validation appears beside the field.
Long results can be scrolled with Page Up and Page Down.

`pb session list` shows whether the program in a terminal is working, needs you, is done or failed, when
the program reports it. On Windows, programs that first ask the terminal whether it can show a status get
no answer and report none.

`pb tunnel` without a target opens the Share a port screen: the ports in use here and your
links, new links private unless you change it. `pb tunnel 3000` starts a
foreground temporary tunnel console in a terminal. Its default keys are `o` to open the
URL, `b` for background handoff, `t` to keep the tunnel for good, and `s` or Ctrl+C
to stop. The URL and its custom domains stay the same in each case. See the
[command reference](cli/pb_tunnel.md) and [tunnel guide](tunnels.md).

[Customization](cli/pb_config_customize.md) supports local command shortcuts,
command defaults, themes, keybindings, menu ordering and visibility, favorites,
columns and optional tunnel panels. Changes are staged until saved. See the
[configuration example](../README.md#make-the-cli-yours) for the JSON schema and
literal argument templates. Account synchronization is deferred.

## Local browser URLs

Your machines and their ports open at `https://<machine>.<domain>` and
`https://<port>.<machine>.<domain>` on your own computers and app machines, and nowhere else. The domain
is `ppr.boats` unless your Paperboat server sets another.

A workspace can add a domain of its own for this: `pb domain add home.example.com --for private`
prints the two DNS records to create once (a CNAME that proves you control the domain, and
`*.home.example.com` to `127.100.0.1`, which is every computer's own Paperboat). When the domain
is verified, every computer and app machine of the workspace uses it by itself and shows it first; the
names under the server's domain keep working. Nothing has to be set up on a computer, and HTTPS
needs no second approval. The domain itself (`home.example.com`) and every other name under it with
a DNS record of its own stay yours. It works for the workspace chosen with `pb switch`.

`pb config local-access show` prints the domains and whether the workspace's own one works on this
computer. A computer checks the domain itself before it uses it, over HTTPS at `1.1.1.1` and
`8.8.8.8`; a network that blocks both keeps the names under the server's domain only. A router or
Pi-hole with DNS rebinding protection must allow the domain (`pb doctor` says so).

Readable names for ports are Services: `pb service publish <machine> <port> --name <name>`
(add `--scope all-machines`, or `--scope top-level` for `<name>.<domain>`). They are stored
on the server and work on every computer of everyone allowed the port; a new service is
reachable only by its publisher until a policy rule allows others.

With `--on` the port is an app's on another device: `pb service publish <machine> <port> --name <name>
--on <host>`, a host you published on that machine or an address in a subnet you published. Only that
port opens, in a browser, at `<name>.<host>.<domain>` or with `--scope top-level` at `<name>.<domain>`,
and it ends when the host or subnet is unpublished.

The same command publishes a host on a machine's local network (`pb service publish <machine>
<ip|host>`; it finds the common ports of the host, and `pb service ports add|remove <service> <port>...` changes them) or a whole network (`<cidr>`). `pb discover <machine>` lists what the
machine sees and prints a ready publish command for each device; `pb wake <service>` sends a
Wake-on-LAN packet; `pb service ls`, `rename`, `target` (a published host's new IP or DNS name) and `unpublish` manage them; `pb exit offer <machine>`
offers a machine as an exit node for web browsing and apps that use the system proxy.

### Machine names and ports

For a machine named `linux-test` and a published port `5432` (the default domain
is shown; use your own domain if you set one):

| You type | What you reach |
|---|---|
| `https://5432.laptop.ppr.boats` | Port 5432 over HTTPS, WebSocket (WSS) and HTTP |
| `https://linux-test.ppr.boats:5432` | The same service; the port after the name selects it |
| `https://linux-test.ppr.boats` | A page that lists the machine's published ports |
| the machine's own `127.100.x.y` address, port 5432 | TCP or UDP of any kind (a database, SSH, a game server) |

The first three go through Paperboat's local web gateway at `127.100.0.1`. It
ends TLS on this computer with the local certificate Paperboat trusts for the
domain and forwards the request as plain HTTP to the port, so they are for
HTTP, HTTPS and WebSocket services only. Anything else, such as a database
connection string, must use the machine's own address on this computer: `pb
resolve linux-test` shows it (another OS user on this computer may get a different
one for the same machine), and `pb access machine linux-test --port 5432 --listen
127.0.0.1:5432` forwards the same port to a local one. Names never resolve to
that address, because Paperboat does not change this computer's DNS, resolver,
hosts file or VPN settings. The `host:port` form serves every published port
except 80 and 443, which belong to the gateway itself (reach those with
`https://80.<machine>.<domain>` and `https://443.<machine>.<domain>`).

### Who is connecting

An app on a machine learns who opens it over private access. Every HTTP request carries
`Paperboat-User-Id`, `Paperboat-User-Email` and `Paperboat-User-Name`; when an API token or a
recipe connects there is no person, and the request carries `Paperboat-Token-Name` instead. The
machine that runs the app sets them from the access it has verified and removes what the other side
sent under any `Paperboat-*` name. Values outside ASCII are encoded as RFC 2047 says. For an app
that is not HTTP, `pb whois <address:port>` on that machine answers for a connection that is open.

Let the app listen on `127.0.0.1` only: anyone who can reach its port directly can send these
headers too. An app that ends TLS itself does not get them and must not trust them, because
Paperboat cannot read its traffic. The same is true of an app that is also behind a TCP or TLS
pass-through tunnel. LAN hosts and sites behind an exit node never get them.

### Coolify and other reverse proxies

On a machine, an unmatched `<name>.<machine>.<domain>` goes to the machine's front
desk, by default port 80 over HTTP. Set another port or scheme with
`pb port front-desk <machine> <port> [http|https]`. Set an application's HTTP domain
in Coolify to `jellyfin.homelab.ppr.boats`, then open
`https://jellyfin.homelab.ppr.boats`. Paperboat handles local HTTPS and forwards the
original hostname privately to Coolify, which selects the application. Numeric URLs
such as `8080.homelab.ppr.boats` always select port 8080, and named ports take
precedence over the front desk. Only one nonnumeric app label is supported; nested
app names are rejected. Neither setting grants machine or port access. An explicitly
authorized loopback service can be any port. Automatic discovery covers every port
listening on loopback or all addresses from 1024 up, plus 80 and 443, whichever OS user
(or Docker, or a system service) started it. On a shared host, people you give access to
can reach other users' ports.

## Scripting and output

Use explicit commands and supply required operands in scripts. Pass `--json`
for structured output and `--no-customization` when local shortcuts or defaults
must not affect automation. Explicit flags override configured defaults. Use
`pb COMMAND --help --json` for machine-readable command discovery.

JSON output does not start a TUI. Finite commands return JSON results; streaming
operations can emit multiple records rather than a single JSON document. Inspect
the command's output contract before piping a stream into a parser. Raw terminal
and native transfer commands reject unsupported JSON output before execution;
`--json` does not encode terminal traffic or transferred file contents.

Ordinary structured errors identify the failure and may include retryability,
whether state changed, uncertain outcomes, and recovery instructions. Never assume
an unsuccessful command means nothing was created. Remote execution can return
the remote process exit status; treat nonzero exits as failures and inspect the
operation's result before retrying. Do not parse human prose as a stable API.

The delimiter `--` separates command flags from literal command payload. For example:

```sh
pb exec Studio --cwd /src -- git status
pb config customize explain -- mac -- uptime
pb --no-customization environments --json
```

Native SSH/transfer arguments follow the respective tool's semantics. Paperboat
shortcuts and the interactive command palette support quoting and escaping but do
not perform shell expansion or execute local shell statements.

## Authentication and recovery

See [install.md](install.md) for installing, updating, repairing and uninstalling `pb`,
and [threat-model.md](threat-model.md) for what Paperboat protects. API tokens (`pb api-token`) call the
HTTP API described in [server/docs/api.md](../../server/docs/api.md) and
[server/docs/openapi.json](../../server/docs/openapi.json).

Install and enroll using the dashboard command, or generate both Linux/macOS and
Windows install commands with `pb machine add [--name NAME]` on an authenticated machine.
There is no shell selector. An installer run without an enrollment token finishes by
running `pb login`, which adds the computer to your account.

Run `pb login` to sign in through WorkOS and explicitly
approve this CLI. The command prints a short-lived approval link and its code, and opens
the link when possible. On a headless or remote machine,
open that link on another device, sign in, choose the workspace (`--workspace`
preselects it) and approve; there is no localhost callback listener or token to paste.
A computer that is not on your account yet is added to the chosen workspace; one that
already is only signs in again. `--no-browser` does not try to launch a browser.
`--json` emits approval and completion states (and never opens a browser). `pb login --fresh`
removes this computer's local setup and its machine record, then adds it again.

If already signed in, choose to keep the current account, authenticate it again, or
sign in with another account. Non-interactive callers choose `--reauth` or
`--change-account` explicitly. The previous login remains usable until replacement
succeeds. `pb switch` selects Personal or a
team for new commands without moving existing resources or machine ownership.

Interrupted login resumes the same approval when you rerun `pb login`. Ctrl+C and
`pb logout` cancel the pending request; cancellation that cannot reach the server is
retained for retry. The dashboard's install command keeps its direct enrollment-token
flow, issuing the same account/session credentials as browser approval.

Use `pb auth status` to inspect the current account and `pb doctor` for
diagnostics. `--server` selects the control plane;
use only the intended server and account.

If local preferences are invalid, `pb --no-customization ...` bypasses them.
`pb config customize validate`, `import`, and `reset` provide repair paths.
Destructive commands ask in a terminal, and for something that cannot be undone ask you to
type its name. Scripts pass `--yes`; without a terminal and without `--yes` nothing changes
and the command exits with status 2.
Reset affects local CLI preferences, not account or connection settings.

Follow the command's recovery instructions after interrupted tunnel or
update operations. See [operational guidance](operations.md), [runbooks](runbooks.md),
[configuration sync](config-sync.md), and [team lifecycle](team-lifecycle.md) for
workflow details and boundaries. Generated documentation describes the command
interface; it is not evidence that a deployment or connected-machine scenario has
been verified.

## Maintain the reference

```sh
make cli-docs        # regenerate all Markdown and man pages
make cli-docs-check  # fail on missing, changed or obsolete pages
```

The generator traverses the production Cobra command tree without executing any
command, loading user preferences or contacting services. Public completion commands
are included; hidden/internal commands are excluded. Update command descriptions,
examples and flag help in `cmd/pb`, then regenerate. The generation date is fixed
for reproducible output. No separate hand-maintained command inventory is used.

## Updates

`pb update check` checks signed release metadata without changing the installation.
`pb update` asks the Paperboat service to install the newest signed release now: it
downloads it, verifies its signature, length and SHA-256 before touching the installed
`pb`, swaps it in and restarts, and puts the previous version back if the new one does
not become healthy.

`pb update --from PATH` installs a file on this computer (an administrator runs it): an
official `.pb-update` bundle, which `pb update bundle` saves with its signed proof for
offline installation and which is verified against that proof, or a pb executable
(Linux and macOS trust it by root ownership, Windows also checks its signature). It must
be newer than the installed build unless `--force` is given; a URL is not accepted,
download the file first.

Official installations have scheduled updates enabled by default. Custom builds have no
official release source, so they cannot check, download or schedule official updates. Scheduled
updates check for a release and download and verify it ahead of the maintenance window, then install it
at 04:00 in the machine's local time zone. Configure or inspect this machine-level
schedule with `pb update settings`:

```sh
pb update settings                 # show the current schedule
pb update settings --time 22:15    # choose a local maintenance time
pb update settings --auto=false    # disable scheduled downloads and installs
pb update settings --auto=true     # enable them again
```

With automatic updates off, availability checks continue while downloads and
installation wait for manual action; `pb update check` and `pb update` remain available.

A manual update refuses to run while it would end work it cannot keep: with open SSH
connections or port forwards it says "Paperboat is busy: N open SSH connections. Wait, close
them, or use --force." and leaves the installed version unchanged; with other active work or
another update running it says the same and tells you to retry. `--force` interrupts that work.
Any failure leaves the previous version working and says what to do: an unverifiable update is
rejected ("the installed version is unchanged"); a new version whose background service does
not start is rolled back ("the previous version was restored and nothing was changed"; run
`pb doctor`); too little free disk space to stage it reports "not enough free disk space to
stage the update ... Nothing was changed" (free space on the disk that holds the Paperboat
installation and run it again).

Terminals, SSH sessions, commands and open tunnel downloads into this computer
keep running during an update. New requests to its public tunnels fail for a
moment. Private access and the exit node through it stop until Paperboat is back,
which can take a while. Connections you opened from this computer are
interrupted: `pb` terminals and commands pause, while `pb ssh` and open private
connections end.
`pb update settings --auto=false` cancels automatic installation while it is still
pending. A terminal client retries an unexpected transport loss up to its configured retry
limit (six attempts by default), with delays backing off to at most 30 seconds. It
recovers available terminal output after reconnecting. Check `pb update status`
for completion, pending maintenance, or an actionable recovery error.

Administrators can set a minimum supported version and an enforcement date.
Official releases warn ahead of that date and require an update on the next
feature command once it takes effect. Local and custom builds are exempt.
Login, update, diagnostics, and cleanup remain available for recovery.
