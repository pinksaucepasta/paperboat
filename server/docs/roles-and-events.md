# Team roles and audit events

The server's tests keep the two tables below equal to the code: `internal/teams/roles_test.go` and
`internal/audit/catalog_test.go`.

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

The matrix is served by the API at `GET /v1/team-roles`.

## Audit events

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
