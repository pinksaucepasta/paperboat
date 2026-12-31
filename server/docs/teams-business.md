# Teams for business: admin reference

Reference for team owners and admins, and for agents working on Paperboat (PLAN.md F19). It is
written from the code; tests keep the tables below equal to it. Sections are added as each part
ships.

## Roles

Every team member has exactly one role. Roles are **administrative permissions only**: using
machines, ENV, tunnels is decided by the workspace policy (`pb policy`, console
Access), never by a role. Every role takes a seat.

| Role | Who it is for |
|---|---|
| `owner` | The one person who owns the team. Transfer with `pb team transfer`. |
| `admin` | Runs the team: members, settings, machines, policy, security, audit log. |
| `billing` | Billing admin: plan, seats, top-ups and Manage billing (invoices, billing details). |
| `auditor` | Read-only: sees everything an admin sees and reads/exports the audit log. |
| `member` | Everyone else. |

### Permission matrix

<!-- roles-matrix:start -->
| Permission | owner | admin | billing | auditor | member |
|---|---|---|---|---|---|
| `team.read` | ✓ | ✓ | ✓ | ✓ | ✓ |
| `members.manage` | ✓ | ✓ |  |  |  |
| `settings.manage` | ✓ | ✓ |  |  |  |
| `security.manage` | ✓ | ✓ |  |  |  |
| `audit.read` | ✓ | ✓ |  | ✓ |  |
| `audit.stream` | ✓ | ✓ |  |  |  |
| `billing.manage` | ✓ |  | ✓ |  |  |
| `team.own` | ✓ |  |  |  |  |
<!-- roles-matrix:end -->

- `team.read`: see the team, its members and settings, and the machines the policy lets you reach. The policy itself and
  every machine's name need `settings.manage` or `audit.read`, or a machine of your own shared into the team.
- `members.manage`: invite and remove members, change roles. Admins manage only people
  without `members.manage` and never make someone an admin; only the owner makes or removes admins.
- `settings.manage`: team name, machine approval, private access, team machines, resource grants.
- `security.manage`: SSO, verified domains, Require SSO, SSO exemptions, directory sync.
- `audit.read`: search and export the whole audit log, see streaming status. Every other member searches and exports
  what they did themselves and what happened on machines they own, since each machine is theirs.
- `audit.stream`: configure audit log streaming.
- `billing.manage`: plan, seats, top-ups, Manage billing (Stripe portal).
- `team.own`: delete the team, transfer ownership.

The matrix is served by the API at `GET /v1/team-roles`. Change a role with
`pb team role <team> <account> <admin|billing|auditor|member>` or in the console Members list.
In the workspace policy, `role:billing` and `role:auditor` name the people holding those roles;
`role:member` is every active member, whatever their role.

## Company sign-in (OpenID Connect and SAML)

Members of a team can sign in at their company. With **OpenID Connect** (Okta, Microsoft Entra ID, Google Workspace or
any other provider) Paperboat's own server talks to the provider; it is part of the Team plan. **SAML** is a paid
add-on (see Billing) and is set up in the WorkOS Admin Portal. To members both look the same: one button,
"Sign in with <team>".

**Set up OpenID Connect** (owners and admins, console team **Security**, **Set up**):

1. **Choose the provider.**
2. **Verify your email domain** with the DNS TXT record the page shows. A domain belongs to one team. The record stays:
   it is checked again, and without it nobody signs in with that domain.
3. **Copy the values.** The page names what to create at the provider and the callback address, and takes the client ID,
   the client secret and the provider's address. The secret is stored encrypted and never shown again. Enter the
   **Sign-out address** as the provider's back-channel logout address, if it has one: when somebody's session ends there, the
   browser sessions the company opened end, and with Require SSO on the team asks for the company sign-in again, in the console
   and `pb`; nothing else of the person changes. Not every provider sends this (Okta, Microsoft Entra ID and Google do not, and
   the page shows no such address for them).
4. **Test sign-in.** Members use new settings only after an admin signed in with them once.

**Set up SAML:** with the add-on, the same page opens the Admin Portal to verify the domain and to connect the provider.

