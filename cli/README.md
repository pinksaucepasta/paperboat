# paperboat

The Paperboat command-line client. `pb` authenticates the user, selects an environment,
attaches to helper-managed terminal sessions, and bridges local file pastes into remote
agent workflows.

The CLI uses Paperboat machine sessions and stores secrets in the operating-system
credential store. It does not own remote PTYs, tunnel infrastructure, or reusable
connector credentials.

Control-plane requests identify the CLI and protocol version so incompatible clients receive
an actionable upgrade error instead of malformed session data. See
[docs/operations.md](docs/operations.md) for security and outage handling.

## Usage

Install and enroll with a command from the dashboard or from `pb machine add` on
an authenticated machine. If Paperboat is already installed, `pb login` signs in (and
adds the computer to your account if it is not on it yet) through browser approval.

See [installing Paperboat](docs/install.md), the [CLI guide](docs/cli.md),
[how Paperboat protects your machines](docs/threat-model.md), the
[complete command reference](docs/cli/README.md),
and [man pages](docs/man/man1) for all public commands. The Linux and macOS installers
install bundled manuals automatically. For source installs, use
`make install` or `make install-man`; see the guide for custom manual paths.

```sh
pb new                       # fresh terminal on this machine in the current directory
pb <machine>             # fresh terminal on an enrolled machine
pb ls                        # list your machines
pb login                     # sign in / add this computer through browser approval
pb machine add               # print Linux/macOS and Windows install commands
pb auth status               # show the active account for the configured server
pb logout               # revoke and remove this installation's session
pb doctor                    # find out what is wrong and repair it
pb Studio -- git status      # execute an exact argv vector on a machine
pb exec Studio --cwd /src -- make test
pb config path|show          # inspect the local config
pb tunnel 3000              # publish a local port (pb 3000 does the same)
pb tunnel unix:///tmp/app.sock # publish a local Unix socket
pb tunnel 3000 --private    # only you can open it (--allow EMAIL adds people)
pb tunnel access TUNNEL --allow ana@example.com # add or remove people later
```

Flags may appear before or after the environment name.
Machines use the durable terminal-session workflow:
`new`, `--session`, and `pb session` select or create sessions on a machine.

## Interactive CLI

Run `pb` to open home: your running sessions and machines, newest first, with everything else below them. Type
to filter, Enter opens the selected row, Tab lists what else it can do, `?` shows every key and Esc goes back.
From anywhere on home, Ctrl+S shares a port and Ctrl+T sends files. Typing a port number offers to share it.
`--config` and `--server` carry through every screen.

| Job | Keys |
|---|---|
| Open a terminal on the machine you used last | `pb`, Enter |
| Return to a running session | `pb`, type its name, Enter |
| Share port 3000 | `pb 3000`, or on home type `3000`, Enter |
| Send a file | `pb send FILE`, or Ctrl+T |
| Make a web link to files | `pb share FILE...` |
| See why something is broken | `pb doctor`, or Diagnostics on home |

Screens need a terminal. Scripts use the commands with `--json`; without a terminal no command asks a question.

`pb tunnel` without a target opens the Share a port screen: it lists the ports something
listens on here and the links you already have. Enter makes a link and copies it; Tab sets who can open it,
how long it lives and a permanent name on one screen. With `pb tunnel PORT` in a terminal, `o` opens the URL, `c`
copies it, `b` hands the temporary tunnel to the daemon, `t` makes it permanent, and `s` or Ctrl+C stops it. Both keep the URL: a permanent
one becomes a tunnel with the same access and custom domains and no time limit, as `pb tunnel make-permanent TUNNEL` does. Redirected and JSON output do not start a screen.

## Make the CLI yours

Open **Settings** from the home screen, or run `pb config`. Settings
covers your account, workspace and CLI configuration, and its preference editors cover shortcuts, command defaults, themes and accent colors, keybindings,
list density, mouse on/off, home order/visibility, favorite shortcut actions, list detail columns,
and live tunnel panels. Changes remain in a draft until **Save changes**. Escape returns to the previous screen. Leaving a changed
draft offers to discard it. Saving checks for edits made by another process.

