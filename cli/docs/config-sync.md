# Configuration sync

All targets are machines. Configuration sync has one authoritative HuJSON file (JSON with comments, `.jsonc`)
per machine and one optional shared file in the repository. Run `pb config sync path`
to find the machine file. Shared defaults belong in `.paperboat/config-sync.jsonc`.
An empty or comment-only file is valid. No additional include/ignore files
or server-side rule editor are required.

## Setup

Connect a GitHub or custom Git repository, then run on the machine being configured:

```text
pb config sync init
pb config sync path
pb config sync validate --repository <name> --json
pb config sync apply --repository <name> --json
```

`init` creates an empty machine file without overwriting an existing one. Edit that file
or commit shared defaults in the repository, then validate. `apply` previews the effective
configuration, then asks before applying it; pass `--yes` to skip the question, and
without a terminal the command needs `--yes`.
The interactive Config sync menu offers repository setup, file instructions, applying
configuration, review, status, worker repair, and disabling. Files are configured for
the machine running the CLI; a remote terminal configures that remote machine.

Credentials, `.env`, SSH material and Paperboat runtime state are always excluded.
Selected files and their Git history are ordinary plaintext at the repository owner.
Keep secrets in ENV rather than tracked files. Transport encryption does not encrypt
Git history at rest. Destinations require normal OS write permission; sync does not
elevate to write protected paths.

## Shared defaults, OS settings and machine overrides

The shared file can define common settings and explicit OS-specific rules. For example:

```jsonc
{
  "mode": "pull_only",
  "automatic_updates": false,
  "os": {
    "linux": {"paths": {"myapp/settings.json": {
      "local_path": "~/.config/myapp/settings.json", "kind": "file"}}},
    "darwin": {"paths": {"myapp/settings.json": {
      "local_path": "~/Library/Application Support/myapp/settings.json", "kind": "file"}}},
    "windows": {"paths": {"myapp/settings.json": {
      "local_path": "%APPDATA%/myapp/settings.json", "kind": "file"}}},
  },
}
```

These paths are chosen by the user; Paperboat never translates or infers destinations.
Precedence is **machine file → `machine.<name>` entry → matching OS entry → shared
defaults**. An empty machine file inherits applicable defaults. To change only one machine
setting, add that setting locally; all other defaults remain inherited. The machine file
cannot contain OS or machine sections. OS keys are `linux`, `darwin`, and `windows`.

A machine-specific difference that every machine of the repository should know about goes
in a `machine.<name>` entry of the shared file, where `<name>` is the machine's
Paperboat name (shown by `pb machine list`; lowercase letters, digits and hyphens). It
takes the same keys as an OS entry and applies only to that machine, on top of the OS
entry:

```jsonc
{
  "os": {"linux": {"paths": {"myapp/settings.json": {
    "local_path": "~/.config/myapp/settings.json", "kind": "file"}}}},
  "machine": {"build-server": {
    "mode": "pull_only",
    "paths": {"myapp/settings.json": {"local_path": "/srv/myapp/settings.json"}},
  }},
}
```

If a machine is renamed, its section no longer matches and the machine falls back to the
OS section and shared defaults; its configuration revision changes, so config sync pauses
until you run `pb config sync apply` again. `pb config sync validate` and `apply` warn
about a `machine.<name>` entry that matches none of your machines, usually a
misspelled name. A shared file with machine entries needs pb with this feature on every
machine that reads it; older releases reject the file until they are updated. While a
machine's name is not yet known to its daemon, sync stays paused instead of guessing.

Rules are keyed by repository-relative file or directory path. For the same path, an
explicit field overrides the inherited field; omitted fields stay inherited, and empty
include/exclude arrays clear inherited patterns. More specific higher-priority rules
own their file/subtree before selection patterns are evaluated, so excluding an override
never falls back to a broader rule. Ambiguous rules at the same priority are rejected.
Empty effective rules synchronize no files.

`pull` and `push` name a connected repository, as `pb config repository list` shows it: `me/dotfiles`, or
`dotfiles` when only one has that name (starting config sync in the console takes the whole name). A repository a team
connected by its address gets the team's name in your account too. When you have that name already it gets another one,
and `pb config sync apply` says which.

