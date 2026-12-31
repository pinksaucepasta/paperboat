# Workspace policy reference

One policy per workspace (personal or team) says who may use what on which machines. It is a
JSON file (`.jsonc`); comments (`//`, `/* */`) and trailing commas are allowed (HuJSON). The JSON Schema is
[`schema.json`](schema.json), generated from the Go types (`go test ./shared/policy -run TestSchemaIsGenerated -update`; the
same test fails when it is stale), served at `GET /v1/schemas/policy` and printed by `pb policy schema`, both with an `$id`
that names the release, and published by every release as `policy.schema.json` (the Latest release's copy is at
`<repository>/releases/latest/download/policy.schema.json`). Give it to an agent that writes the file, or add `"$schema"`
to the file. Design: PLAN.md F18.

```jsonc
{
  // Team workspaces only; false (the default) means no rule gives private_access.
  "allow_private_access": true,
  // Team workspaces only: machines members add wait for an owner or admin. Unset means true.
  "approve_new_machines": true,
  // Who can open a new tunnel when its creator does not choose. Unset means public.
  "default_access": {"tunnels": "private"},
  // Who recordings may be shared with by link: anyone (the default), emails or off.
  "recording_sharing": "emails",
  // Team workspaces only: who may start recording a terminal by hand, anyone in it (the default) or admins.
  "recording_start": "admins",
  // Who terminals may be shared with: anyone (the default), emails or off.
  "terminal_sharing": "emails",
  // Team workspaces only: names for sets of members.
  "groups": {"group:oncall": ["user:cy@example.test"]},
  "tags": {
    "tag:prod": ["machine:db1", "machine:web2"],
    "tag:ci": ["machine:runner"],
  },
  "rules": [
    {"src": ["role:member"], "dst": ["tag:ci"], "allow": ["terminal", "exec", "files"]},
    {"src": ["group:oncall"], "dst": ["tag:prod"], "allow": ["*"]},
    {"src": ["*"], "dst": ["tag:prod"], "deny": ["managed_ssh"], "note": "no SSH on prod"},
    {"src": ["group:oncall"], "dst": ["tag:prod"], "allow": ["private_access"], "ports": [5432]},
    {"src": ["user:bo@example.test"], "dst": ["tunnel:p1"], "allow": ["inspect"]},
    {"src": ["group:oncall"], "dst": ["env:team"], "allow": ["env_read"]},
    {"src": ["group:oncall"], "dst": ["service:db1/nas"], "allow": ["private_access"]},
    {"src": ["group:oncall"], "dst": ["service:web1/lan/10.1.0.50"], "allow": ["private_access"], "ports": [22]},
    {"src": ["role:member"], "dst": ["tag:ci"], "deny": ["publish_service"]},
    {"src": ["*"], "dst": ["tag:prod"], "deny": ["public_tunnel"], "note": "nothing on prod is open to everyone"},
    {"src": ["group:oncall"], "dst": ["machine:runner"], "allow": ["exit_node"]},
    {"src": ["group:oncall"], "dst": ["tag:ci"], "allow": ["terminal_control"], "note": "types in terminals shared with the team"},
  ],
  "tests": [
    {"src": "user:cy@example.test", "dst": "machine:db1", "allow": ["exec", "private_access:5432"], "deny": ["managed_ssh"]},
    {"src": "user:bo@example.test", "dst": "machine:db1", "deny": ["terminal"]},
    {"src": "user:cy@example.test", "dst": "service:db1/nas", "allow": ["private_access:445"]},
  ],
}
```

## How a request is decided

1. **Guardrails** outside the policy: signed in, account active, team not suspended, member
   active, machine enrolled and in this workspace. Any of them failing denies.
2. **Owner:** the owner of a personal machine may do everything on it in the personal
   workspace unless a deny rule matches, and the owner of a tunnel (or of the
   personal machine it runs on) may always `inspect` and `replay` it. The policy is the one way
   to turn a service off on a machine: `{"src": ["*"], "dst": ["machine:db"], "deny": ["terminal", "exec"]}`
   in the machine's home policy (its owner's personal policy, or the owning team's) turns it off
   there for everyone, every team included, and the machine closes what runs of it. The owner
   can always edit the policy, so nobody locks themselves out. The publisher of a host or subnet
   service may reach it unless a deny rule on it matches (nobody else may until a rule allows them),
   and the owner of a personal machine may use it as an exit node in every workspace.