*Operator, once for each SAML organization:* WorkOS switches every other way to sign in off for the domain when the
first connection is made, and has no API for it. In the WorkOS dashboard open **Organizations**, the organization,
**Features**, **Domain policy**, **Edit policy**, and allow the mailed code (Magic Auth). Without it, people who already
have an account cannot sign in to it first and reach the page "You already have a Paperboat account" again and again.
It opens no team: Require SSO is checked by Paperboat's server.

**The team's link** (`<console>/login/team/<team>`) shows which Paperboat account is open and goes to the company. A new
person gets an account with their work address, only for the team's verified domains and an address the provider
confirms. The company opens only accounts it made itself: whoever already has an account signs in to that one first and
then to the company, which connects the two. An account the company made becomes the person's own when they first sign in
on Paperboat's usual page; until then invitations of other teams for that address stay closed and it can add no
machine, add or share no node (`403 confirm_email_first`), and afterwards the company no longer opens it. That first sign-in ends every earlier
login, API token, access key and agent of the account. With another provider everybody connects their account once more, and the owner and admins
get a mail whenever the provider is set up, changed or removed. Only members, invited people and, with **Join on first
sign-in**, people of the verified domains come in; everybody else is told that they have no access.

**Setup link.** For somebody at the company who has no Paperboat account, the owner or an admin makes a link on the Security
page and copies it or has it mailed. It opens one page with the same steps: provider, domain, settings, test sign-in and
directory sync. It works for 7 days, one link per team, and ends when somebody cancels it, makes a new one or finishes the
setup, and when its maker leaves the team or loses the right to manage its sign-in. It shows no members and no stored
secrets, sets up only what is missing: it changes no sign-in or directory the team already uses, no group roles, Require SSO or
private accounts. A directory token made with it works until it is removed. The team's
log says "Setup link made by" with the maker's name; the owner and the admins hear when it is first opened, of every change of
the sign-in or the directory, and when the setup is finished.

**Private accounts.** With **Allow private accounts** (off by default, OpenID Connect only) somebody with another
Paperboat account may connect their company account to it for this team, once. One company account opens one Paperboat
account per team. Turning it off lists who loses access first.

**Require SSO.** When turned on, members reach the team (console, pb, app, new connections) only after a company
sign-in within the team's **session length** (default 1 day, up to 30). It counts on every device of the
person. Without one, requests get `403 team_sso_required` with the team in `details.team_id`. Files a teammate sent wait
in their Team Inbox until then; leaving the team is always possible. While Require SSO is on, invitations go only to
addresses in verified domains. Before turning it on, Paperboat lists the members, API tokens and AI agents that lose
access until their person signs in or approves them; you confirm that list.

**API tokens and AI agents.** Making a token for the team, or connecting an agent, right after a company sign-in approves
it: it keeps working when the person's sign-in runs out. One from before waits for its person, who approves it once after
a company sign-in (Access, API tokens or AI agents); until then it gets `403 team_approval_required`. It stops at once
when the person leaves, is removed or banned, or the token or agent is deleted, expires or is disconnected. Owners and
admins see and delete every member's tokens and agents in the team. This holds only for the token's or agent's own
requests, and neither can make or approve another. Machines set up with a recipe follow the person's sign-in.

An AI agent signs in on the usual page, where a company with a SAML connection opens the accounts of its domains. So an agent
of an address in such a domain, also one from before, waits once until its person approves it in the console
(Access, AI agents); its calls get `403 agent_approval_required` with the page in `details.console_url`.

A member's open connections end at their next check once the sign-in runs out: browser terminals,
recordings, the team's tunnels and their inspector, and private access to the team's machines within
about 10 seconds; `pb` terminals, exec, SSH and file transfers when the machine next renews its list
of who may connect, at most 25 minutes later while it reaches Paperboat. The team's machines and tunnels
themselves keep running. People a public link lets in
by their email, whoever opens a shared recording by its link, and access keys of a tunnel are not asked for the
team's company sign-in.

**Break-glass.** The owner, and up to `business.sso_exempt_max` (5) members marked **SSO exempt**,
keep access without it, so a broken provider never locks the team out; the owner can always turn
Require SSO off. Each access without it is recorded (`sso.bypassed`, once a day per person).

**Join on first sign-in** (off by default): people with an email in a verified domain who sign in
at the company become members automatically (a seat is added).

## Directory sync (SCIM)