Preferences are local to this machine. Find the editable JSON file with
`pb config customize path`; it lives alongside the selected CLI config as
`config.preferences.json` (a different `--config` basename gets its own preferences).
Account synchronization is deferred. This file configures existing Paperboat commands
and built-in UI elements; it cannot add external command plugins or custom widgets.

For example:

```json
{
  "version": 1,
  "shortcuts": {
    "mac": {"command": ["ssh"], "args": ["mac", "{args}"]},
    "upload": {"command": ["scp"], "args": ["{args}", "{1}", "mac:{2}"]}
  },
  "defaults": {"tunnel": {"ttl": "30m"}},
  "tui": {
    "theme": "dark",
    "accent": "#7C9CFF",
    "density": "comfortable",
    "mouse": "on",
    "home_order": ["share", "machines", "sessions"],
    "home_hidden": ["team"],
    "favorites": ["mac", "upload"],
    "keys": {"up": "alt+k", "down": "alt+j"},
    "columns": {"machines": ["status", "platform"], "tunnels": ["access", "state"]},
    "tunnel_panels": ["access", "target", "expiry", "domains"]
  }
}
```

`pb mac` runs `pb ssh mac`. Change its command to `connect` for a Paperboat terminal
or use the editor's SFTP/SCP/rsync presets. `pb upload ./report.txt /tmp/report.txt`
uploads to that machine. Shortcut names only apply at the top level; explicit
`pb ssh mac` continues to resolve a machine normally. Built-in command names are reserved. Shell completion offers local shortcuts at the
first argument alongside machine names.

Managed SSH defaults to the target's registered OS account, including `DOMAIN\user` on Windows. Quote an explicit qualified target in your shell, for example `pb ssh 'DOMAIN\user@homelab'`.

On Windows, `pb ssh <machine> -- <ssh options> ...` run from a PowerShell pipeline or background job can hang after the command finishes (a Win32-OpenSSH issue: ssh.exe waits on an open input pipe). Run it from cmd with `<NUL`, or from an interactive console.

`{1}`, `{2}`, etc. substitute positional arguments as literal text, including inside
`machine:{2}`. `{args}` must occupy a whole argument and inserts the remaining arguments
in their original order. Missing or unused arguments fail before execution. There is
no shell evaluation, environment expansion, or recursive shortcut expansion. Arguments
after `--` remain opaque command payload. Use **explain** to check the exact invocation:

```sh
pb config customize explain -- upload ./report.txt /tmp/report.txt
pb config customize explain --json -- mac -- uptime
pb config customize validate --json
pb config customize import ./my-preferences.json --json
pb --no-customization config path --json
pb config customize reset
```

Typing `pb 3000` is short for `pb tunnel 3000`: a tunnel that ends by itself. `pb tunnel create NAME 3000` makes one
that stays. Explicit command flags override configured
defaults, which override built-in defaults. Authentication, secret inputs, confirmations,
JSON output, and config/server selection cannot be supplied as command defaults.
`--no-customization` bypasses the preference file entirely for predictable automation
or recovery. Human help/version and the customization commands remain available if
preferences are invalid. JSON results and raw remote terminal content are never themed.

Themes are `terminal`, `dark`, `light`, and `mono`; accents accept `#RRGGBB` or ANSI
color numbers 0–255. Arrow keys, Enter, Escape, and Ctrl+C remain available. Navigation
bindings accept supported modifier/function keys without consuming ordinary filter text;
temporary tunnel actions can use letters. The editor validates conflicting and reserved keys.
Hidden home sections remain available as explicit commands; **Settings** cannot be
hidden. An explicit empty column/panel array hides optional details;
temporary tunnel URL, status, errors, and controls remain visible. Preferences are bounded to
128 KiB, 64 shortcuts and 64 command-default entries. The adjacent `.lock` file is an
OS-managed concurrency lock; its presence does not mean an editor is still running.

## Machine-readable output

Use `--json` before or after a command. Management commands return structured data;
errors use the v1 CLI error envelope with a stable code, category, state-change and
uncertain-outcome fields. Existing canonical resource schemas stay intact. `pb --json`
lists current command capabilities, and command help is available in JSON as well.