3. **Deny:** a deny rule that matches decides: denied.
4. **Allow:** an allow rule that matches decides: allowed.
5. Otherwise denied.

Rule order never matters. Explain (`pb policy explain`) names the rule that decided.

**API tokens** act as the member who created them. A token created with a scope
(`[{"dst": ["tag:ci"], "allow": ["exec"]}]`, the same names as a rule) may only do what the
scope lists, and never more than its creator may do at that moment.

**Recipes** (`shared/recipe/README.md`): a machine paired from a recipe acts as the member who
created it, and its `[[reach]]` (`[{"dst": ["tag:ci"], "allow": ["exec"]}]`, the same names as a
rule) narrows that: it may only do what the reach lists on other machines, and never more than
its creator may do at that moment. No reach: it reaches nothing.

## Fields

| Field | Meaning |
|---|---|
| `allow_private_access` | Team only. When false (the default), no rule gives `private_access`. |
| `hold_files` | Team only. Which machines may hold files while the machine they go to is offline and the team has no storage connected: `off` (none: a send to an offline machine is refused), `own` (machines of the sender), `team` (the default: also machines the team owns) or `any` (also a machine of another member). Files wait up to 7 days, sealed for the machine they go to, so no other machine can read them. It is checked when the send is made and while the files wait: what it no longer allows is deleted. Files for an app machine always wait on a machine until the app is open: `off` and `own` keep them off machines of the team, `team` and `any` allow every machine of the team the sender can use. |
| `approve_new_machines` | Team only. When true (the default), a machine that a member adds waits until an owner or admin accepts it. `false`: no machine waits. `{"except": ["group:platform", "user:ana@example.test"]}`: machines wait, but those that these people add join at once. |
| `default_access` | `tunnels`: `public`, `private` or `team`: who can open a new tunnel when the person creating it does not choose. Unset means `public`. An explicit choice wins, unless a rule forbids it. TCP serves no team, so a TCP port that would get `team` is `private`. Changing it changes nothing that exists already. |
| `recording_sharing` | Who a session recording may be shared with by link: `anyone` (the default), `emails` (people who sign in: chosen by verified address, or the team) or `off`. It is checked when a recording is shared and every time a share is opened, so a stricter value ends the shares it forbids. |
| `recording_start` | Team only. Who may start recording a terminal by hand: `anyone` in it (the default) or `admins` (the owner and admins). Terminals a `record` rule covers are recorded either way. |
| `terminal_sharing` | Who a terminal may be shared with: `anyone` (the default: also by link and code), `emails` (people who sign in: chosen by verified address, or the team) or `off`. It is checked when a terminal is shared, at every join and for everybody in it, so a stricter value ends the shares it forbids. The policies of the terminal's workspace, of the team its machine belongs to and of the team it is shared with all hold. |
| `groups` | Team only. `group:<name>` → list of `user:<email>`. A group of the company's provider is not listed here. |
| `tags` | `tag:<name>` → list of `machine:<alias>`. A machine may carry many tags. In a personal workspace an app (the phone app) is tagged like a machine, by its name, or by its ID when a machine or another app has that name. An app hosts nothing: a rule on the tag gives nothing on it, and no rule may name it. |
| `rules[]` | `src`, `dst`, exactly one of `allow` / `deny`, optional `ports`, optional `note`. |
| `config_sync[]` | `dst` (`machine:*`, tags or `added-by:`), `repository` (the name of a connected repository: a team's own, in a personal workspace yours; the saved file keeps its ID, so a rename changes nothing and a disconnected one is never replaced by another of the same name), optional `branch` (default `main`, in a personal workspace the branch the repository is connected with), optional `allow_other_repository` (default true; teams only: false refuses a machine owner's own choice), optional `start` (teams only, `automatic`: config sync starts by itself on machines the team owns, and on a member's own machine once that member accepts; it must be a GitHub repository; without it the owner starts it), optional `note`. Picks the config sync repository for those machines; the first matching rule wins (each target has one rule), team policies before the personal one. A machine's own choice (`pb config sync apply --repository`, its configuration file, a recipe's `config`) comes first unless `allow_other_repository` is false, and without `start` the owner still applies it (`pb config sync apply`), which connects the repository for the owner if needed. A GitHub repository the team connected is read through the team's connection: members need no GitHub, and it is read only. One the team connected by its address is read, and written, with each machine's own credentials. |
| `tests[]` | `src` (one `user:<email>`), `dst` (one machine, tunnel, `service:<machine>/<name>`, `service:<machine>/<network>/<IP or range>` or `env:team`), `allow` and/or `deny` lists of actions; `private_access:<port>` checks one port. A failing test stops the save. |

Names after `group:` and `tag:` use lowercase letters, digits, `.`, `_` and `-` (up to 63).

**Groups of the company:** a team whose people come from its own provider (SCIM, Google Workspace, or groups at sign-in) names a
group there as `group:<name>@<domain>`, with the name as the provider writes it and a verified domain of the team:
`"src": ["group:Eng Team@example.test"]`. It goes wherever a group goes; who is in it is changed only at the provider, and only
people in the team count. Such a change counts at once, also for open connections, and makes no new version of the file.

- The saved file keeps the provider's ID, so a renamed group keeps its rules (the file then shows its new name, in a new
  version) and another group that gets the old name gets none of them. Groups at sign-in have only their name.
- Groups at sign-in are those of the person's last company sign-in. They stay when that sign-in is disconnected or the team sets up
  another provider, until the person signs in there. If the provider leaves somebody's groups out (Entra ID does for people in
  very many groups; set it to send only the groups assigned to the application), no allow with a group at sign-in is
  about them any more, and every deny with one is. A provider that does not answer for a moment changes nothing.