`on_conflict` says what happens when a file differs on the machine and in the repository, also at the very first sync.
`ask`, the default, changes neither side until you choose (`pb config conflict resolve`). `repository_wins` writes the
repository's version, for machines nobody sits at; the machine's never replaces the repository's by itself. The newest
version of each file it replaced stays on the machine, readable only by you; `pb config status` and the console say
where, and you copy it back yourself. A machine that only pushes always asks. It settles conflicts, not approval: with
`automatic_updates` false, the default, each later change in the repository still waits for `pb config approve`, so a
machine nobody sits at also needs `"automatic_updates": true`.

A machine override can select direction, repositories and only the files it needs:

```jsonc
{
  "mode": "push_only",
  "push": {"repository": "dotfiles"},
  "paths": {
    "myapp/settings.json": {"local_path": "~/.config/myapp/settings.json", "kind": "file"},
    "myapp/keybindings.json": {"local_path": "~/.config/myapp/keybindings.json", "kind": "file"},
  },
}
```

Directory rules preserve relative suffixes. `include` and `exclude` arrays use relative
`*`, `?`, `[]`, and recursive `**` glob patterns. Empty include selects all eligible
files under the directory; exclusions win. `~`, `$XDG_CONFIG_HOME`, `%APPDATA%`,
`%LOCALAPPDATA%`, and `%USERPROFILE%` expand only when explicitly written and available
in that machine's user context. Missing variables fail rather than choosing substitutes.
Unsafe paths, destination collisions, case-colliding names and symlink/reparse escapes
are rejected. Different file formats need explicitly selected repository variants;
path mapping does not convert content or execute scripts/templates.

Machine or shared configuration changes pause synchronization until `pb config sync apply`
approves the new effective configuration. Automatic updates authorize later file changes
within approved rules, never new destinations or direction changes. Removing a rule
relinquishes management without deleting its old local files. Repository deletions affect
only currently selected files with an established Paperboat baseline.

## Review and recovery

Pull and push repositories can differ. Access, assignment consent, writer leases and
revocation remain enforced. Missing credentials or an unavailable mount/repository pause
sync; they never become empty data or imply deletion. Paperboat never auto force-pushes.
With automatic updates off, `pb config status` and the console say when a machine waits for your approval and for which
files (`review_required`); `pb config approve <machine>` approves that exact repository head. A changed head
makes that approval stale. `pb config unassign <machine>` is the one way to stop sync on a
machine; repository content and applied files stay.

Paperboat embeds Git operations and three-way text merging: system Git and Git user
name/email are unnecessary. Commits use `Paperboat <config@paperboat.invalid>`.
Independent edits merge automatically; overlapping, ambiguous, or work-budget-exceeding
edits remain conflicts with original versions preserved. File-size limits still apply.
A private recovery journal restores interrupted writes before proceeding. Unrelated
managed files can continue while a conflicting file remains unchanged. Arbitrary local
files do not become visible atomically to other applications.

A team's owners and admins can connect repositories for the team on the console's Config sync page, any but a
GitHub one also with `pb config repository connect <address> --name <name> --workspace <team>`. A `config_sync` rule
in the team's access policy gives one to machines by its name. A GitHub repository is read through the team's
connection, so their owners need no GitHub, and nothing is written to it. One connected by its address is read by each
machine with its own credentials; Paperboat gets none.
A machine's own choice comes first unless the rule says `"allow_other_repository": false`; then
`pb config sync apply --repository` is refused with `repository_not_allowed`.

## Custom Git repositories

```text
pb config repository connect ssh://git@host/config.git --name configs --branch main --credentials-file /absolute/private-profile.json --json
pb config repository connect https://host/config.git --name configs --json
pb config repository connect /absolute/config.git --name local-configs --json
pb config repository list --json
pb config repository credentials set <repository> --file /absolute/private-profile.json --json
pb config repository credentials remove <repository> --json
```

`connect` reads the repository before registering it. Any Git repository works if it has
the branch with at least one commit; if it has `.paperboat/config-sync.jsonc`, that file must
be a valid config sync file. A refused connect names what to fix (missing branch, empty
repository, the file's error, missing credentials). `--name` is the name files use, and no two of
your repositories have the same one; left out, it is the last part of the address. SSH repositories need
`--credentials-file`, which is also saved as this machine's credentials.

### Choosing a repository per machine, recipe or tag

A machine uses the repository its owner chose: `pb config sync apply --repository <name>`,
`pull`/`push` in the machine file, or a recipe's `config.repository` and `config.on_conflict` (a recipe applies
the same way). Without such a choice, a `config_sync` rule in the workspace policy picks it by
tag; team admins edit it with `pb policy` (see `shared/policy/README.md`):