Part of the paid Team plan. This server has its own SCIM 2.0 server, `<API address>/scim/v2`, for Okta, Microsoft Entra and
others. An admin creates a token on the Security page (`pb team scim token <team>`) and enters it with the address at the
provider. The token is shown once and stored as a hash; a team can have two, so that a new one is entered before the old one
goes. A token reaches the people and groups of its own team only. Users and groups can be created, read, listed (`eq` filters,
100 per page, `attributes` and `excludedAttributes`), replaced, patched and deleted; ETags, sorting, bulk requests and
`POST /.search` are not supported. `/Schemas` names what is kept of a person (names, addresses, active); anything else a provider
sends, the enterprise extension too, is accepted and not stored. A group's members are people, each with its `$ref`; one the
provider has not sent yet joins the group when it does. Limits: 10,000 people,
1,000 groups, 100,000 memberships, 1 MB per request, 3,000 requests a minute per team.

- The provider says who is in the team; it never opens, confirms, renames or takes over an account. Active people with an email in
  one of the team's **verified domains** become members at once if they have signed in at the company before or were members
  whom the provider had taken out. Everybody else gets an invitation, and a seat is held for them: in a verified domain the
  next sign-in with that address accepts it, in another domain the person does. The sync renews it once a day, updates its
  role when their groups change, and makes a new one when their address changes.
- The owner and the admins get a mail when somebody sets up or removes the sync, makes or removes a token, or saves a Google
  key.
- **Group and role:** map groups to `admin`, `billing`, `auditor` or `member` (`pb team scim map <team> <group> <role>`).
  Someone in several mapped groups gets the highest role (admin, billing, auditor, member); everybody else is a member. Who was
  in the team before the provider listed them keeps their role until a mapped group gives them one. A role that no mapped group gives is changed by hand, like any member's. With
  "only people in mapped groups" on, the others do not join, not by signing in at the company either. Only the owner maps a group to admin, changes or removes such a
  mapping, like making an admin by hand. While there is one, a new token, a new Google key and another sign-in provider need
  the owner too, because they decide who is in the group.
- **Groups in the access policy:** a rule names a group of the provider as `group:<name>@<domain>`
  ([shared/policy/README.md](../../shared/policy/README.md)), also one that gives no role here. Of a Google Workspace only groups
  that are mapped or named in the policy are read; one that is named for the first time has its people within a minute.
- These members are **managed by the company**: their membership, and a role that a
  mapped group gives, change only there (`409 directory_managed`
  otherwise). A member who was invited by hand and is also at the provider counts as managed. They can always leave by
  themselves, and are not added again until the provider lists them anew.
- **Leaving:** a person the provider deactivates or deletes leaves the team in the same request, with everything that ends
  when somebody leaves; their private account stays. Active again, they come back with the role of their groups. Changes of
  groups count within seconds. The owner is never removed or changed by the provider. One whom it turned off leaves once
  somebody else owns the team. One whom it deleted is not known any more by then: remove them by hand after the
  transfer.
- A person the provider deactivated who signs in at the company is told that it turned their access off: no account, no seat.
  The same holds, without an end, for one it deleted, until it names them again or an admin invites them,
  also with a new account: the team keeps a keyed hash of the address, not the address.
  Turning somebody off ends every open invitation of that address to this team; one that is written afterwards counts.
- Seats are added automatically when people are added (a normal seat change). A declined card is asked again after an hour, or
  once the owner buys a seat; a team that waits for its seats keeps no other team's people out. Without a paid plan nobody is added, and leaving
  still works.
- Turning SCIM off keeps everyone; they become ordinary members.

Every provisioning step is in the audit log with the actor `directory`.

**Other providers.** Everything that speaks SCIM 2.0 works with the address and a token. A provider that asks for a password gets
the token as the password, with any user name. A group may name people before the provider sends them, by its own id or the user
name; they join the group when they arrive.

**Google Workspace** speaks no SCIM to others, so Paperboat reads it: an admin pastes the JSON key of a service account of their own
that has an admin role with Users Read and Groups Read, without delegation. The key is stored encrypted. People and groups of the
team's verified domains are read every 15 minutes, the members only of groups that are mapped or named in the access policy, through nested groups too. "Only people in
mapped groups" is on at first. A failed, half or empty read changes nothing. One that would remove more than half of the people, and
at least five, waits until an admin confirms it or a later read no longer says so.