- Whoever never signed in at the company, or not since a group is mapped or named here, is in none until they do; saving such a file, the console and
  `pb policy set` name them.
- When the provider has the group no more, or the sync is turned off, an allow gives nobody anything and a deny goes on for the
  people who were last in it. The owner and the admins are told, and saving the file names the group until it is taken out.
- They are told too when nobody is left in a group that a deny is about.

**Subjects (`src`):** `user:<email>`, `group:<name>` and `group:<name>@<domain>` (only in a team), `role:owner`, `role:admin` (owners and
admins), `role:billing` and `role:auditor` (exactly that role), `role:member` (every member),
`*` (every member). Roles are admin rights only; machine use comes from rules.

**Targets (`dst`):** `machine:<alias>` (or `machine:<owner email>/<alias>` when two machines
shared into a team have the same alias), `machine:*` (every machine of the workspace),
`tag:<name>`, `added-by:user:<email>` and `added-by:group:<name>` (the machines that member, or the
members of that group, added to the team), `tunnel:<name>`, `env:team` (team ENV), and published services:
`service:<machine>/<name>` (one service), `service:<machine>/*` (every service of that machine) and
`service:*` (every service of the workspace); the service name is after the last `/`. A `service:`
rule on a port service means that port of the machine. A `private_access` rule on a machine does
not reach the LAN hosts and ranges it publishes: only `service:` rules do. One rule's targets are
all machines (also by tag or who added them), all tunnels, all services, or `env:team`.

**Who added a machine:** the member who paired it or shared it, also after it moved to the team. The rule holds from the
moment a machine joins the team, with no access given by hand, and follows the group when the file changes. It goes on
covering what the team keeps of a person who leaves: `added-by:user:<email>` stays valid as long as a machine they added is in
the team, and a rule on `added-by:group:<name>` then names them beside the group they are no longer in. Only for teams, and not
in the scope of an API token or the reach of a recipe. For example:

| Wanted | Lines |
|---|---|
| every machine open to the whole team | `{"src": ["role:member"], "dst": ["machine:*"], "allow": ["terminal", "files"]}` |
| every machine open to one person or group | `{"src": ["user:ana@example.test", "group:ops"], "dst": ["machine:*"], "allow": ["*"]}` |
| what the platform group adds is open to the whole team | `{"src": ["role:member"], "dst": ["added-by:group:platform"], "allow": ["exec"]}` |
| what one person adds is open to one group | `{"src": ["group:ops"], "dst": ["added-by:user:ana@example.test"], "allow": ["terminal"]}` |
| machines of the platform group join without waiting | `"approve_new_machines": {"except": ["group:platform"]}` |