```jsonc
"config_sync": [
  {"dst": ["tag:prod"], "repository": "acme/prod-config", "branch": "main"},
  {"dst": ["machine:*"], "repository": "dotfiles"},
]
```

`branch` is the branch these machines use; left out it is `main`, in a personal policy the branch the repository is
connected with. Each target has one rule: a second one for the same tag is refused, and a machine with several tags
takes the first rule that matches.

A recipe's `config` is the machine's own choice: it wins over a `config_sync` rule, unless the team's rule says
`"allow_other_repository": false`.

`repository` is the name of one the team connected, in a personal policy one you connected. The policy keeps the
repository behind the name: a renamed one goes on, and once it is removed no other takes its place.

The owner's personal policy is checked first, then the policies of the teams the machine is shared
into, and the first matching rule wins. Only a team rule with `"allow_other_repository": false`
comes before the owner's own. The owner still runs `pb config sync apply`, which
connects the rule's repository for them if needed and asks for consent as usual;
`validate`/`apply` print which rule chose the repository. A rule-chosen assignment follows the rule
on the next apply; `--repository` makes it the owner's choice again.

### Config sync a team's policy starts

With `"start": "automatic"` in a team's rule nobody has to run anything:

```jsonc
"config_sync": [
  {"dst": ["tag:ci"], "repository": "acme/ci-config", "start": "automatic"},
]
```

- It must be a GitHub repository the team connected on Config sync. Its machines only take files; nothing is written back.
- A machine the team owns starts by itself, also later when it was offline, and goes on when the person who added it
  leaves the team. Changed paths are taken over by themselves. Only the policy stops it.
- A member's own machine asks its owner first. `pb config status` names the request, `pb config sync apply` on the machine
  accepts it and `pb config unassign <machine>` declines it or takes the acceptance back; the console asks too. Another repository or branch, or changed paths, are asked again. The owner's own choice and personal policy
  still come first, unless the rule says `"allow_other_repository": false`.
- A machine syncs from one place at a time. While something syncs, another team only asks, and the confirmation names what
  is replaced. Choosing another repository yourself takes an earlier yes to a team back.
- Every destination must be inside the home folder; one outside it stops the start and the status says which.
- Removing `sync` or the rule, or the machine leaving the team, stops the sync. Files already there stay.

A custom repository needs no GitHub connection. SSH requires a server providing Git
upload/receive service, although the Paperboat client needs no system Git. Local writes
require a bare repository; a missing mount or unavailable repository pauses sync rather
than treating it as deletion. Other machines reach an owner through SSH/HTTPS or an
explicitly mounted path: being on the same LAN does not itself expose a local repository.

When a machine reaches a repository at another address than the connected one, say so with `url`.
It never chooses another repository. For example:

```jsonc
{
  "mode": "pull_only",
  "pull": {"repository": "configs", "url": "/mnt/shared/config.git"},
}
```

That address must lead to the same actual repository and branch; Paperboat's assignment,
writer lease, consent, and revocation still apply. GitHub endpoints cannot be redirected
through bindings. Do not embed passwords, tokens or private keys in URLs or configuration
metadata. Machine profiles are private files stored outside repository/assignment data.
`--file -` reads a profile from stdin; regular input files must be owner-only.

Example HTTPS token profile:

```json
{"transport":"https","auth":"token","username":"your-provider-user","password":"your-token"}
```

Example SSH key profile (all referenced paths are native absolute machine paths):

```json
{"transport":"ssh","auth":"ssh","ssh_key_file":"/home/user/.ssh/config-sync","known_hosts_file":"/home/user/.ssh/known_hosts"}
```

SSH agent profiles use `ssh_agent:true` instead of `ssh_key_file`; the agent must be
available to the worker process. HTTPS profiles may set `ca_file` for a private CA.
TLS and SSH host keys are verified. HTTP requires an explicit profile with
`allow_insecure_http:true` because it transports plaintext without TLS. Redirects are
rejected, so credentials cannot follow a different endpoint. Authentication failures
leave files and the last known installation intact; repair the profile or endpoint
and retry. Git history is still plaintext at rest, irrespective of transport.