JSON mode never opens a TUI or asks for confirmation. Supply explicit arguments and
confirmation flags; otherwise the command returns a structured error before the action.
Foreground temporary tunnel domain changes emit JSON Lines after the initial lease projection.
Login emits JSON Lines with the approval URL and final account result without
opening a browser. Execution and other documented streaming commands also use JSON Lines.
Vault commands accept `--password-file` (an absolute, owner-only file) or
`--password-stdin` in JSON mode. Passwords are bounded to 1024 bytes and preserved
exactly, including trailing newlines. Recovery uses a separate `--recovery-input-file`;
destructive operations need `--yes`.

Raw terminal/SSH streams, shell-completion scripts, the visual status-bar preview, and
long-running daemon entrypoints are not JSON data commands; requesting JSON returns a
structured unsupported-output error.

## Remote execution

`pb <machine> -- <argv...>` executes an exact argument vector without an implicit shell.
Use `pb exec` for execution controls such as `--cwd`, `--timeout`, repeated `--env
name=value`, `--pty`, and `--json`. Non-PTY execution keeps stdout and stderr separate;
PTY mode merges them and forwards terminal resize events. JSON mode emits the versioned
`paperboat.exec-event/v1` JSON Lines stream and returns the remote process exit status.

A machine without managed ENV runs commands normally. When ENV is assigned but could not
be applied to a launch, the command still runs and Paperboat says so once on stderr (in
JSON mode as an entry in the event's `warnings` list with the same `code`):
`environment_pending` ("delivery to this machine is pending") means the machine has not
received its values yet; unlock your variables in the console or with `pb env unlock` on any of your machines.
`environment_undeliverable` ("delivery to this machine failed") means delivery was
attempted and failed; `pb env host show` shows the machine's delivery state. Values are
applied only when a process launches, so `pb env host show` reports a delivery as applied
after the next command or terminal starts, not before.

## Share a local target

`pb tunnel <port|url|path>` exposes a local service through a
temporary Paperboat tunnel. The stable host runtime owns the authenticated carrier and
keeps the server lease, route, and origin readiness synchronized.

```sh
pb tunnel 3000
pb tunnel http://127.0.0.1:8080
pb tunnel unix:///tmp/app.sock --ttl 1h
pb tunnel 3000 --background --ttl 1h
pb tunnel 3000 --domain tunnel.example.com
pb tunnel 3000 --private
```

Tunnel list commands accept `--cursor` and `--limit`, with `--q`, `--state`, and `--owner`
filters for tunnel inventories. Human output prints an exact next-page
invocation when more results exist; JSON preserves `next_cursor`. The Share a port screen
lists your links; Ctrl+L there filters them on the server.

Use `pb send list --on MACHINE --offset OFFSET --limit 50` for native transfer
history. Optional `--q` and `--state` filters apply before pagination. History
contains authorized metadata only. Sent files in the home menu lets you select a
destination, browse all history pages, inspect receipts, or cancel pending batches.

Use `pb team invitations` to discover invitations received by your account and
`pb team invitations TEAM` to discover invitations you administer. Inspect an exact
invitation with `pb team invitation ID`; accept with `pb team accept ID`, or cancel
with `pb team cancel-invite TEAM ID`. The Teams home menu provides these actions.

Use `pb tunnel list` or `pb tunnel show <tunnel>` to inspect temporary tunnels;
`stop` and `delete` both withdraw one. Background ownership defaults to 30 minutes and is
capped at 24 hours; it keeps the same URL through a daemon or host-service restart and is
not restored after reboot. `--domain` attaches a verified
custom domain and may be repeated. Private temporary tunnel
hostnames are routed through the narrow local Paperboat proxy; browsers receive no
Paperboat credential, cookie, or redirect flow.

Interactive attaches forward `TERM`, `COLORTERM`, `TERM_PROGRAM`,
`TERM_PROGRAM_VERSION`, and locale variables when they are set locally.

## Interactive status bar

Compatible interactive terminals reserve one bottom row for local Paperboat context. The
remote PTY receives the remaining rows, and no status-bar bytes are sent remotely. By
default the bar inherits the terminal palette and temporarily releases its row when a
remote application enters the alternate screen, preventing editors and other full-screen
TUIs from losing or covering content.

```sh
pb config status-bar show
pb config status-bar preview
pb config status-bar set mode auto                 # auto, on, off
pb config status-bar set fullscreen hide           # hide, show
pb config status-bar set theme terminal             # terminal, dark, light, mono
pb config status-bar set privacy true
pb config status-bar set terminal-title true
pb config status-bar set left project,session
pb config status-bar set center activity
pb config status-bar set right credits,connection
pb config status-bar set accent '#00d7af'
pb config status-bar reset
```

Use `none` to empty a widget region. Supported widgets are `project`, `session`,
`connection`, `activity`, `config_sync`, `credits`, and `storage`; a widget can appear in
only one region. Color overrides accept ANSI names such as `bright_cyan`, `default`, or
`#RRGGBB`. `NO_COLOR` disables status-bar colors without disabling the bar.

Attach flags override saved behavior for one session:

```sh
pb demo --status-bar=off
pb demo --status-bar-fullscreen=show --status-bar-theme=mono
```

`--record` on `pb connect`, `pb new` and `pb session attach` records the terminal from its first output, or opens nothing.

A new terminal on a Windows machine opens PowerShell 7 when it is installed for the machine
(`C:\Program Files\PowerShell\7`), else Windows PowerShell, and `cmd.exe` only when neither exists, with your
profile and no logo. `pb exec`, recipes and `pb ssh` keep their own shells (`pb ssh`: OpenSSH's default, `cmd.exe`).

Terminal attachments use the native peer path chosen by the connection engine.
`pb ping` reports the observed direct or relay path.

The bar automatically drops storage, credits, config-sync, session, and project widgets
in that order as width becomes constrained. Connection and active failure state retain
priority. Terminals narrower than 20 columns receive the full viewport without a bar.

## File drag and drop

Interactive `pb` attaches enable bracketed paste on the local terminal, so a paste
or a dropped file can be told from typing. The remote program receives the paste
markers only while it has asked for bracketed paste (DECSET 2004), as in tmux;
otherwise (macOS bash 3.2, a Windows shell) it receives the plain text. The local console
also stays out of win32-input-mode, which a Windows target asks for: it would encode
the paste as key records. A Windows target gets the same key input as from Linux or
macOS, so key combinations only that mode can carry (such as Shift+Enter) arrive
without the extra modifier. A framed paste
containing only absolute local file paths is staged and rewritten to remote paths,
whichever the program asked for. Supported path forms include `file://` URIs, quoted
paths, and POSIX shell-escaped paths such as the escaped-space format emitted by
WezTerm. Every other input, including unframed drag-and-drop text, is forwarded
exactly as received; this prevents ordinary typed paths from triggering an upload.

Files are hashed once through the validated local descriptor, rewound, and streamed through
the resumable `/v1/file-transfers` API. Mixed and empty files are supported without MIME
restrictions. A paste is rewritten only after the whole batch publishes atomically; retries
reuse transfer IDs and confirmed offsets, and failures preserve the exact original paste.
Published remote files remain for seven days.

Use `pb send <path>... --to <machine>` to deliver files to another machine's configured
Paperboat Inbox. Session and user defaults are explicit, multi-attachment ambiguity never
selects the latest writer, and the sender exits successfully only after the destination
verifies size and SHA-256, fsyncs the file, avoids name collisions, and records a durable
receipt. Inbox files remain until the user removes them. Sending to the computer you are on
(`--to` this machine) copies the files into its own Inbox without a transfer; it still has a
transfer ID and shows in `pb send list`, `status` and `cancel`. A destination whose Inbox disk
cannot hold the files is refused up front ("<machine> has no room for this in its Inbox (needs
N, M free) ... Nothing was delivered"; JSON code `destination_storage_full`, nothing changed,
not retryable): free space there or move its Inbox with `pb inbox set`, then send again.

`--to` can be repeated and takes `tag:<name>` (every machine of the workspace with the tag),
`tag:<name>+<name>` (machines with all of them) and `all`, without this computer, app machines and
machines that take no files from you. Files are hashed once and every machine gets its own ordinary
send, eight at a time; a machine that fails does not stop the others. `--json` answers
`data.machines[]` with `machine_id`, `machine`, `status` (`sent`, `waiting`, `failed`) and that
machine's own `data` or `error`; `ok` is false and the exit code 1 when any failed. The answer for
one machine named once is unchanged.

`pb share <path>...` makes one web link to all these files and folders, at most 100. The files are copied into this computer's Inbox,
or with `--on <machine>` sent to that machine first, and that machine serves the link for 24 hours
(`--ttl` for less). `--public`, `--private`, `--team` and `--allow` say who can open it, as for `pb tunnel`.
`--json` answers `data.link` with `url`, `tunnel_id`, `access_mode`, `expires_at`, `machine_id` and `machine`. When
the link cannot be made, `ok` is false, `error` says why, the exit code is 1 and the files stay in the Inbox. The
link is a tunnel: `pb tunnel list` shows it and `pb tunnel delete` stops it.

Use `pb send destination set <machine>` for a default recipient, and `pb send list`,
`pb send status <transfer-id>`, or `pb send cancel <transfer-id>` with `--on <machine>`
to manage an outgoing delivery. `pb inbox` controls the receiving directory and
incoming team requests. `pb edge list` shows the regions allowed by the active
workspace's tunnel mode; `pb relay list` shows relays allowed by the Personal
relay pool, Paperboat's per region. Tunnel edge ownership is workspace-scoped and exclusive: managed-only
or self-hosted-only, with no mixed mode or managed fallback. A workspace is served
from a pair of regions (primary and backup), both Paperboat's or both your own; a
region is one or more servers, and a machine holds a connection to every ready
server of both regions. A workspace can select up to 256 self-hosted tunnel
installations. Relay pools remain Personal-scoped and support mixed, self-hosted-only, or managed-only modes.

Self-hosted browser and runtime publications require customer-owned domains. A
domain points at the workspace's one `own-<32 hex>.<tunnel base>` name on
Paperboat's edges and on your own alike, so switching between them needs no DNS
change. Stop active tunnels in a workspace before switching
between managed-only and self-hosted-only tunnel ownership.
`pb tunnel status <tunnel>` checks a particular tunnel.

## Machines

Run `pb setup` to register this machine, create its Paperboat Inbox, and install
the running executable as the Paperboat service. Enrollment contacts the account
server without downloading another runtime. Downloaded updates require TUF
verification; local/custom builds do not use the official update feed. Official installations
enable automatic updates at 04:00 local time by default; change the schedule with
`pb update settings --time 22:15` or disable it with `--auto=false`.
Use `pb update` for an official update, or `pb update --from <path>` to install a pb
executable or an official `.pb-update` bundle (`pb update bundle`, for offline machines)
from this computer through the same service. Existing terminal sessions and established
managed SSH connections retain their owners while new work uses the updated runtime.
Finite operations finish before replacement, and tunnels restart.
The initial migration from an older runtime requires its existing work to stop.

A machine can initiate
authorized operations and can receive the incoming services its access policy allows.
Terminal, managed SSH, native file receiving, and tunnel serving are on by
default; a deny rule in the policy turns one off (pb policy set).

`pb pair` performs the same unified-machine enrollment when invoked by a dashboard-issued
one-shot install command. It does not select a permanent host or client role.

When no diagnostics path is configured, metadata-only events are appended to
`telemetry.jsonl` beside the CLI config with mode `0600`. Set
`diagnostics.disable_event_log` to `true` to opt out. The log is bounded and
truncated at `diagnostics.max_event_log_bytes` rather than growing without limit.

## Build

Install Go and `ripgrep` before running development checks. The Makefile selects the
pinned Go toolchain and runs the pinned `sqlc` generator. Run these from the
`cli/` directory (the repository root `Makefile` has its own `build`, `test` and `gate` targets):

```sh
make build      # -> bin/pb
make check      # dependency and source policy, formatting, generated code, vet, tests, and build
make release-assets   # Linux and macOS release assets in dist/ (macOS arm64 host only); the release workflow builds the Windows assets on native Windows runners
make install    # install pb
make test       # Go test suite
```

Release packaging additionally needs the platform signing and publishing credentials.
It is not required for a local development build.

`YYYY.MM.DD.X` tags build and publish the five native assets after their platform checks and
GitHub API digest verification. Use `tools/release/release-version.sh next` (repository root) to generate the next tag;
tags have no `v` prefix.

Releases contain one complete `pb` asset per released platform and architecture:
Linux amd64/arm64 raw ELF executables, one ad-hoc-signed macOS arm64 executable, and Windows
amd64/arm64 PE executables. The Windows executables are not Authenticode-signed: trust comes from the
signed TUF metadata and the signed `SHA256SUMS`. Users install with `curl -fsSL https://get.pprbt.dev | sh`
(`irm https://get.pprbt.dev | iex` in PowerShell). The fixed installer in the repository finds the latest GitHub
release, verifies the signature of its `SHA256SUMS` with an embedded release key and then the product's SHA-256,
before it executes anything. First installation does not locally verify a TUF signature; the installed
updater continues to use full TUF verification for future updates and rollback.

## Stack

Go (Cobra, Go 1.27.5) - released as native static binaries for Linux, macOS and Windows.

## Layout

- `cmd/pb` — CLI entrypoint (commands, flags, wiring).
- `internal/config` — local policy and secure, versioned credential profiles.
- `internal/resolver` — paginated environment resolution and validated connect descriptors.
- `internal/tunnel` — terminal attach over authorized native peer streams, with bounded reconnect supervision.
- `internal/session` — transparent PTY wrapper (raw mode, resize, exit-code passthrough).
- `internal/paste` — bracketed-paste interceptor and atomic file-path batch rewriter.
- `internal/filetransfer` — resumable HTTP file transfer carried over authenticated native peer streams.
- `internal/inbox` — durable Paperboat Inbox download and receipt handling.

## License

MIT. See [LICENSE](../LICENSE).

## Team machines

Each OS user enrolls their own machine identity and keeps their own local PB credentials.
Teammates use their own accounts and machines to connect; do not copy private keys or add
another target-side enrollment for each teammate. Work on one enrollment runs as its OS
user. Separate terminals are the default, but OS files and processes remain accessible
under that same OS user's permissions. Machine grants are not OS isolation and do not
allow attaching to another person's terminal.

A personal owner can share and withdraw their machine. Sharing creates no use grants.
A team can require owner/admin approval for machines its members add
(`approve_new_machines` in the team's access policy, `true` by default): a shared or newly added machine
then waits in `pb team machine requests TEAM` until an owner or admin runs
`pb team machine approve` or `decline`. Owners and admins add machines directly either way.
Read the current team generation with `pb team get` before each mutation:

```sh
pb team get research
pb team machine share research MACHINE_ID
pb team machine grant research MACHINE_ID --member ACCOUNT_ID \
  --capability terminal,exec,files
pb team machine grant research MACHINE_ID --all-members \
  --capability managed_ssh
pb team machine unshare research MACHINE_ID
```

The seven exact capabilities are `terminal`, `exec`, `managed_ssh` (including SCP, SFTP and
rsync), `files`, `tunnel_manage`, and `private_access` (private access to
the machine's authorized ports, available only while the team allows private access). All-member grants apply to current
and future accepted members; selected-member grants apply to one accepted account.
Their capabilities combine. Saving a grant replaces that audience's capability list;
`--active=false` revokes it. Machine incoming toggles must also allow the requested operation.
Tunnel management covers existing private/team tunnels: routes, desired state and deletion. Create tunnels locally on the target machine; it serves them on its own connection, and a teammate’s grant cannot start one remotely. Public publication and domains require separate owner authority.

No machine grant implies ENV administration, public publication or resharing.

A personal owner who is also a team owner/admin can explicitly transfer the enrollment:

```sh
pb team machine transfer-to-team research MACHINE_ID
```

The team then controls the enrollment, other personal team shares are withdrawn, and the
enroller loses implicit personal control. Remaining authorized members can keep using it
when the enroller leaves. Team owner/admin roles govern management; machine use still
requires a grant. Transferring the team to a new owner preserves its machine ownership.
A team owner or admin can undo that, and give the machine back to the personal account that
enrolled it:

```sh
pb team machine transfer-to-personal research MACHINE_ID
```

The machine keeps its id, keys and history and is not re-enrolled; the team's grants, shares
and requests for it end, and the account sees it as a personal machine under its own plan
limits. The enroller must still be in the team (their credentials stay on the machine, so no
other account can take it), and tunnels the team owns on it must be ended first.
`pb team machine remove` asks you to type the machine's name and revokes the team-owned
enrollment. All three take `--yes` in scripts. Deleting the team also revokes its team-owned enrollments, without converting
them to personal property. Personal machines remain personal; withdrawing a share or
leaving the team removes that team's access. Use the dashboard's Teams page for the same
ownership and grant controls; Machines shows current ownership and your permissions.

## Shared terminals

The Terminal sessions home menu separates machine sessions from shared-session discovery. Both global and machine-specific session menus expose sharing and participants alongside lifecycle actions.

Terminal sessions are private by default. Machine access or team membership does not
allow joining someone else's session. The session owner can explicitly grant access:

```sh
pb session shared
pb session share SESSION_ID --team TEAM_ID --member ACCOUNT_ID --role viewer
pb session share SESSION_ID --team TEAM_ID --all --role interactive
pb session join SESSION_ID
pb session participants SESSION_ID
pb session remove SESSION_ID ACCOUNT_ID
pb session unshare SESSION_ID
```

`pb session join` takes the session's ID or the link its owner sent. It also opens a terminal shared with your
email. For a terminal that isn't shared with you it asks for the join code; in a script, send the code on
standard input. An email or a code opens that one terminal through the edge, encrypted to its machine, and gives
no other access to the machine.

The dashboard's **Terminals** page provides the same sharing and participant controls.
Only the session owner administers sharing; a team administrator does not automatically
control personal sessions. A selected member's role overrides the all-team default.
Removing a participant also excludes them from all-team access until explicitly regranted.

Viewers receive output but cannot type, resize or signal the shell. Ctrl-C detaches the
local viewer; for whoever types, Enter ~ . does, as in `pb connect`. Interactive participants use the shell's OS permissions: their input is
serialized in host receive order, but simultaneous typing may interleave. They can send
signals and commands that end the shell. Paperboat identities do not isolate processes
or files shared by the same OS user.

Joining includes the existing recent output, at most 64 KiB and further bounded by
attachment capacity, followed by live output. That output may contain secrets regardless
of ENV permissions. It is neither unlimited history nor an exact screen snapshot.
Reconnect checks current access and resumes within the retained output; a gap is reported
when the earlier output is no longer retained. Shared joins cannot create or restart the
owner's shell. Disconnecting a participant leaves the shell and other participants alone.
Ending sharing withdraws teammate access while preserving the owner's session.
Sharing is tied to the current shell process. Restarting the shell detaches shared
participants, and old grants cannot read or control its replacement. The owner must
explicitly share the new shell. Closed or exited sharing is retired when the control
plane observes the runtime; a new shared connection checks the runtime first.
New connection credentials always require a current grant. Active connections close when
the runtime receives revocation or their credential expires. Revocation refresh uses
a 15-second interval and a 10-second request timeout; shared credentials last
at most five minutes, bounding access if the control plane cannot be reached.

Configuration conflicts are listed by `pb config conflict list` and `pb config status`, and `pb config conflict show <machine> <path>` names one. Edit the file on the machine if needed, then keep one version with `pb config conflict resolve <machine> <path> --keep machine` or `--keep repository`. File contents never go to the server.

Set a variable for the active team (`--team`), for all your machines (the default) or for one of them (`--machine <machine>`). The closest value wins: one machine, then all your machines, then the team; `pb env list --machine <machine>` shows which value a machine uses. `pb env import .env` sets a whole file at once, or nothing if one of its variables is refused. Your machines get a change in new terminals and commands; running processes keep what they have. If a change is interrupted, `pb env resume` finishes it.

Vaults are separate sets for recipes: only machines set up by a recipe that names a vault get its variables. Create one with `pb env vault create <name>` and set its variables with `--vault <name>`.