**Addresses of a Network:** publish a Device on its own to give access to it: its rule follows it when its IP changes. A
rule can also name one IP or a range inside a published Network: `service:<machine>/<network>/<ip>` and
`service:<machine>/<network>/<cidr>`, as in `service:web1/lan/10.1.0.50` and `service:web1/lan/10.1.0.0/28`, with `ports`
as for every service. It is about that address, whichever device has it now. An allow opens those addresses and nothing else
of the Network: its people see the Network with only the devices they reach. A deny closes them for everybody it names, also
through a Device published at that address, a name that resolves to it and another Network that holds it. The address must
lie in the Network's range and be written the usual short way (`10.1.0.50`, not `10.1.0.50/32`; `10.1.0.0/28`, not
`10.1.0.5/28`). A question about a whole Network or a range (`tests`, explain) is allowed when any address in it is.

**Actions:**

| Action | Targets | Meaning |
|---|---|---|
| `terminal` | machines | open terminals, including the browser terminal |
| `exec` | machines | `pb exec` |
| `managed_ssh` | machines | `pb ssh`, `scp`, `sftp`, `rsync` |
| `files` | machines | send files to the machine's Inbox |
| `tunnel_manage` | machines | start, change and stop tunnels on the machine; on a machine the team owns, whoever made a private one opens it only while they have this (or an admin gave them that tunnel). See **Tunnels made on a team's machine** below |
| `private_access` | machines, services | reach the machine's ports, or a published service, privately; `ports` narrows it (an allow on machines defaults to 80, 443 and 1024-65535; an allow on services and a deny default to every port) |
| `inspect` | machines, tunnels | read captured requests (on a machine: every tunnel it publishes) |
| `replay` | machines, tunnels | replay a captured request; `inspect` does not imply it |
| `record` | machines (team, Team plan) | the subject's Paperboat terminals and `pb exec` commands there are recorded (not ssh, scp, sftp or rsync); not part of `*` |
| `recording_view` | machines (team, Team plan) | replay recordings made there; not part of `*`, and owner and admins need a rule too |
| `publish_service` | machines | deny only: the machine's managers may publish services on it unless a deny in the machine's home policy (its owner's personal policy, or the owning team's) matches; not part of `*` |
| `public_tunnel` | machines | deny only: whoever has `tunnel_manage` may open a tunnel there to everyone (on a personal machine shared with a team only its owner) unless a deny in the workspace's policy, or in the personal policy of the machine's owner, matches; a deny also stops the public tunnels already running there; not part of `*`. See **Tunnels made on a team's machine** below |
| `exit_node` | machines | allow only: use the machine as an exit node (web browsing and apps that use the system proxy) once its managers offer it; the owner of a personal machine always may; not part of `*` |
| `terminal_watch` | machines | deny only: watch terminals other people share there. Whoever a terminal is shared with may watch it; a deny closes it to them, and to typing |
| `terminal_control` | machines | type in terminals other people share there. An allow (team only) gives it in every terminal shared with the whole team; a deny takes it whatever the opener chose, and they still watch. `"src": ["*"]` in a deny also covers people outside the team who come by address or by link and code. No rule: the opener decides. The opener always keeps their own terminal, and one that is not shared stays closed |
| `machine_manage` | machines (team) | look after a machine the team owns without being an admin: its name, icon, keep awake, updates, SSH port, front desk, renaming and unpublishing its own ports, waking hosts, its offer as an exit node, and its config sync status and conflicts. It gives no access to the machine, and none of what decides access: removing, replacing or installing it, policy, groups and tags, ENV, recordings, its Inbox, SSH accounts and host keys, publishing or moving a service (a rule on all services opens whatever is published). Nothing on a member's own machine; owner and admins keep it whatever a deny says; not part of `*` |
| `*` | machines | every machine action above except `record`, `recording_view`, `publish_service`, `public_tunnel`, `exit_node`, `terminal_watch`, `terminal_control` and `machine_manage`, in allow and in deny rules alike (`deny ["*"]` does not stop recording; deny `record` or `recording_view` by name) |
| `env_read`, `env_write` | `env:team` | receive or change the team ENV |