**From your provider** on the Security page lists the last 30 days (2,000 entries of each kind): what the provider sent, how it was
answered, and sign-ins that failed. The owner and the admins get one notice, in the bell and by mail, when the company sign-in or
the sync has failed for ten minutes, and when at least five people and a fifth of the team left within an hour.

**Without SCIM: groups at sign-in.** A team with its own OpenID Connect provider can map the groups that the provider sends in
the `groups` claim of the ID token (or of the user information) instead. Google sends none. The test sign-in shows which groups
came.

- Somebody in a mapped group becomes a member with its role at their first company sign-in. At every sign-in the role follows
  the groups, and somebody in none of them leaves the team (reason "no longer in a group"); a missing claim counts as none.
  A changed mapping counts within seconds, by the groups of each person's last sign-in.
- Members an admin invited keep the role the admin gave. The owner is never changed.
- Where the provider leaves the list out because it is too long (Microsoft Entra, over 200 groups), the person's role and
  membership stay, every rule in the access policy that denies a sign-in group something is about them, and none that allows one
  something; the owner and the admins are told once to send only the groups assigned to the application. A provider that does not
  answer when asked for the groups changes nothing.
- Somebody who never signed in at the company, or not since a group is mapped or named in the access policy, counts as in none until
  they do; the access policy names them in a warning when it is saved.
- A person deactivated at the company cannot sign in there, but only SCIM ends a session that is open.

### WorkOS dashboard settings (Paperboat operators)

Done once in the WorkOS dashboard, never by code: SSO enabled for the
environment; AuthKit Single Sign-On enabled; Admin Portal domain verification allowed and its
return URL set to the console's `/team` page; the server's API key may use organizations, Admin
Portal, SSO and Events.

## Audit log

Every workspace has an audit log: console **Activity**, `pb team activity`, and the API
`GET /v1/activity?workspace=<personal|team>`. In a team, the owner, admins and auditors read it
(`audit.read`), every other member only what they did and what happened on their own machines; in a personal
workspace, its owner.

### Event

The same shape in the API, the export and the stream:

| Field | Meaning |
|---|---|
| `id` | Stable event ID. |
| `occurred_at` | When it happened (UTC, RFC 3339). |
| `workspace` | `personal:<account>` or `team:<team>`. |
| `action` | What happened, `<thing>.<what happened>`, e.g. `member.role_changed`, `machine.renamed`, `private_access.denied`. |
| `area` | Where the action is filed: `account`, `machines`, `sessions`, `network`, `files`, `environment`, `team`, `agents`, `billing`, `support`, or `other` for an action the catalog (`server/internal/audit/catalog.go`) does not name. |
| `phrase` | What happened as the middle of a sentence (`<actor> <phrase> <target>`), from the same catalog. |
| `actor.kind` | `user`, `api_token` (a user acting through an API token), `setup_link` (somebody with a team's setup link, which the user made), `recipe` (a machine paired from a recipe acting as its creator), `agent` (an AI agent acting for its user), `directory` (directory sync), `operator` (Paperboat staff), `system`. |
| `actor.id`, `actor.email`, `actor.display_name` | The account, its email when the event happened, and what the person is called now (left out when they gave no name; a person as the target has it too). Paperboat staff is only ever `Paperboat`. |
| `actor.token_id` | The API token used, or the AI agent's connection, when there was one. |
| `actor.recipe_id` | The recipe whose machine acted, when one did. |
| `target.kind`, `target.id`, `target.name` | What it happened to, with its name at that time. |
| `targets` | What else it was about: `type`, `id` and `name` each (the member whose role changed, the machine that was shared). |
| `changes` | Settings that changed: `field`, `before` and `after` each. |
| `machine` | The machine involved, if any, with its name at that time. |
| `result` | `success` or `denied`. |
| `reason` | For denials, a stable code (e.g. `team_sso_required`). When Paperboat staff acted, the reason the team was sent. |
| `ip`, `user_agent` | Where a signed-in request came from. |
| `request_id` | Matches the `Request-Id` response header and support references. |
| `details` | Documented keys only (role, permission, capabilities, format, …). Never contents, ENV values or secrets. |

### Machine access

Every start of terminal, exec, managed SSH and file access is `machine.access_started` (details:
`capability`, `capabilities`, `access_session_id`), and every refusal is `machine.access_denied`
with `result: denied` and a `reason`, at most once a minute per account, machine, capability and
reason. Both go to the log of the workspace that decided the access: a member's access to a
machine shared into a team is in the team's log, not in the machine owner's personal log. Reasons
use the names of `pb policy explain`, checked in this order:

| Reason | Why |
|---|---|
| `outside_token_scope` | The API token used is limited to other machines, capabilities or areas. |
| `outside_recipe_reach` | The machine was paired from a recipe whose `[[reach]]` does not cover the target or action. |
| `team_sso_required` | The team requires SSO and the member has no recent SSO sign-in. |
| `machine_not_in_workspace` | Not a member, the team is suspended or unpaid, or the machine is not in the workspace. |
| `policy` | The workspace policy does not allow this capability; `details.policy_version` is the version that decided (`pb policy explain --version`). |
| `not_found` | No such machine. |

Private access (ports) is `private_access.used` / `private_access.denied`.

### Event catalog

Every action is `<thing>.<what happened>`: `machine.added`, `member.role_changed`. These are all of them, by area, which
a test keeps equal to the server:

Lists leave out what happens by itself or once per connection (machine access, private access used, terminals started
and ended, SSH and network certificates, config locks, SDK calls, agent tool calls), and the second line of an action
that has one already (a CLI sign-in's approval and completion, setup steps of a machine). A refused one stays. They are
all recorded and exported; the area `automatic` ("Automatic and connections") lists them.

<!-- event-catalog:start -->
| Area | About | Actions |
|---|---|---|
| `account` | Sign-in, sign-out, tokens and connected accounts. | `api_token.approved`, `api_token.created`, `api_token.refused`, `api_token.revoked`, `api_token.signed_in`, `cli.approved`, `cli.signed_out`, `device_sign_in.approved`, `device_sign_in.completed`, `device_sign_in.denied`, `device_sign_in.requested`, `github.connected`, `github.disconnected`, `user.banned`, `user.encryption_keys_created`, `user.passkey_added`, `user.passkey_removed`, `user.passkey_renamed`, `user.password_changed`, `user.password_reset`, `user.provider_connected`, `user.provider_disconnected`, `user.recovery_code_used`, `user.recovery_codes_replaced`, `user.registered`, `user.second_factor_off`, `user.second_factor_on`, `user.session_ended`, `user.sign_in_failed`, `user.signed_in`, `user.signed_out`, `user.signed_out_by_provider`, `user.signed_out_elsewhere`, `user.signed_out_everywhere`, `user.unbanned` |
| `agents` | AI agents: connecting one, what it may change and every tool call. | `agent.approved`, `agent.confirmed`, `agent.connected`, `agent.disconnected`, `agent.permissions_changed`, `agent.refused`, `agent.removed`, `agent.sign_in_expired`, `agent.signed_out`, `agent.token_reused`, `agent.tool_called` |
| `machines` | Machines: adding, sharing, removing, SSH and network identities. | `machine.access_granted`, `machine.added`, `machine.deleted`, `machine.denied`, `machine.disconnected`, `machine.enrollment_cancelled`, `machine.enrollment_restarted`, `machine.enrollment_started`, `machine.installation_failed`, `machine.installation_prepared`, `machine.installation_resumed`, `machine.installation_retried`, `machine.moved_to_personal`, `machine.moved_to_team`, `machine.removed`, `machine.renamed`, `machine.replaced`, `machine.revoked`, `machine.set_up`, `machine.setup_resumed`, `machine.shared`, `machine.sleep_settings_changed`, `machine.team_accepted`, `machine.team_declined`, `machine.team_removed`, `machine.team_requested`, `machine.type_changed`, `machine.unshared`, `machine.update_answered`, `machine.update_requested`, `network_certificate.registered`, `network_certificate.renewed`, `network_certificate.revoked`, `network_identity.renewed`, `network_identity.requested`, `network_keys.registered`, `network_keys.rotated`, `ssh.host_keys_accepted`, `ssh.host_keys_seen`, `ssh.port_changed`, `ssh.registered_again`, `ssh.registered`, `ssh.user_key_rotated` |
| `sessions` | Access to machines and terminals, and session recordings. | `machine.access_denied`, `machine.access_ended`, `machine.access_started`, `recording.access_granted`, `recording.commands_listed`, `recording.deleted`, `recording.key_created`, `recording.key_reset`, `recording.key_rotated`, `recording.renamed`, `recording.replayed`, `recording.share_changed`, `recording.share_opened`, `recording.share_stopped`, `recording.shared`, `recording.started`, `recording.stopped`, `sdk.authorized`, `sdk.operation_ended`, `terminal.browser_access_changed`, `terminal.code_access_changed`, `terminal.deleted`, `terminal.ended`, `terminal.join_authorized`, `terminal.joined`, `terminal.renamed`, `terminal.share_ended`, `terminal.shared`, `terminal.started` |
| `network` | Tunnels, domains, private access and your own servers. | `access_key.created`, `access_key.deleted`, `domain.added`, `domain.removed`, `inspector.opened`, `machine.browser_access_changed`, `machine.browser_access_removed`, `machine.exit_node_offered`, `machine.exit_node_withdrawn`, `machine.front_desk_changed`, `machine.private_access_changed`, `private_access.denied`, `private_access.edge_refused`, `private_access.granted`, `private_access.used`, `server.changed`, `server.edges_changed`, `server.enrolled`, `server.enrollment_issued`, `server.line_created`, `server.pool_changed`, `server.region_added`, `server.region_removed`, `server.region_renamed`, `server.removed`, `server.replaced`, `server.share_code_created`, `server.shared_added`, `server.update_requested`, `service.address_changed`, `service.changed`, `service.device_woken`, `service.followed`, `service.host_added`, `service.published`, `service.unpublished`, `team.private_access_changed`, `team.tunnels_changed`, `tunnel.access_changed`, `tunnel.address_change_failed`, `tunnel.address_change_started`, `tunnel.address_changed`, `tunnel.created`, `tunnel.deleted`, `tunnel.domain_created`, `tunnel.domain_deleted`, `tunnel.expired`, `tunnel.operation_cancelled`, `tunnel.owner_lost`, `tunnel.paused`, `tunnel.resumed`, `tunnel.route_created`, `tunnel.route_deleted`, `tunnel.route_updated`, `tunnel.started`, `tunnel.stopped`, `tunnel.updated` |
| `files` | File transfers and Inbox folders. | `bucket.configured`, `bucket.removed`, `file.answered`, `file.canceled`, `file.completed`, `file.received`, `file.requested`, `inbox.acceptance_changed`, `inbox.folder_changed`, `inbox.folder_reset`, `inbox.session_folder_changed`, `inbox.session_folder_reset` |
| `environment` | ENV and config sync. Never a value. | `config.assigned`, `config.conflict_answered`, `config.conflict_resolved`, `config.lease_acquired`, `config.lease_busy`, `config.lease_lost`, `config.lease_released`, `config.lease_renewed`, `config.repository_connected`, `config.repository_created`, `config.repository_disconnected`, `config.sync_allowed`, `config.sync_stopped`, `config.team_repository_connected`, `config.team_repository_disconnected`, `config.unassigned`, `config.update_approved`, `config.warning_replaced`, `environment.access_granted`, `environment.changed`, `environment.key_rotated`, `environment.names_setting_changed`, `environment.reset`, `environment.set_up`, `vault.created`, `vault.deleted`, `vault.passkey_added`, `vault.passkey_removed`, `vault.passkey_renamed`, `vault.password_changed`, `vault.rekeyed`, `vault.values_changed` |
| `recipes` | Recipes: made, changed, revoked and signed in with. | `recipe.created`, `recipe.revoked`, `recipe.rotated`, `recipe.session_started`, `recipe.updated` |
| `team` | Members, invitations, policy, SSO, directory sync, exports and streaming. | `audit_log.exported`, `audit_stream.configured`, `audit_stream.failing`, `audit_stream.removed`, `directory.google_key_changed`, `directory.google_on`, `directory.group_role_changed`, `directory.invitation_role_changed`, `directory.member_added`, `directory.member_invited`, `directory.member_removed`, `directory.member_role_changed`, `directory.owner_kept`, `directory.removals_confirmed`, `directory.scim_off`, `directory.scim_on`, `directory.settings_changed`, `directory.token_created`, `directory.token_removed`, `flow_log.exported`, `invitation.cancelled`, `invitation.declined`, `invitation.resent`, `invitation.sent`, `member.joined`, `member.joined_by_registration`, `member.joined_by_sso`, `member.left`, `member.removed`, `member.role_changed`, `policy.restored`, `policy.rewritten`, `policy.updated`, `sso.account_connected`, `sso.bypassed`, `sso.domain_added`, `sso.domain_removed`, `sso.domain_verified`, `sso.exemption_changed`, `sso.provider_live`, `sso.provider_removed`, `sso.provider_saved`, `sso.settings_changed`, `sso.setup_link_cancelled`, `sso.setup_link_created`, `sso.setup_link_finished`, `sso.setup_link_opened`, `sso.setup_opened`, `sso.signed_in`, `sso.signed_out`, `team.access_granted`, `team.banned`, `team.created`, `team.deleted`, `team.ownership_transferred`, `team.renamed`, `team.unbanned`, `team_bucket.configured`, `team_bucket.removed` |
| `billing` | Plan, seats, payments and limits. | `allowance.ended`, `allowance.granted`, `bandwidth.limit_reached`, `payment.not_applied`, `payment.portal_replaced`, `payment.recovered`, `plan.addons_changed`, `plan.changed`, `plan.grant_ended`, `plan.granted`, `plan.seats_changed`, `plan.topup_added` |
| `support` | Support references and diagnostics. | `diagnostics.allowed`, `diagnostics.uploaded`, `support_reference.looked_up` |
<!-- event-catalog:end -->

What Paperboat's own staff does to a team or its machines, tunnels or plan is in the same log, with `Paperboat` as the
actor and, when the team was sent one, the reason. What it does to a person's account (a ban, signing them out) is
in no workspace's log; a ban is mailed to the person.

When an account is deleted, its events stay and its email goes from them. Its account ID stays, also where the account is
the target.

### Retention

Events are kept by the workspace's plan: Free 30 days, Pro 90 days, Team 365 days (server config
`business.audit_retention_*`). Nothing can change an event, and nothing but the retention job can
delete one; no event younger than 30 days can be deleted at all.

Events older than 8 to 15 days are kept compressed (`audit_chunks`: up to 1,000 events of one workspace in a row,
packed by the server's retention worker). Every list, filter, search, export and stream reads both. An expired event is
out of every list, export and search of the workspace at once and out of its chunk within a day.

Network flow logs (one row per connection a machine admitted or refused) are kept by plan too: Free
off, Pro 30 days, Team 90 days (server config `business.flow_retention_*`; `0` turns flow logs off
for that plan, and no plan keeps flows longer than its audit events). Each machine adds at most
`business.flow_rows_per_machine_hour` rows an hour (default 1000); rows past it are counted as not logged.

### Search and filter

Query parameters (all optional, each at most once): `actor` (account ID, email or API token ID),
`action` (up to 20, comma-separated; each exact, or the word before the dot: `team` matches every `team.…`), `target` (resource or machine ID, or the ID of one of its `targets`),
`result` (`success`/`denied`), `since` and `until` (RFC 3339), `q` (text in the action, target
name or actor email), `area` (one of the areas above; another value is refused), `machine_id`, `limit` (1–200) and
`cursor` (from `next_cursor`). Each page also says `retention_days`, how long the workspace keeps its events.

### Export (Team plan)

`GET /v1/activity/export?workspace=<team>&format=csv|jsonl` with the same filters downloads every
matching event, newest first, up to `business.audit_export_max_rows`. CSV columns: `id,
occurred_at, workspace, action, result, reason, actor_kind, actor_id, actor_email,
actor_token_id, actor_recipe_id, target_kind, target_id, target_name, machine_id, machine_name, ip, user_agent,
request_id, details, targets, changes` (the last three as JSON; cells starting with `= + - @` are prefixed with `'` so
spreadsheets never run them). JSON is one event per line (`application/x-ndjson`). Each export is itself recorded as
`audit_log.exported`.

### Streaming to a SIEM (Team plan)

Owners and admins (`audit.stream`) send the team audit log to their SIEM as it happens; at most
one destination of each kind (`GET/PUT/DELETE /v1/teams/<team>/audit-streams/{https|s3}`,
console Activity → Streaming). A new stream starts with events after it was set up. Events are
delivered at least once and in order (use `id` to drop duplicates), within a few seconds and at
most 30 seconds after they happen.

**HTTPS** (`url`, optional `header_name` / `header_value`): Paperboat POSTs batches of up to
`business.audit_stream_batch_bytes` (1 MiB) as NDJSON, one event per line,
`Content-Type: application/x-ndjson`. The optional header carries your SIEM's credential, for
example `Authorization: Splunk <HEC token>` (Splunk HEC raw endpoint), `DD-API-KEY: <key>`
(Datadog logs), `Authorization: Bearer <token>` (Axiom, Cribl, Panther, Elastic). Any 2xx answer
counts as delivered.

Every request carries `Pb-Signature: t=<unix seconds>,v1=<hex>` where `v1` is
HMAC-SHA256 with your signing secret (shown once when you create the stream) over
`<t>.<request body>`. To verify: recompute it, compare in constant time, and reject a `t` older
than 5 minutes.

**S3-compatible** (`url` = endpoint such as `https://s3.eu-central-1.amazonaws.com` or your
Cloudflare R2, Backblaze B2 or MinIO endpoint, `region`, `bucket`, optional `prefix`,
`access_key_id`, `secret_access_key`): each batch is one gzip NDJSON object at
`<prefix>/team-<team>/YYYY/MM/DD/<first>-<last>.ndjson.gz` (path-style URL, SigV4). The key only
needs permission to put objects into that prefix.

Paperboat uses a stored header value or secret access key only at the host it was saved for: changing `url`
to another host needs it again (`secret_required`).

Destinations must be on the public internet over https. On failure Paperboat retries with
exponential backoff up to `business.audit_stream_max_backoff` (1 hour); events wait until
delivered or until their retention ends. The stream status shows the last delivery, the last
error and how many events wait. After `business.audit_stream_alert_after` (1 hour) of failures
the owners and admins get one email, and `audit_stream.failing` is recorded. **Send test
event** (`POST .../test`) delivers one `audit_stream.test` event right away.

**Network flows** (`"include_flows": true` on the PUT): the same destination also gets the team's
network flow rows once they are final (ended, or refused), after the audit batch of each delivery.
Turning it on starts with flows finalized after that moment (no replay). Every NDJSON line names
its log: `"log":"audit"` for events, `"log":"flow"` for flows; a flow line is the `GET /v1/flows`
row plus `workspace_id`. Flows go in their own HTTPS requests (same signature) and their own S3
objects at `<prefix>/team-<team>/flows/YYYY/MM/DD/<first>-<last>.ndjson.gz`. Events and flows keep
separate cursors; a failure of either counts as a failed delivery (same backoff and alert). The
status shows `include_flows` and `flows_pending`.

## Billing

The owner and billing admins (`billing.manage`) of a team, and the owner of a personal workspace,
open **Manage billing** in the console Billing page. It is the Stripe Customer Portal: invoices
and receipts (view, download, pay), payment methods, and the billing email, company name, address
and tax ID printed on every later invoice. Stripe stores all of it; Paperboat keeps no copy.

- **SAML add-on:** the one paid add-on of the Team plan, at any team size, set in the console Billing page
  (`PUT /v1/billing/workspaces/teams/{team_id}/addon`, owner and billing admins, refund-policy consent required):
  $125 a month; a year costs 10 months. Company sign-in with OpenID Connect and directory sync are included in the
  plan. The add-on is a second item on the team's Stripe subscription (item metadata `paperboat_addon`). Adding it is
  charged now, prorated; removing gives no credit and it keeps working to the end of the paid period. The prices are
  `business.saml_addon_cents` and `addon_yearly_months`; the Stripe prices are products `addon-saml-{month,year}`
  (catalog type `team_addon`) and the operator product editor refuses a price that differs. Operators can grant it
  without a subscription (entitlement kind `saml`).
- **Tax:** Checkout asks companies for their tax ID, name and address. Stripe Tax computes VAT and
  sales tax only when the server setting `business.stripe_tax` (environment
  `PAPERBOAT_BILLING_STRIPE_TAX=true`) is on; it is turned on once the business has tax
  registrations.
- **Pay by invoice:** set per customer in the Stripe dashboard (Customer → subscription → payment
  method "Email invoice"), not in Paperboat. Stripe emails each invoice with a page to pay by card
  or bank transfer. An invoice not paid by its due date starts the same 7-day grace as a failed
  card payment, after which the team's paid features pause until it is paid.