**Tunnels made on a team's machine:** `pb` in a terminal on a machine the team owns acts for the machine, not for the person
typing, so it may make a tunnel there, public ones too, while any member may: a deny of `public_tunnel` or `tunnel_manage` for
one person does not stop them there. Deny it to everybody on that machine or its tag instead
(`{"src": ["*"], "dst": ["tag:prod"], "deny": ["public_tunnel"]}`), or give that person no `terminal`, `exec` or `managed_ssh` there.

## Error codes

Every error has a JSON Pointer `path` into the file, a stable `code` and a `message`. Errors
are sorted by path, so the same file always gives the same list.

| Code | Meaning |
|---|---|
| `syntax` | not JSON / HuJSON |
| `too_large` | the file is larger than the limit |
| `wrong_type` | a value has the wrong type |
| `unknown_field` | a key the format does not have |
| `duplicate_key` | a key appears twice in one object |
| `required` | a required key is missing |
| `allow_or_deny` | a rule needs exactly one of `allow` and `deny` |
| `empty` | a list must have at least one entry |
| `limit` | more rules, tags, groups, tests or entries than the limit |
| `invalid_name` | a group or tag name is not `group:<name>` / `tag:<name>` |
| `invalid_subject` | not a valid `src` entry (or a group entry that is not `user:`) |
| `invalid_target` | not a valid `dst` entry |
| `invalid_address` | the IP or range after a Network's name is not one, is outside the Network's range or is not written the usual way, or the service is not a Network |
| `invalid_port` | a port outside 1-65535 or a bad range |
| `unknown_user` | the email is not a member of this workspace |
| `unknown_group` | the group is not defined in `groups`; or a `group:<name>@<domain>` that the company's provider does not have (any more), whose spelling fits two, or whose domain the team has not verified |
| `unknown_role` | not `role:owner`, `role:admin`, `role:billing`, `role:auditor` or `role:member` |
| `unknown_machine` | no machine with that alias in this workspace |
| `ambiguous_machine` | two machines of the team have that alias; use `machine:<owner email>/<alias>` |
| `unknown_tag` | the tag is not defined in `tags` |
| `unknown_tunnel` | no tunnel with that name in this workspace |
| `unknown_service` | the machine publishes no service with that name |
| `deny_only` | `publish_service` (managers may publish already), `public_tunnel` (`tunnel_manage` allows public tunnels already) or `terminal_watch` (whoever a terminal is shared with may watch it) in an allow rule or a scope |
| `allow_only` | `exit_node` in a deny rule |
| `unknown_env_scope` | the ENV target is `env:team` |
| `not_allowed_in_tag` | a tag lists something other than `machine:<alias>` |
| `team_only` | `allow_private_access`, `hold_files`, `approve_new_machines`, `recording_start`, `groups`, `group:<name>`, `env:team`, an `added-by:` target, `record`, `recording_view`, `machine_manage` or an allow of `terminal_control` in a personal workspace |
| `mixed_targets` | one rule mixes machines, tunnels, services and `env:team` |
| `unknown_access` | a `default_access` value is not `public`, `private` or `team`, `recording_sharing` or `terminal_sharing` is not `anyone`, `emails` or `off`, or `recording_start` is not `anyone` or `admins` |
| `unknown_action` | not an action |
| `action_not_for_target` | the action does not apply to the rule's targets, or `terminal_control` (`terminal` covers shared terminals) or `machine_manage` in a scope |
| `ports_need_private_access` | `ports` on a rule whose actions are not exactly `private_access` |
| `unknown_subject` | a test's `src` is not a member |
| `unknown_target` | a test's `dst` is not in this workspace, or a `config_sync` target is not `machine:*`, a defined tag or an `added-by:` target |
| `unknown_repository` | a `config_sync` repository is not the name of a connected one: connect it first, or write the whole name when two match |
| `invalid_branch` | a `config_sync` branch is not a Git branch name |
| `duplicate_target` | two `config_sync` rules name the same target; the message names both lines |
| `invalid_start` | a `config_sync` rule's `start` is not `automatic`, or its repository is not a GitHub repository the team connected |
| `test_failed` | a test's expectation does not hold; the message says what the policy decides and why |

## HTTP API

`{ws}` is `personal` or the team slug. Every endpoint needs a signed-in session (CLI device
session, console session or API token) whose account is an active member of `{ws}`. Errors use
the server's envelope `{"error": {"code", "message", "details"}}`; policy errors are in
`details.errors` as the list above. Clients ignore unknown response fields.

| Method and path | Who | Request | Response |
|---|---|---|---|
| `GET /v1/schemas/policy` | anyone | — | the JSON Schema |
| `GET /v1/workspaces/{ws}/policy[?version=N]` | readers | — | `Policy` |
| `POST /v1/workspaces/{ws}/policy/validate` | readers | `{"policy": "<file text>"}` | `Validation` |
| `PUT /v1/workspaces/{ws}/policy` | editors | `{"policy", "expected_version", "message"?, "confirm"?}` | `Policy` |
| `POST /v1/workspaces/{ws}/policy/explain` | members (own access, and who can use a machine they shared), owners, admins and auditors (anyone) | `{"policy"?, "src"?, "dst"?, "action"?, "port"?, "api_token"?, "recipe"?, "new_machine"?}` | `Explanation` |
| `GET /v1/workspaces/{ws}/policy/versions?limit=&cursor=` | readers | — | `{"items": [PolicyVersion], "total", "next_cursor"?}`: newest first, limit 1-200 (default 50); pass `next_cursor` back as `cursor` |
| `POST /v1/workspaces/{ws}/policy/restore` | editors | `{"version", "expected_version", "message"?, "confirm"?}` | `Policy` |

```text
Policy      {workspace, version, policy (file text, comments kept), digest ("sha256:<hex>"),
             updated_at, updated_by ("user:<email>"), updated_with_api_token? (name), updated_with_recipe? (name), message,
             can_edit ("all" | "own_machines" | "none"),
             names {users: [email], machines: [alias], tunnels: [name],
                    tags: [tag], groups: [group]}}
Validation  {valid, errors: [Error], tests: {passed, failed},
             access_changes: [Change] (against the saved version), confirm ("sha256:<hex>")}
Explanation {decision?: {allowed, reason, rules: ["/rules/N"], guardrail?,    // src+dst+action
                         key_delivered?,   // false: env:team allowed, team key not delivered yet
                         hold_files?},     // files on a team machine: who may hold them while it is offline
             who_can?: [Access],                                              // dst+action
             what_can?: [Access]}                                             // src only
Access      {subject, target, action, ports?, reason ("owner" | "rule"), rules?}
Change      {change ("gained" | "lost"), subject, target, action, ports?, rules?}
Version     {version, digest, created_at, author, api_token?, recipe?, message, gained, lost,
             kind ("saved" | "restored" | "rewritten" | "migrated")}
```

- **Saving** (PUT, restore): the file is validated first (422 `invalid_policy`, errors in
  `details.errors`). A stale `expected_version` is 409 `policy_version_conflict`. When the save
  changes anyone's access and `confirm` is missing or not the digest of that change list, it is
  412 `policy_changes_unconfirmed` with `details.access_changes` and `details.confirm`; send the
  same request again with that `confirm`. A save that changes no access needs no `confirm`.
- **Editors**: owners and admins (`can_edit: "all"`); others get 403 `policy_edit_forbidden`. Personal workspace: the
  owner. A member who shared a personal machine changes who may use it and its tags through the per-machine calls
  (`POST /v1/teams/{team}/machine-grants`, `PUT /v1/workspaces/{ws}/machines/{machine}/tags`; `can_edit: "own_machines"`),
  never through the file. They see those grants in the team, and explain answers who can do an action on that machine.
- **Readers**: owners, admins and auditors. As with Tailscale's
  Member role, any other member gets no saved rules, versions or draft testing (403 `policy_read_forbidden`), and no names
  of machines or services they cannot reach: `tags` lists only the machines they reach and the tags those carry; explain
  answers about themselves on the saved policy, without rule numbers; a name they cannot reach, in explain or in the scope
  of a token they create, is refused exactly like one that does not exist. The team's machine and grant pages, services,
  recipes (only their own) and usage (only their own traffic, except for the billing role) follow the same line.
- **Seeing a machine**: whoever a rule lets reach anything on it (an action, a port, a service of it, the exit node it
  offers, its recordings) sees it in the machine list. With only ports, services, the exit node or recordings they see its
  name, whether it is online, their own local address for it and `reach` (`{ports, exit_node, services}`: what they may
  use); system, folders, versions, tags and times are empty, and a filter on those does not find it. Without a rule it does
  not exist for them; the last rule removed takes it away again and ends open connections.
- **Explain** with an empty request answers what the caller can do, and with `new_machine` who could use a machine the caller adds now. Reasons: `owner`, `manager` (`publish_service` with no deny), `opener` (`terminal_watch` or `terminal_control` with no rule: who shares the terminal decides), `admin` (`machine_manage`: owner and admins have it), `not_team_owned` (`machine_manage` on a member's own machine), `rule`, `denied_by_rule`, `no_rule`, `port_not_allowed`,
  `private_access_off`, `outside_token_scope`, `outside_recipe_reach`; `guardrail` names a failed guardrail
  (`team_suspended`, `membership_inactive`, `machine_not_in_workspace`, `team_not_entitled`,
  `machine_service_off`). A member asking about someone else is 403 `policy_explain_forbidden`.
- **Machine tags** (`pb machine tag`, the console's "Edit tags"): the file's `tags` map stays the
  only store. `GET /v1/workspaces/{ws}/tags` → `{tags: [{name, machines: [machine_id]}], can_edit,
  policy_version}`. `PUT /v1/workspaces/{ws}/machines/{machine}/tags` `{tags: ["tag:<name>"],
  expected_version, confirm?}` makes that machine carry exactly those tags (unknown tags are
  created) as a new version → `{tags, policy_version}`; same 409/412/422/403 as PUT policy, 404
  `not_found` for a machine outside the workspace, request errors at `/tags/<i>`. A tag left with
  no machines is removed unless a rule or test names it. A member may tag only machines they
  shared. `GET /v1/machines` items (and one machine) carry `tags` from the selected workspace's
  policy (`[]` when none).
- **Inspect and replay of tunnels** (F17): decided by the policy on `tunnel:<name>` and on the team machine the resource runs on (machine, `machine:*`, tag); the
  resource's owner and the owner of the personal machine it runs on always may; `inspect` does
  not imply `replay`. `pb team grant <team> <account> tunnel <id> inspect|replay` adds or
  removes that action in the member's own rule; the team view lists those rules as grants. Stored
  files name tunnels by ID (`tunnel:#<id>`), so a rename never
  changes a rule. A policy save advances the grant generation of inspector credentials, which
  fences them (the console channel ends on its next check). `use`/`manage` stay grants.
- **Team ENV**: `env_read`/`env_write` on `env:team` decide who may use the team ENV (write
  covers reading); the team owner always may (owner guardrail). A team starts with
  `{"src": ["role:admin"], "dst": ["env:team"], "allow": ["env_read", "env_write"]}`.
  `pb team grant <team> <account> env <team> read|write` sets that member's own rule (one src,
  `dst` `env:team`; `--active=false` removes it), and the team view lists those rules as `env`
  grants. A save after which a member who holds the team key may no longer read the ENV takes
  the key, as `pb env team revoke` does (rotation required). A member allowed without a key yet
  is `allowed` with `key_delivered: false`: a key holder delivers it with `pb env grants sync`.

## API tokens

An API token acts as the member who created it, in one workspace, until it expires or is
revoked. An optional scope (a list of `{"dst", "allow", "ports"?}` entries using the names
above, validated like rules) narrows it; a scope never widens it.

| Method and path | Who | Request | Response |
|---|---|---|---|
| `POST /v1/workspaces/{ws}/api-tokens` | members | `{"name", "expires_in_days", "scope"?}` | `{"api_token": APIToken, "secret": "pbat_…"}` (secret shown once) |
| `GET /v1/workspaces/{ws}/api-tokens?limit=&cursor=&state=` | members (own), owners/admins (all) | — | `{"items": [APIToken], "total", "active_total", "ended_total", "next_cursor"?}`: `state=active\|ended` lists only live or only revoked/expired tokens (`total` follows it, the other two counts do not); newest first, limit 1-200 (default 50); pass `next_cursor` back as `cursor` for the next page |
| `DELETE /v1/workspaces/{ws}/api-tokens/{id}` | its creator, owners/admins | — | `{"api_token": APIToken}` (revoked) |

```text
APIToken {id, name, workspace, created_by ("user:<email>"), created_at, expires_at,
          last_used_at?, revoked_at?, scope? ([{dst, allow, ports?}])}
```

- `name`: same characters as tag names, unique per creator and workspace (409
  `api_token_name_taken`). `expires_in_days`: 1 to the configured maximum (default 90).
  A bad scope is 422 `invalid_api_token_scope` with `details.errors`.
- Use: `Authorization: Bearer pbat_…` on any API request; the request, or one of a pb session made
  from the token, acts as the creator in the token's workspace only (another workspace in the path,
  the selector or the body is 403 `workspace_unavailable`), and every
  authorization also checks the scope (`outside_token_scope`). Expired or revoked: 401
  `api_token_invalid`.
- A scoped token knows of no other workspace: `GET /v1/workspaces` lists its own only. So does a team's token without a scope.
- A team's token, and a pb session made from it, reaches only what its creator may reach in that team. What is the
  creator's own is 403 `workspace_unavailable` or left out: personal machines (also in the peer configuration of its
  pb session) and phones, personal ENV, sign-ins, GitHub accounts and personal config repositories (a repository a machine
  of the team syncs with stays readable), invitations, connected AI agents. It still reads `GET /v1/environment-vault`:
  the sealed vault holds the key of the team's ENV, and only the ENV password opens it.
- A new computer set up with a team's token (`POST /v1/machines/setup`, or an install command made with it) belongs to the team, like one moved there in the
  console: only the token of an owner or admin adds one (403 `forbidden`).
- A machine that its person only shares with the team stays theirs: a team's token does not set it up again or sign in as
  it. A machine that leaves the team is out of reach of the token's sessions, also of the one that set it up.
- A `service:` entry of a scope opens exactly that service: a host's or subnet's addresses, or, for a published
  port, that port of its machine and nothing else there.
- Scoped tokens: a request made with a scoped token (directly, or through a pb session made from
  it) sees only what its scope covers. The lists of machines, terminals, tunnels, services,
  ports, recordings and API tokens (itself) leave the rest out; a scope cannot name an app machine, so it
  lists none. Anything outside the scope answers on every route like a thing that does not exist.
  A machine is seen when any entry covers something on it (itself, a tag, a service of it); a
  terminal with `terminal`, a recording with `recording_view`, a tunnel when named or
  with `tunnel_manage`, `inspect` or `replay` on its machine. On a machine it sees,
  an action the scope leaves out is refused with `outside_token_scope`, and so is every read that a
  scope cannot narrow: search, the policy, teams, recipes, activity, flows, usage, billing, domains,
  favorites, on-demand policies, config sync, a machine's approvals, private access settings and
  discovered addresses, and the counts over all machines. A machine it sees carries the actions the scope
  gives, never what its creator may do there, and no other account's id. The peer configuration of its pb
  session names only the machines the scope covers, the one it signed in on, and those of its open sessions. ENV needs an `env:`
  entry. Changes other than machine actions are refused, except revoking API tokens and the
  connection plumbing pb needs (including the session's own E2EE endpoint certificate). A pb session
  always sees the machine it signed in on. No request made
  with an API token, directly or through its session, can create an API token (403 `forbidden`).
- `POST /v1/auth/api-token-sessions` (bearer: the API token) `{"client_label", "device_type":
  "desktop|server|container", "os"}` returns a CLI token set for a session of the creator that
  carries the token; it ends when the token is revoked or expires. A session cannot start
  another (401 `api_token_required`).
- The pb session of a computer set up with an API token or a recipe, in a session or with an install command, carries that
  token or recipe too: it sees no more and ends with it. An install command ends with the token that made it, also when its
  maker may no longer add machines, before the computer has its installation. The computer itself stays in Paperboat.
