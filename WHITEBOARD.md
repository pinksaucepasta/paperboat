# Paperboat whiteboard

Everything here is after launch unless its group says otherwise (user decision 2026-09-13).

## Pre-launch tests (after soft launch, before public launch)

Source: `paperboat-private/research/test-lists-20261130.md` (PL rows). Existing scripts stay in the repo but are not run until these lists are picked up; the new `e2e/` harness holds golden-path tests only. Test names are the existing script or file names from the row, `[wip]` = partly written.

- **PL-01** Network drop 30 s mid exec/ssh/terminal resumes or clear error: `network_drop.py`, `net_blip.py`
- **PL-02** NAT rebinding works within 10 s of network return: `rebind.py`
- **PL-03** UDP blocked, relay-only exec/ssh/terminal pass with status: `relay_paths.py`, `relay_data_path.py`, `udp_blocked.py`
- **PL-04** New relay mid-session streams survive, no re-auth: `edge_restart_previews.py`, `control_outage.py` (no relay-deploy test)
- **PL-05** Control plane down 10 min, sessions keep working, no limit: `control_outage.py`, `control_outage_mac.py`, `control_outage_windows.py`
- **PL-06** Daemon restart: live terminal/exec survive or reconnect: `exec_ssh_after_restart.py`, `update_continuity.py`
- **PL-07** Host reboot, service self-recovers, machine online and bound: `update_survival.py` (plain reboot missing M/W)
- **PL-08** Sleep/wake/lid presence flips, sessions recover: `xpc_daily.py`, `terminal_lifecycle.py`
- **PL-09** Server deploy: no 5xx storm, machines back within 30 s: `staging_edge_outage.py`, `update_outage.py`
- **PL-10** Free plan limits refuse, naming the limit and upgrade path: `free_plan.py`, free_plan fixture
- **PL-11** Free TCP gating: refused; Pro succeeds, debit matches: `public_tcp_limit_test.go`, `test_public_tcp_plan_gate.py` [wip]
- **PL-12** Team 10,000th member refused, billing unaffected: `team_seat_limit.py` [wip]
- **PL-13** ENV bounds 128 / batch 256 KiB: oversized refused whole: `env_scopes.py`, `env_delivery.py`
- **PL-14** Config sync 5 MiB refused, 4.9 MiB syncs: `config_sync_lifecycle.py`
- **PL-15** 100 terminals, 50 viewers, slow viewer evicted, others unharmed: `terminal_scale.py`, `session_limit.py`
- **PL-16** 32 concurrent exec limit, 2000 short, no leak: `exec_scale.py`
- **PL-17** 429 Retry-After: signin/token/upload client backs off: `test_f21_signin_limit.py` [wip], server rate-limit tests
- **PL-18** Preview/tunnel TTL expiry: 404, extend works, rename refused: `preview_lifecycle.py`, `tunnel_extend`, `xplat_tunnel_extend_policy.py`
- **PL-19** SSO connect, enforce signin, exempt break-glass works: `sso_windows.py`, `sso-team`, `signin-cross-os`, `test_console_origin` [wip]
- **PL-20** SCIM directory provision/deprovision, mapping, status sync: `scim_idp.py`, `directory-provisioning`, `team_scim*` CLI
- **PL-21** Roles, guests, surfaces isolated, no cross-team machine: `team_roles.py` [wip], `team_lifecycle.py`, `console-team-admin`
- **PL-22** Audit log filters, pagination, export, S3 append-only: `console-team-admin`, `audit-stream-failure`, `team-business`
- **PL-23** Recordings start/stop, replay, decrypt, seek, rules removed: `recordings_lifecycle.py`, `console-recording-replay`, `recordings_key_rotation.py`
- **PL-24** Key rotation: old play reset, per-OS generation: `recordings_key_rotation.py`
- **PL-25** Team machine share/unshare/transfer ends sessions and previews: `team_machines.py`, `test_f21_transfer_to_personal.py` [wip], `transfer_to_personal`
- **PL-26** Workspace Personal/team switch: lists, limits, defaults follow: `workspace_lifecycle.py`, `test_ported_workspace_switch` [wip]
- **PL-27** Two accounts, one OS user, second config never rewrites: `multi_account_host_windows.py`, `multi_account_host.sh`
- **PL-28** Team bucket offline: send stores, delivers, resumes: `team_bucket_lifecycle.py`, `team_bucket_offline.py`
- **PL-29** Team page: members, invites, roles, seats, audit, danger: `console-team`, `team_commands.py`
- **PL-30** Declined card: stays Free, names decline, recovery works: `billing_checks.py`, `billing-declined-card`
- **PL-31** Renewal failure: past-due 7 d, then Free, banners, recovery: `billing-renewal-failure`
- **PL-32** Top-up: Free 409, quantity limits, 200 GB credited once: `billing-topup`
- **PL-33** Team seats add/remove, yearly switch keeps dates: `billing-team-lifecycle`, `billing-team-yearly`
- **PL-34** Usage categories recorded and charged, paths, edge bytes: `usage_categories.py`
- **PL-35** Cancel keeps plan to date, refund and invoice match: `billing-sandbox-purchase`
- **PL-36** Plus-alias signup refused, base later separate: `plus-alias-signup`, `test_plus_alias_signup.py` [wip]
- **PL-37** Proof replay refused; stale clock_skew not 401: `test_f21_proof_nonce.py`, `test_f21_stack_mint_withdraw.py`
- **PL-38** Idempotency-Key retry: same resource; secret different, refused: `test_f21_api_token_retry.py` [wip]
- **PL-39** Revocation live: ends SSH, terminals, carriers within bound: `ssh_live_revoke.sh`, `revoked_machine.py`, `revoke_client.sh`
- **PL-40** SSH CA rotation: fetch trust, old switch once: `ssh_trust_host.sh`, `ssh_setup_time.sh`
- **PL-41** IP allow lists: preview/tunnel /0 refused, IPv6: `ip_rules_rows.py`, `preview_ip_rules`, `tunnel-ip-rules`
- **PL-42** Policy tags, capabilities, test matches enforcement: `policy_cli.py`, `policy_cli.sh`, `machine_tags.py`, `test_policy_cli.py` [wip]
- **PL-43** Cross-tenant ids 404/403, audit, no leak: server API tests, `origin_proxy_matrix.sh`
- **PL-44** Second OS user cannot reach daemon files or inbox: `ssh_other_user.sh`, `ssh_mac_two_users.py`, `multi_account_host*`
- **PL-45** Bugreport diagnostics redact secrets, size-bounded: `bugreport-secrets`, `bugreport_lifecycle.py`
- **PL-46** pb env: full vaults, lock, team grants, hooks run: `env_scopes.py`, `env_vault_lifecycle.py`, `xplat_env*.py`
- **PL-47** pb config: repository, conflicts, customize, preferences, defaults: `config_customize.py`, `config_commands.py`, `config_team_default.py`
- **PL-48** access: policy tags, capabilities, grants, favorites: `access_checks.py`, `access_machine_command`, `machine_tags.py`
- **PL-49** tunnel advanced: domains, TLS pins, routes, policies, replay: `tunnel_domain.py`, `tunnel_origin_rows.py`, `tunnel_command_rows.py`, `xpc_tunnel.py`
- **PL-50** preview advanced: teams, allowlists, headers, inspect, replay: `preview_manage.py`, `preview_access.py`, `preview_host_header.py`
- **PL-51** domain, port, edge, relay ping, wait, resolve: `ip_rules_rows.py`, `service_names.py`, `region_drain.py`, `relay_latency_test`
- **PL-52** recording recipe: create, rotate, revoke, schema, lifetimes: `recipe_checks.py`, `recipe_devices.py`, `recordings_lifecycle.py`
- **PL-53** Team full lifecycle: SSO, SCIM, export, bucket: `team_commands.py`, `team_business.py`, `team_two_account.py`
- **PL-54** auth login, logout, switch, token isolation, expiry: `auth_lifecycle.py`, `signin_extras.py`, `test_ported_login_lifecycle` [wip]
- **PL-55** setup daemon service: reset, install options, recovery: `setup_recovery.py`, `reset_lifecycle.py`, `fresh_reset*`
- **PL-56** /team: owner/member views, invite, roles, seats: `console_pages.py`, `console-team`
- **PL-57** /activity: filters, pagination, export, empty, no polling: `console_pages.py:179`, `check-activity.js`, `console-team-admin`
- **PL-58** /recordings: decrypt, play, seek, speed, permissions, unknown: `console-recording-replay`
- **PL-59** /previews: inspect, live requests, replay, filters, stop: `console-previews`, `final_console_inspector.sh`
- **PL-60** /tunnels: status, routes, logs, IP rules, restart: `console-tunnels`
- **PL-61** /environment: create, edit, reveal, rotate, lock, audit: `console-env`
- **PL-62** /config sync: conflict resolved, history, waiting approval: `console-config-sync`
- **PL-63** api-tokens, account sessions, signout, delete machines: `console-account`, `console-account-delete`
- **PL-64** /github: connect, approve, cancel, disconnect, reconnect: `console-site` (F11-08 open)
- **PL-65** Cross-OS config and ENV, one conflict: `xplat_config.py`, `xplat_env.py`
- **PL-66** Cross-OS terminal keys: Ctrl-C, flood, function keys, paste: `xplat_keys.py`, `terminal_vt_input.py`, `ctrlc_interactive.py`
- **PL-67** Cross-OS names, send, folders, symlinks, resume offline: `xplat_names.py`, `xplat_send.py`, `send_folder`
- **PL-68** Browser terminals: Safari/WebKit, not only Chromium: `browser_links.py` (WebKit rows)
- **PL-69** Update failures: bad bundle, TUF floor, retry stays: `update_failures.py`, `tuf_metadata_tamper.py`, `update_floor.py`, `update_faults.py`
- **PL-70** Update in flight: exec/ssh/terminal, one outage window: `update_continuity.py`, `update_scheduled.py`, `update_window_hold.py`, `update_incoming_work` [wip]
- **PL-71** Reset, reinstall, unpaired stale state works: `reset_lifecycle.py`, `uninstall_fresh.py`, `destructive_suite.py`
- **PL-72** Version skew: old/new fail closed, named minimum: `machine_version_skew`, `update_floor.py`, `test_ported_version_skew` [wip]
- **PL-73** Help JSON matches docs, no stale flag: `command_sweep.py`
- **PL-74** Errors name the step and fix, no raw Go: `failure_classify` tests, `command_failure_message`, `support_hint`
- **PL-75** Marketing legal status matches product, abuse works: `site-check.mjs`, `report-abuse.mjs`
- **PL-76** Multi-instance: 3 proxies, one killed, no loss or duplication: none (no test yet)
- **PL-77** Server rollout: workers contract, migrations gated: none (no test yet)
- **PL-78** Region drain: DNS map, live move, no 5xx: `region_drain.py`, `forward_live.py`
- **PL-79** Staging edge outage: serves last-good, explicit revoke drops: `staging_edge_outage.py`, `staging_edge_idle.py`
- **PL-80** 10,000 machines: status, watch, connect, findable: `perf_dataplane.py`
- **PL-81** 1,000 previews and tunnels: totals, carriers bounded: `tunnel_scale.py`, `tunnel_throughput.py`
- **PL-82** Relay scale, 1,000 machines, grants chunked: `relay_data_path.py`
- **PL-83** Fleet 200 machines, 24 h, no leak, terminal and exec: `terminal_scale.py`, `perf_idle.py`
- **PL-84** Self-host installer matrix: relay, edge, both, upgrade: `selfhost_rows.sh`, `selfhost_commands.sh`, `selfhost-install:*`
- **PL-85** TUF signed tamper refused, reproducible, floor published: `tuf_metadata_tamper.py`, `update_crossbuild.py`, `build_release_asset.sh`

- **Console live machine presence (2026-11-30).** The machines list and machine page poll every 3 s while visible (MACHINE_PRESENCE_POLL_MS); make them live instead: a user-session long-poll `GET /v1/machines/events?generation=N` on the existing machineevents hub, waiting on the inventory topic (presence transitions move it since the offline goodbye), authorized to the caller's own and team machines (~150 lines + auth + tests, ~2.5 h), and a console hook that holds it and invalidates the machine list/page queries on return, keeping the poll as fallback (~50 lines, ~1 h). Total ~3-4 h.

## Not in launch golden (user 12-02)

Left out of the launch golden run on purpose; each still needs its own check later.

- Version skew: required before the 2nd release after launch.
- Admin panel.
- `pb config customize`.
- Scale.
- Multi-instance / rollout.
- Region drain.
- Staging edge outage.
- SSH CA rotation.
- New relay mid-session.
- The 10k member limit.
- Golden runner: container cells for eligible Linux rows (`e2e plan --containers` models it; runner side not built). Cuts the grouped golden from ~65 to ~55 min on 60 Linux hosts.
  - Option: run container-eligible Linux rows on Modal (modal.com) sandboxes. Seconds to start, no pool claim or 60-host limit; pb is userspace with no TUN. Not for systemd, reboot, install, update, Windows or macOS rows, nor for the canary, which must be always-on.

## Post-launch tests

Source: `paperboat-private/research/test-lists-20261130.md` (PO rows). Same rule as above: existing scripts stay in the repo and are not run until these lists are picked up; the new `e2e/` harness holds golden-path tests only.

- **PO-01** Admin: 28 pages, operator data, no secret to user, refused: `fixture_checks.py` admin-panel, `check-admin*.js`
- **PO-02** Admin users/teams: search, suspend, deletion cascade: `admin-panel`
- **PO-03** Admin fleet inventory: detail, revoke, totals match: `inventory_freshness.py`
- **PO-04** Admin money: billing ledger, dunning, refunds, revenue: none (no test yet)
- **PO-05** Admin abuse: IP blocks, notices, ribbon retracts: `report-abuse.mjs`, `console-announcements`
- **PO-07** Admin releases: security floor, keys, break-glass, staged: `release_run.py`, server admin
- **PO-08** Admin Sentry status, traffic, dashboards agree with counters: none (no test yet)
- **PO-17** DB migrations: lock brief, NOT VALID, separate retry: none (no test yet)
- **PO-18** Backup, DR, PITR, scratch server reconnect: `deploy.py`
- **PO-19** Cost usage reports match billing, abuse flagged: `workspace_usage.py`, `usage_categories.py`
- **PO-20** Error budget, Sentry crash triage, routing: none (no test yet)
- **PO-23** Load test mix at 10x peak, p99 budgets: `perf_dataplane.py`, loadtest request_mix
- **PO-24** Soak: idle 24 h, no leak, presence only change: `perf_idle.py`
- **PO-25** Operator runbooks: drain, break-glass, restore, abuse, staged: none (no test yet)
- **PO-26** Dashboards: SLO, funnel panels, reproducible events: none (no test yet)

## After release: product gaps (user 12-07)

Compared with Tailscale, NetBird and Pangolin. Tailscale and the NetBird client (everything outside management/, signal/, relay/, combined/) are BSD-3 and may be reused with credit; Pangolin and the NetBird server parts are AGPL and are reference only.

### Needs planning with the user first
- **Subnet routes + HA failover:** a pb machine shares its LAN; each LAN device maps to a 127.100.x.y loopback address plus a name (no clash with the local LAN, no TUN), and `pb proxy` (SOCKS/HTTP) covers apps that need the real address. Admin approves shared subnets, with access rules per subnet. Reuse the private-TCP loopback mapping. Part of the closest-to-TUN goal.
- **Remote-host names / split DNS:** names for LAN devices behind a machine (pb machines and services already have names).
- **Wake-on-LAN:** standard magic packet sent by an awake pb machine on the same LAN for a device without pb; uses the same "machine acts for its LAN" permission model as subnet routes. A v1 lane was started and cancelled 12-07, to be designed with subnet routes.

### Company networks
- **PAC proxy support:** in progress on branch t3/pac-proxy (Tailscale tshttpproxy model); push after the release.
- **Relays and edges behind TLS-inspecting firewalls:** today pb works only when IT excludes our relay/edge hosts from inspection. Relays and edges use mutual TLS (relay/derpquic/authority.go:151, edge/internal/datacarrier/endpoint.go:69-83) and the client pins them (cli/internal/peertransport/tailnet/relay.go:645, cli/internal/hostruntime/preview/attachment_session_source.go:537-551, attachment_types.go:104). Copy Tailscale DERP: outer TLS with system roots and no client certificate; the client proves its key inside the stream; payload already end-to-end. For previews, a design where the edge does not decrypt (the machine holds the certificate) or an inner identity check. About 1–1.5 days following Tailscale DERP (BSD); the hard part is deploying cli, server, relay and edge together, so do it right after launch, not on launch day.
- *Optional, low priority:* bind the refresh and API-token exchange requests to a device key, so a TLS-inspecting firewall can't reuse them. GitHub, Slack and browsers don't do this either; only if a customer asks.

### Code health
- **One shared server client:** about 30 parts of cli/ build their own requests and attach the bearer token themselves (grep '"Bearer "' in cli/). Move them all onto one client, so signing, inner encryption, retries and proxy handling are each one change.

### Features
- Device posture checks (OS version, disk encryption, EDR).
- Mobile apps (iOS, Android; needs the OS VPN API).
- MCP server for agents: built (PLAN SDK section, phase 0; CHECKLIST F30).
- Time-bound / on-demand access.
- Gates on public tunnels: PIN, email code, geo, WAF rules (Pangolin).
- Network flow logs.
- Sharing a machine with another account.
- Tailnet-lock-style signed machine keys.
- Webhooks; Terraform provider.
- Browser client (RDP/VNC/SSH in the browser).
- Embed pb in programs (tsnet-like SDK).
- Locking pb settings through MDM profiles (rollout itself is already covered by recipes).

### CI and tests
- CircleCI glue cleanup; e2e setup speedup.

## Soon: right after the smoke
- PAC proxies via the OS (Tailscale net/tshttpproxy): Windows WinHttpGetProxyForUrl, macOS CFNetworkCopyProxiesForURL (cgo). Today a PAC-only network connects directly; credentials in proxy URLs are accepted.

### Server suite: timing-only failures on a slow gate host (1 Dec)

A full server `-race` run on `hermes` (local Postgres on a slow disk: 22–44 % iowait, 19–29 ms await) failed; the same
suite on a clean pool runner passed 107/107 packages with every latency budget met. Gate runs use pool runners.
N/M below is failures/runs on the pool runner for cee16401d1 and base b92ac658b8 alike unless said otherwise; "load" is
the failing packages run together with `-race` (10 or 3 rounds), "pressure" one more round at GOMAXPROCS=2, `-p 8`.
All failed once on `hermes` and passed its rerun unless said otherwise.

- Failed twice on `hermes`, 0/10 on both SHAs: managedssh ObserveHostWaitsForAMachineWrite (one 30 s budget for the
  whole body), metering ReconnectStormRuntimeObservations (3 s pool acquire bound under the storm). The other two,
  billing first-usage-window and the per-account address leases, were product faults and are fixed.
- 0/11 load+pressure: peersessions AccountWideInvalidation (4 min package budget) and OfflineSessionRights (the
  fixture stamps the relay heartbeat once; 40 registrations later it is stale), runtimeattachment TunnelsMoveOntoTheEngine
  (1 s handover decision), selfhost RegionListUnions and SelfhostHTTPTopologyPolicy (fixture timestamps stamped once),
  teams TeamActivity, transactionalmail MailLeaseRetryHorizon, usermachines PersonalAccessSessions (5 s per call) and
  RetentionBatches (1.59 s against 1 s), workspace WorkspaceNames, apitokens APITokenLifecycle (fixture fixed).
- 0/4: recordings PostgresRecordingsArchive.
- 30 s statement_timeout (57014), pressure round only: resourceusage LargeHistoryFullPage 1/12 on cee16401d1, 0/11 on
  base; teams TeamAtTenThousandMembers 1/5 on both. On `hermes` the ten-thousand-member grant also took 7.7 s against
  6 s. Both pass their reruns.
- app PerformanceBudgets on `hermes` only: team billing p50 199.7 ms against 50 ms (24 round trips on a slow disk);
  10.4 ms on the pool runner. Fewer round trips on that route is the real improvement.

### Private proxy refusal path can be spammed by a local user (P3 review, 29 Nov)
Each refused loopback client costs an inline socket scan (macOS: every process of the user) and one CaptureFailure in
`privatepreviewproxy/peer_owner.go`. Another local user can repeat it. Bound it: rate-limit both per minute.

### macOS peer-relay failover is one-sided (28 Nov)
After direct-path loss, server→client stays on DERP for 35 s while client→server moves to the peer relay (no drop; transfers succeed). Seen once in TestPeerRelayOnlyDialUnderCPUStarvation under CPU starvation on macOS -race (1 of 4); 20 of 20 passed on a fresh run. Evidence: paperboat-private/test-logs/trackb-0dd1470ef/mac-native-x4.log (failed run), paperboat-private/test-logs/trackb-flake20/mac5-x20.log.

### Unverified first sign-up can claim an address (L36)
A new WorkOS subject with email_verified=false still creates an account (WorkOS SSO and test fixtures report unverified, so refusing it locked out real users and was reverted). Such an account then blocks the verified owner's x+tag/exact sign-up with 409. Fix after launch: let a verified sign-up take over an address held only by an unverified account that never verified, or require verification per auth method.

### Refresh vs ban row-lock order (found in L36 review)
WorkOS session refresh locks the session row (FOR UPDATE OF s, held across the WorkOS call) and then updates the users row; operator ban locks users FOR UPDATE and then revokes sessions. Postgres resolves the rare deadlock by aborting one side; if refresh loses, the rotated refresh token is rolled back and that user is signed out once. Fix: take the users row lock first in refresh (separate lock before the session row), or update users in a second transaction. Already there before L36; impact is one sign-out of an account being banned.

### email_not_verified shows as "provider unavailable"
WorkOSVerificationError{Reason:"email_not_verified"} has HTTPStatus 0, so the callback handler answers 503 provider_unavailable instead of a clear "verify your email" message. Map it to its own 403 code and console text.

### Account deletion: proof of a fresh sign-in (29 Nov)
- Future: emailed one-time code to confirm account deletion. Today an existing browser session can count as a fresh
  sign-in: a plain `/auth/sign-in` silently reuses the AuthKit session and `server/internal/auth/auth.go:237` stamps it
  now (seen live). Lead to verify against real tokens: the WorkOS access token's `auth_time` claim.
- Unproven (29 Nov): the "account deleted" notice email step of `console-account-delete` (the rehearsal runs mail
  record-only). Check it in the full E2E with real mail on.

### Recovery path when a user's WorkOS identity changes (L36)
Sign-in refuses a new WorkOS subject whose canonical address already has an account (F13-07, no alias merge). If WorkOS ever gives a real user a new subject for the same address (user deleted and recreated), they get email_already_registered with no way back in. Rare; after launch add a support-driven re-link (verified exact-address match, audited).

### Billing: late usage report before the post-payment step (B2 follow-up, 28 Nov)
After a payment ends a lapsed grace, the webhook opens the paid usage window in a separate best-effort step. A usage report dated before the payment that arrives before that step (or after it failed) splits the Free row at the report's time, so some lapsed Free hours count as paid. Fix: split at the later of the report time and the payment time (store the payment moment on the workspace).

### Billing: Stripe moves period_start during a lapse (B2 follow-up, 28 Nov)
If Stripe starts a new period while the workspace is still unpaid, the Free row is split at the new period start, not at the payment, and late reports between the two use the paid allowance. Fix: when the workspace was past_due/unpaid with its grace expired, the webhook splits at the payment time instead of period_start.

### Drop control_tunnel_nodes.capacity_limit
Until the commit that lists columns explicitly, the generated `RETURNING *` / `SELECT *` queries (edge register, heartbeat, stale list) read `control_tunnel_nodes.capacity_limit`, so dropping it under such a server fails every edge heartbeat. Only one deploy after that commit ships: `SET LOCAL lock_timeout = '5s'; ALTER TABLE paperboat.control_tunnel_nodes DROP COLUMN capacity_limit;` (forward-only Down, `-- contract-after:` the newest migration in that shipped deploy), then `make generate`.

### Scale: team writes at 10,000 members (30 Nov)
Team writes now read only the caller's and target's member rows. Measured at 9,999 members (pool runner): ENV grant 1.65-2.16 s, role change 434-555 ms. Role change breakdown: policy member list (policyInventoryTx) loaded twice, about 122 ms each; the peer-policy triggers on `UPDATE team_members` (80 ms) and `UPDATE teams SET generation` (76 ms). Each of those triggers runs peer_policy_team_keys (migration 334), which publishes a key for every member and machine of the team. Plan, Opus-low critical: (1) publish one team-level peer-policy key and have peers/relays resolve membership, instead of one key per member; (2) compile policy from a member lookup limited to the referenced members/emails, with the same result as the full inventory. Target: a team write under 100 ms at 9,999 members; then tighten TestPostgresTeamAtTenThousandMembers to 100 ms.
12-02 (after migration 537, statement-level team_members peer_network triggers): the 57014 in TestPostgresTeamAtTenThousandMembers is gone (0 in 20 runs under GOMAXPROCS=2 -p 8 -race pressure; before 2/2 died in the per-row trigger chain). Under that artificial pressure the ENV grant at 9,999 members still takes 6.9-7.5 s against the test's 6 s limit (large_team_postgres_test.go:149): 9/20 runs, timing only, correct results; normal suite passes. Perf item, same plan as above.

### Scale: peer-network config fan-out
Machines get deltas since the signed configuration delta landed (`ConfigurationDelta`). Left: check in production that "peer network configuration
slow" builds and predicate-lock pressure on a 100+ machine account are really gone; if not, cap the build cost per account.

### At launch: rehearsal DB backups (30 Nov)
At launch: clear the rehearsal DB backups on coolify.

### Edge: send a WebSocket close frame when a preview stream ends (30 Nov)
When an edge restarts or a carrier ends, visitors' WebSockets get a bare TCP close (EOF) with no close frame. Send 1001 (going away) on edge shutdown and 1011 when the carrier is lost, so clients can tell a restart from an error. Close frames are written only at upgrade time today (edge/internal/edgehttp/policy.go writeWebSocketClose). Most clients reconnect either way.

### Before real users: a proper log plan (30 Nov)
Server logs one line per request, about 90% of the volume, and it grows in step with the number of devices. Decide sampling, levels and retention before real traffic. User: not now, plan it then.

### From the final launch batch (26 Nov): recorded, after launch
Measured during the 22-26 Nov fix batch; none makes first use feel broken, so they wait.
- **Team revocation** 4.8 s at 1,000 machines (119 ms at 10, 561 ms at 100); branch `fix/revoke-set`.
- **Parallel opens group commit:** worse on a slow disk (4/20 vs 19/20 at 120 s), parked.
- **Slow or stalled disk:** daemon syncs ~1/s at idle; cold pair on a slow disk > 100 s to first open; closing a terminal 5-9 s on a stalled disk; a new ssh session waits on its audit write.
- **exec/ssh right after a daemon restart:** limits 5 s / 10 s; Mac peer exec once missed 5 s.
- **Managed SSH:** a stopped sshd reaches the machine list after up to ~82 s by design (2 probes 30-35 s apart + 10 s poll); `pb ssh` itself refuses in ~2 s.
- **Config builds:** cap per account at 4 (p99 114 -> 26 ms measured). Cached peer document up to 9 min stale for another owner's host. Team change notices 22 ms at 1,000 members.
- **Edge with permanently refused credentials** keeps its 5 s control loop (~45 % CPU for 12 days on a stale staging edge); `edge` control loop has no backoff or exit on 401.
- **100-session typing run** (lag fix proven at 22 sessions).
- **Not reproduced, watch for:** `pb ssh` stalled ~115 s with the store locked (Windows not checked); 4 min "offline" after a same-version install.
- **DNS cache for relay/edge QUIC dials** and the carrier TCP fallback (`connector/data_carrier_endpoint.go:164`).
- **Unreliable test:** `TestForwardExecInputSwitchesConnectionsAndReplaysTheJournal` fails in a 20x run on main.
- **Failed restore leaves a mixed set:** when the native-installation restore fails (a revoked machine whose previous carrier cannot start), `LifecycleManager.rollbackKeeping` (`cli/internal/hostruntime/service/transaction.go`, the `nativeInstallation.Restore` return) stops before the component restores, so the host service keeps the new build until the journal retry succeeds. The message says the restore did not finish (388e7b487 + cause-text fix). Idea: keep restoring components after a failed native restore and join the errors; test with an unrestorable `NativeInstallationState` and assert every component's `Restore` ran.
- **Security review (week of 27 Nov):** elevated PowerShell on Windows loads modules via the user's PSModulePath; the machine guard takes its install dir from `%ProgramFiles%`. Proposed: clean the environment once where pb elevates.

### From the smoke-gate triage (27 Nov): recorded, after launch
User rule: before launch, fix what a user would notice or feel; the rest waits here.
- **Path display:** `pb status` / the client can briefly show "direct" while traffic goes through the relay (seen on a self-hosted relay). The smoke's strict path check reports it.
- **`pb relay list`** shows only the region ("eu Europe"), no node name: decide whether that is intended.
- **Relay admission:** a relay logged a transient "relay admission refused ... fence generation 7" after a resume.
- **Windows SSH setup time:** about 200 ms over budget (smoke `ssh-setup-time`: 1322 ms, allowed 1142 ms on 26 Nov).
- **Update gate logging:** the hostd journal has no start/end line per update gate operation, only unclassified diagnostic events.
- **Self-host enrolment (operator only):** send the edge domains and browser access in the claim (node reports inspect version 2, optional `edge_config`, server sends it only to v2). Open review finding: a stopped or restarted `pbh` can leave the runtime handoff behind, so an old tunnel runs unsupervised. Work kept unpushed on local branch `fix/enrol-claim-edge-config`.
- **release.yml:** `always()` ignores cancellation in two jobs.
- **Test hygiene:** a deploy test may still expect the removed postgres service (fix now only if CI fails); some device-smoke scripts still SSH to the old deployment-host setting; the paste tests append env overrides after the user's environment, so TERM/INPUTRC/ZDOTDIR can affect the bash/zsh subtests.
- **`pb pair` on HTTP 429:** the CLI does not honor Retry-After or retry, and says "invalid machine bootstrap" (`local_io`) instead of rate limited (`cli/internal/hostruntime/bootstrap/bootstrap.go`).
- **Self-host first platform wildcard is slow with a straggler edge:** `Coordinator.Ensure` makes every first certificate all-or-nothing (`requireAll`, `server/internal/tunnelcert/coordinator.go`, `domain.CertificateReference == ""`), and that also covers a platform wildcard's first issue, whose targets are every ready edge. One slow edge on a fresh install delays it through retries; it succeeds once every edge is ready. Fix: scope that branch to durable routes (`TargetDurableRoute`, no leaf).
- **Windows diagnostics left by every command:** every `pb` command, even a refused one, leaves `%LOCALAPPDATA%\Paperboat\state\diagnostics` (telemetry-shutdown NDJSON and `writer.lock`) behind on Windows.
- **`pb pair --server https://app.pprbt.dev` without a token writes state:** the console host proxies `/v1` to the API, so the console check passes; pair then writes `%LOCALAPPDATA%\Paperboat\runtime\machine-identity.json` before refusing for the missing token, while reporting `state_changed:false`.
- **Official `pb install` over an enrolled dev/custom install fails at "TUF target descriptor":** `cli/internal/hostruntime/hostinstall/supplied_unix.go:149-160` reuses the previous install's `Artifact` on the bound path, and a dev predecessor's descriptor is empty, so `VerifyArtifactTarget` refuses it (seen 27 Nov on staging; also in 2026.11.26.21; fresh and official-over-official installs are fine). Fix: take `Artifact` from `InstallationTarget` for official sources; until then the message should say to uninstall, then install.
- **Installer fallback when GitHub releases/latest is down (28 Nov):** `github.com/pinksaucepasta/paperboat/releases/latest`
  answered 504 for a while around 00:00 IST while the API and `releases/latest/download/` worked. An unpinned install
  (`cli/tools/install.sh`, `install.ps1`) resolves the version through that page, so it would fail meanwhile. After launch.

## Before launch: decide

### DMCA designated agent — after launch (user 2026-11-19)

- Register the agent at dmca.copyright.gov ($6, 3 years), using the address already on the legal pages and abuse@mail.paperboat.cloud.
- The form needs a phone number: use a forwarding number (e.g. Google Voice), never a personal mobile. The site shows none.
- Stripe requires a public support phone (shown on receipts) and will not remove it: swap it for the same forwarding number.
- Amend the designation when the company is incorporated.

### Flood protection (2026-11-20)
Plan bandwidth limits stop big transfers, not floods of tiny requests; per-address limits stop one attacker, not a flood from many addresses (DDoS) against a preview or tunnel. Later: DDoS protection in front of the edges (e.g. Cloudflare Spectrum or an anycast scrubbing provider) and per-route request shedding.

## Workspaces, plans and admin panel

### Per-feature switches for a whole workspace (user 2026-11-24)

A switch per feature that turns it fully on or off for a whole workspace (for example terminals, exec, SSH, file transfer, previews,
tunnels, ENV, recordings). Off means off everywhere: the server refuses it, every `pb` command and console page says it is turned off,
and what is already running stops. Open: who flips it (the workspace's owners and admins, Paperboat's operators in the admin panel, or
both), whether a team can also lock a feature on, and how it sits next to the existing team access rules.

### Every plan limit editable in the admin panel (user 2026-11-24)

Today the panel changes the Free monthly allowance and a product's allowance, and overrides counts for one workspace. Plan-wide speed
caps (slow speed after the allowance, relay speed, terminal cap), count limits (machines, previews and tunnels, browser terminals,
public TCP, viewers) and the team per-seat allowance are server configuration and need a restart. Make all of them editable per plan
in the panel, audited, and picked up by servers, edges and relays without a restart. Check first whether the panel's team allowance
field changes a paid team's pool at all (the pool is TeamPerSeatBytes times seats).

### Regions per plan (user 2026-11-24)

Let operators choose, per plan, which managed regions a workspace may be placed in (for example Free only in one region), in the
admin panel. Today a region can only be created, changed, enabled, disabled or replaced for everyone. Needs: the rule applied when a
workspace's primary and fallback regions are chosen, a defined move when a plan changes (upgrade, downgrade, grant ending) or the rule
changes, what the fallback is when only one region is allowed, and relays decided too (they carry traffic when machines cannot
connect directly). Self-hosted regions are never limited.

### More global preview/tunnel domains from the admin panel — after launch (user 2026-11-24)

One global domain serves every preview and tunnel today (server setting; its wildcard certificate is issued, renewed and sent to every ready edge
by the server). Later: a list of global domains managed in the admin panel (add, verify, pause, remove), one wildcard certificate and wildcard
DNS record per domain on every edge, and a rule for which domain a new name gets (a default, or the user's choice).

### Admin panel: actions with no backend yet — after launch (2026-11-18)

Support, Sentry and abuse dispositions; backup and maintenance writes; selfhost verify-ingress and pools as an operator;
usage-key and mint-key lists (the panel asks for ids today); release-authority approve/reject and staged rollout; SSH CA
list and revoke; a server API to pre-mint or cancel a `pbh` enrolment code (today `pbh selfhost code` mints it on the
node, 15 min). Launch-day operator needs (operator management and MFA reset, session revoke, plan grants, server-node
resume) are being built before launch.

Node claim refused for missing route domains shows 503 'retry shortly' in admin and leaves a reservation row; surface the node's reason (signed Inspection field + server pre-check before reserve).

### Admin console after launch (user 2026-12-02)

Heavy admin work after launch. Backlog from the OSS operator-console comparison: operator delete of a user or org (GDPR requests), feature flags, global search across accounts/teams/machines, coupons. Impersonation: not planned (E2E-encrypted product); if ever, read-only 'view as' with a required reason and a visible banner.

## Previews, tunnels and network

### Generic UDP support — later

Recorded 2026-09-07 by Codex from the user's direction.

Add generic public and private UDP forwarding in a future scoped task. Preserve datagram
boundaries, bounded return-path mappings, expiry and cleanup. Public UDP needs assigned
endpoint ports, owner-authorized publication and abuse/traffic limits; private UDP needs
Paperboat-authorized encrypted native access. Application authentication remains protocol-specific.

UDP is deferred, not part of the current HTTP/HTTPS/WebSocket and raw TCP delivery tasks.
Internal QUIC support does not constitute generic UDP forwarding. Define actual client UX,
limits and acceptance before implementation; this note is not implementation/deployment evidence.

### Tunnel redirect and rewrite rules like Cloudflare — after launch (user 2026-11-18)

Today a tunnel has simple path redirects plus header and URL rewrite rules. After launch, research what Cloudflare
offers (Redirect Rules, Bulk Redirects, Page Rules, Transform Rules: www ↔ apex, HTTP → HTTPS, wildcard and regex
matches, query-string handling, status codes 301/302/307/308, conditions on host/path/header/country) and implement
the useful set for tunnels and custom domains.

### Priority relays in more regions — after launch

Recorded 2026-10-23 at the user's direction (a Pro extra, not affordable yet). More managed relay
regions with priority capacity for paid plans, so relay-only paths stay fast far from today's edges.
Revisit once revenue covers the extra servers.

Container mode, recorded 2026-10-23 with the entry above: today `pb` runs in Docker only as a full
systemd container (`--privileged`, systemd as PID 1). The standard shape (Tailscale, cloudflared) is an
official image: `pb daemon` in the foreground as the main process, pairing from a one-time key in an
environment variable, state on a volume, no extra privileges. Covers Docker hosts, Kubernetes and CI.

### Dual-stack edges (IPv6) — after launch (coordinator decision 2026-11-12)

The launch edges are Hetzner hosts with native IPv6 (falkenstein-1 already listens on it); no AAAA record points at them yet. Later: AAAA for the edge,
API and preview wildcard names, then owner IP rules and `--host-header` checked with real IPv6 client addresses (the IPv6 part of row X-20).

### Edge and relay regions by where machines are — after launch (user 2026-11-20)

- Launch with one edge+relay region in the US and one in the EU; add the next region (likely Singapore for Asia/India) when machines there reach about 10–15% of active machines.
- Record a country per machine and per sign-up: GeoIP of the connecting public IP at enrollment/attach (store the country only, never the address); admin shows active machines and sign-ups by country. Today nothing stores a location (`users`, `user_machines` have no country; PostHog GeoIP is on for the marketing site only).
- Relays need no change: machines already measure every relay and pick the best (`cli/internal/peertransport/tailnet/regional_selection.go`).
- Edges do: an account's edge pair is chosen when its first machine attaches and kept while healthy (`server/internal/edgeset/reconcile.go` `EnsureTx`, `select.go` `choose`), so a new closer edge only gets new accounts. Move existing accounts make-before-break: the machine opens a carrier to the new edge, the new edge serves once its previews/tunnels are ready, the old one drains its open requests and is dropped. Prior art: cloudflared keeps several connections to different colos and replaces them one at a time. Test: a preview keeps serving during the move.

### Congestion control: BBRv3 in the quic-go fork — after launch, when funded

- Today we ship BBRv1 (Hysteria's port) in our quic-go fork (`github.com/pinksaucepasta/quic-go`, branch `paperboat`); it is the only sender for every connection.
- Later, when funded: port BBRv3 (Google, IETF draft-ietf-ccwg-bbr; Chrome quiche `bbr2` code) into the fork and re-run the benchmark, including the fairness and relay-limit tests.
- Reason: v3 fixes v1's loss blindness and unfairness.

## Terminal, console and CLI
- Post-launch (user 2026-12-04): pane-style TUI at opencode / lazygit / neovim / Claude Code level: split view (machines with live status on the left; sessions, previews and transfers of the selected one on the right), a key for every action, a command palette, live status bar. Today's TUI is a menu of questions. Mockups for the user to approve before any code.

- Post-launch, critical auth code (X-29 Windows-client scripted case, found 2026-11-27 by COV-B, receipt clean-smoke-1127/receipts/x29-win-client-agent): run `pb ssh m -- <ssh options> <cmd>` inside pb's own SSH client on Windows (accept -A/-n/-o, pb-side agent forwarding) instead of ssh.exe. Cause: with stdin a PowerShell pipe or job, Win32-OpenSSH ssh.exe gets exit-status and channel close, then stays in chan_shutdown_write and never exits; plain ssh.exe without pb does the same (with or without -n), `cmd /c "... <NUL"` exits. Giving ssh.exe NUL for -n alone did not fix it (pb's own stdin pipe still matters). Documented in cli/README.md and `pb ssh --help`.

### Record `pb exec` like terminals — after launch (user 2026-12-03)

Only terminal sessions are recorded today (`recordingcontrol` + `recordings.Service`); `pb exec` runs in `execprocess` and the recorder never
sees it. Plan: when the team's recording rule covers the person, the exec manager opens a recording per exec and feeds it stdout/stderr and
the exit code, so storage, team key, archive and `pb recordings play/export` stay as they are; recordings get a kind (terminal or exec) so
lists and the console show the command line. Open: record only when a rule covers the person, or always while recording is on; stdin
left out (can be large or secret) unless decided otherwise. Critical path (host runtime + recording key): Opus writes, Codex reviews,
device check on all three OSes. About a day.

### CLI UX review and fixes — before customizable shortcuts

Recorded 2026-09-08 by Codex from the user's direction.

Review all CLI commands for clear, user-oriented names and consistent workflows before
adding customizable shortcuts. For example, consider `pb device manage` instead of
`pb device capabilities`: users should not need internal terminology to find device
controls. This example is a direction to evaluate, not a finalized command replacement.

Walk through the full command tree, help/discoverability, flags, defaults, output and error
messages. Simplify awkward or redundant commands around what users want to do. Update
affected CLI contracts, docs, completions, examples and agent interfaces together when
changes are selected. Settle the canonical UX first so customization builds on a coherent
interface rather than hiding confusing commands.

This is a future discussion/review item, not implementation authorization or a new launch gate.

### Browser terminal over WebTransport — planned direction

Recorded 2026-09-26 at the user's direction. Use WebTransport for the browser terminal,
over HTTP/3 and QUIC. Prefer one WebTransport path over maintaining WebTransport and WSS
paths in parallel unless real browser/network testing shows a fallback is needed. WebTransport
does not have a TCP mode: if HTTP/3/QUIC is unavailable or blocked, the browser cannot use
this path. Any WSS fallback is a separate transport decision, not WebTransport over TCP.

This changes only the browser terminal carrier. Keep terminal rendering in the browser,
the existing one-use access ticket and View/Interact authorization, and end-to-end encryption
between browser and host through the edge. Do not route terminal content through the control
plane. Before selecting a fallback, test real browsers and restrictive networks, plus input,
output, resize, replay, background-tab recovery, reconnect, revocation and cleanup. This is
planning direction only, not implementation or deployment evidence.

### Console talks to the local `pb` (browser ↔ local daemon bridge)

When the console runs on a computer that has `pb` signed in to the same account, the page
could use that local `pb` instead of our servers and edges. Candidate uses:
- terminals and exec straight over the peer-to-peer path (lower latency, no edge bandwidth);
- file transfers and Inbox downloads machine to machine, and drag-and-drop uploads from the page;
- private previews and private ports opened through the local `pb` (127.100.x.x) without
  browser sign-in at the edge;
- ENV vault unlock done by the local `pb` (keys never in the page);
- live machine status, diagnostics and `pb doctor` results shown from the local daemon;
- "Open in terminal / VS Code" buttons that hand off to the local `pb`.

Open questions before building: browser rules for a public page reaching a local port (Chrome
Private Network Access, Safari blocks), pairing so other websites can't use it, origin checks,
fallback to the normal path when no local `pb` is present, and not ending up with two code
paths per feature. Not for launch (user, 2026-10-21).

### Terminal recordings: asciicast v3 and player features — after launch (user 2026-11-17)

Today recordings are asciicast v2 segments, `pb recordings export` writes v2, and the console replays with the same
wterm + Ghostty renderer as live sessions (seek, 1–8× speed; the CLI also has `--idle-limit`). Decision: keep v2 and our
own player for launch (v2 is what most tools read; one renderer keeps replay identical to live). Later, in order:
idle limit in the console player; markers and keyboard shortcuts in our player; optional
`pb recordings export --format v3` (asciicast v3: relative intervals, marker/exit events, header term metadata) with v2
staying the default. Not planned: switching to asciinema-player (it brings a second terminal emulator).

- Socket-based agent that Git-for-Windows ssh can reach (after launch): the managed agent is a Windows named pipe, which MSYS OpenSSH cannot use; until then Git runs through `git config --global core.sshCommand C:/Windows/System32/OpenSSH/ssh.exe` (pb ssh doctor prints it).

### Remote desktop beta — deferred former Task 38

Moved from TRACKER.md on 2026-09-08 by Codex at user direction. Not scheduled,
not a launch requirement and not a Task 45 acceptance dependency.

When selected, integrate one existing third-party implementation and an explicitly
authorized native TCP/UDP adapter. Reuse Task 20/23 evidence and resolve current
prerequisites at activation. Define supported OS/provider/protocol versions, a named
owner and bounded effort before implementation. Do not build encoders, display/audio/input
stacks, drivers or a streaming engine, or expand core transport support implicitly.

Require actual pairing, per-resource control authorization, account/device isolation,
revocation, audit, cleanup, latency and degraded relay behavior on the declared matrix.
Userspace WireGuard alone does not prove compatibility. Preserve security and publish
honest support limitations; the beta must not block native SSH/editor workflows.

## Install and platforms
- Post-launch (decided 2026-11-30): Tailscale-style single-process non-root mode as the long-term design. Today user mode (usermode.Env, set by `pb daemon --foreground` as non-root) still runs the system layout's pieces as separate processes (supervisor, session owner, hostd, its own sshd on 22022) with custody checks widened to "root or the invoking user" through usermode.TrustedOwner. tailscaled runs unprivileged as one process with userspace networking and built-in SSH; converge on that (one process, no catalog/descriptor custody, built-in SSH from the line above) once launch is out.
- Post-launch (decided 2026-11-30): a built-in Go SSH server in pb for containers with no sshd, as Tailscale SSH (ssh/tailssh: gliderssh + x/crypto/ssh, incubator re-exec, ~10k lines incl. SFTP/forwarding/recording) and NetBird (client/ssh/server: gliderlabs/ssh on 22022, ~15 files) do. Today pb never speaks SSH server-side: it bridges the peer stream to a local sshd (managedssh/bridge.go:100) and the client is real OpenSSH (ProxyCommand + KnownHostsCommand), so scp/rsync/-L/-R/agent forwarding come free. Built-in needs server + auth + su/setuid incubator + new pkg/sftp + both forwarding directions + agent: >=1500-2500 lines plus OpenSSH-compat bugs. Launch uses openssh-server from the distro package manager, started by pb when there is no init.

### `pb pair` below 8 s on Linux

After the 2026-11-26 fixes pb pair takes ~11.5 s in a container (was ~19 s). What is left, measured
(journal, ms from pair start): enrollment and sudo ~2.9 s, carrier start ~1.3 s, hostd start ~1.2 s
(Type=notify after the worker boots), remaining systemd reloads ~0.4 s, bind restart to return ~2 s.
Also: nothing is printed between "Administrator approval is required..." and "ready" (now ~8 s);
progress text is a product call. Evidence: paperboat-private fix-batch-1122/pair-timing.
Next: (1) one shared keep-alive transport for the pre-sudo clients (api/http.go:34,
enrollment/client.go:331, machinecontrol): each opens a new TCP+TLS connection (~0.25 s from
linuxpool-4), ~1-1.5 s per pair; (2) trace a carrier and a hostd start to find their ~1.2 s each.

### Tunnel-only mode without a Paperboat machine (and an official container image)

`pb tunnel run --token <token>` for a Docker container, Kubernetes pod or CI job, like
`cloudflared tunnel run --token`: nothing joins the account and nothing installs into
the system; it only forwards a tunnel to the app next to it. Needs a tunnel token with
rotation and one more admission path. Decision (2026-10-20): not for launch; until then
every tunnel runs on an enrolled Paperboat machine.

### macOS Developer ID signing — after launch

Release builds are ad-hoc signed only (`.github/workflows/release.yml`), so macOS treats every `pb` update as a new app: the local-network permission prompt returns after each update and the identity macOS keys permissions on is not stable. Needs an Apple Developer Program membership (paid, user decision 2026-11-16: not now), a Developer ID Application certificate in CI secrets, `codesign --options runtime` with that identity and notarization (`notarytool`) in the release job, and a check that an update keeps the local-network grant.

## Servers and scale

### Large teams (10,000 members) — scale risks (2026-11-30)

- Every team write takes the team lock and loads all members and grants (`server/internal/teams/store.go` mutation load, ~lines 86-150 and 452). At 10,000 members each change reads the whole team. Idea: an auth-only fast path that checks the actor's own row and loads the rest only when the change needs it.
- `policy_store.go` recomputes per member on every membership change (recording_key_grants, vault re-grant): O(members) work inside the request. Batch it and move it to background work.
- The console team page and `pb team` read the full team eagerly (members, grants, machines: up to 100 pages of 200). Make them lazy: page on scroll or on demand.

### Teammate file sends: seal the file list — after launch (user 2026-12-03)

Every teammate send (live and offline) is a team inbox request whose file list (`basename`, `size`, plaintext `sha256`,
`server/internal/teaminbox/service.go:47`) the server stores in the clear; the security page states it. The server only needs the
encrypted parts' sizes and hashes (`stored.go` presigns PUTs with those). Step 1, about half a day, no UI change: move the plaintext
SHA-256 into a blob sealed to the recipient machines' keys (like `SealedKeys`), so the server can no longer confirm a known file was
sent. Step 2, only if a customer or security review asks (about 1-2 days, ~10 server, ~8 CLI, ~8 console files, ~50 tests): seal the
names too; `pb` shows them, the console and notification emails show "3 files, 2.1 MB from alice". Crypto/protocol: Opus writes,
review before push, send check on all three OSes; update the security page row with it.

### Self-hosted control server through pbh — after launch (user 2026-11-19)

- `pbh` already installs self-hosted relays and edges. Extend it to install the whole server (API, database, console), so a company can run Paperboat entirely on its own machines.
- Needs real work first: database setup and upgrades, sign-in without our WorkOS account, email, TLS and domains, backups, and updates through the same signed release path.

### Multi-region control servers — after launch (user 2026-11-19)

- Route the one API address to the nearest healthy region with a DNS load balancer (e.g. Cloudflare geo steering), like Tailscale's single control address. `pb` and the console stay unchanged.
- Each region's server already reads from its own replica once it has caught up with the client's commit position (`PAPERBOAT_DATABASE_REPLICA_DSN`); writes go to the primary.
- Server test speed: split the PostgreSQL `-race` suite across hosts and cache unchanged packages (about 25–30 min today).

### Before running a second server: per-server limits (2026-11-20)
Relay speed sharing (each account's relay budget split by per-relay demand), sign-up/sign-in rate limits and abuse-report rate limits live in one server's memory. Before a second server runs, move them to Postgres or a shared store, so two servers do not double the limits.

## SDK

### SDK, direct API and MCP — after launch (user 2026-11-16)

We need a Go SDK (sdk/go exists in part), a direct token-authenticated HTTP API that ships with it (scoped like a recipe,
attributed in Activity; API tokens were replaced by recipes), and an MCP server / agent skill so AI agents can use Paperboat.
Design each when it is picked up; earlier F24 design notes are in git history (WHITEBOARD before 2026-11-16).

## Email — after launch

- Onboarding emails: welcome mail after sign-up and a short first-week onboarding series (none exist today; transactional mail only)
- Promotional/product-update emails with opt-in/unsubscribe, sent via the existing transactional outbox or a separate marketing sender; mind the Resend daily quota

## Engineering and held items

### Config sync: optional per-file encryption — after launch (user decision 2026-12-02)

Config repos stay plain files that users can edit and push by hand (chezmoi/yadm style). Later, let a user mark individual files to be encrypted (age) so they are only readable on their own machines. Secrets belong in the env vault, not config sync. Also clean up the stale `.paperboat/format.json` `paperboat-chezmoi-age` markers left in old config repos from the October design.

### API spec as the single source of truth — after launch (user decision 2026-12-10)

Today `server/docs/openapi.json` (about 2 MB) is hand-written. The server test `server/internal/httpapi/openapi_contract_test.go` only checks that the route list matches the spec, so request and response field shapes in Go can drift from it without any failure, and every endpoint is written twice. The console and admin generate their TypeScript types from the spec (openapi-typescript, `api:check`), so they inherit the same gap.

Plan: copy NetBird's spec-first model (`~/ref/netbird/shared/management/http/api/openapi.yml` → oapi-codegen → `types.gen.go`). Generate the Go request and response types from the spec, so drift becomes a compile error. Keep the console and admin type generation. Serve the spec from the server (embedded, e.g. `GET /v1/openapi.json`) and add browsable API docs when we publish the public API.

### Batched integration queue — after launch (user decision 2026-11-12)

Consider a bors-style queue that tests an actual combined batch once and bisects failed
batches, if native GitHub per-PR queue throughput proves insufficient. Before launch keep
GitHub's native queue with five concurrent speculative builds, rebase merges and the fast-PR /
heavy-merge-group split. Native merge limits do not amortize CI across PRs. Prior art:
[bors-ng batching](https://bors.tech/documentation/) and
[GitHub merge queue](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-a-merge-queue).

### Remove the reliance on the Tailscale fork — after launch (user decision 2026-11-13)

The CLI's peer data plane builds on our fork github.com/pinksaucepasta/tailscale (WireGuard/magicsock/DERP-style relay, netstack). Carrying a fork means rebasing on every upstream release, owning its security fixes, and a large dependency surface for what we use. Goal: depend only on upstream libraries (wireguard-go, gvisor netstack, quic-go) or our own small packages, with no fork in go.mod. Steps to plan: inventory every fork package we import (cli/internal/peertransport/*, mesh, DERP map, tsnet-like pieces), classify each as "upstream library exists", "our code already replaces it", or "needs a small own implementation"; replace one area at a time behind the existing peer transport interfaces with device checks per area (direct path, relay, NAT rebind, update handover). Keep wire compatibility only with the current main (zero-users rule). Related: post-launch year plan (shed the fork).

### Findings 2026-11-13 (fork 2d32e5f0 vs its upstream base 610b05c5)

The fork is 4 commits, 20 files, +1110/-113 (about 400 non-test lines), 340 commits behind upstream main.
`cli/internal/peertransport` (92 files) and `relay/` (7) import ~43 `tailscale.com` packages; none of the
Tailscale control plane. Dropping Tailscale itself is a rewrite; dropping the fork is small. Per patch:

| Patch | Plan |
|---|---|
| Underlay packet trace (magicsock, ~60) | Delete; `mesh/underlay_diagnostics.go` reads it, so drop that too or use upstream `Conn.InstallCaptureHook` |
| Cloud metadata probe skip (cloudenv, -7) | Delete; call `cloudenv.Get()` in a goroutine at daemon start (cached, takes the 2 s off the connect path) |
| STUN-only regions never home (netcheck, derp.go, `HasDERP`, ~90) | Server never publishes a STUN-only region; put STUN-only nodes inside a region with a relay node, then delete |
| Per-family local endpoints (~40), relay re-discovery after rebind (3) | Upstream PRs with their tests; drop when merged |
| Peer relay policy (udprelay, ~230) | Upstream authorizes once, before `AllocateEndpoint`, via `PeerCapabilityRelay`/`RelayTarget` (`feature/relayserver/relayserver.go:136`) and revokes by stock lifetimes (30 s unbound, 5 min idle; `net/udprelay/server.go:60`). Copy that: drop the per-packet authorizer and policy deadline; keep `RevokeEndpoint` only if instant revocation is a product promise and the limiter only for per-plan bandwidth (USER DECIDES). ~230 -> ~60 or 0 |
| DERP carrier factory (~350) | Keep. Upstream relays are TCP only; Tailscale documents DERP head-of-line blocking and TCP meltdown under load/loss and moved to UDP peer relays. Our fallback, QUIC datagrams (`relay/derpquic`), is the better design there |

`cli/upstream/PATCHES.md` names fork commit
ac1095ce while both go.mod files pin 2d32e5f0.

### Hermetic E2E layer, like Tailscale's testcontrol + vnet — after launch (2026-11-30)

An in-process control server using the real control protocol and real `pb` binaries over a simulated network, for fast parallel logic tests on every PR. It does NOT replace the real-device L/M/W suite, which stays as the top layer, because our past failures came from real OS/network behaviour that fakes didn't model. Research: paperboat-private/research/e2e-practices-20261130.md.

### Held for after launch — decided 2026-11-18

- **Server breach readiness** (decided 2026-11-18): one break-glass operator action that rotates every account's
  SSH CA, the machine-trusted signing keys and session keys and signs out every browser, CLI, API and recipe session,
  with progress in the admin panel; key rollover that machines accept without a reinstall; a timed staging drill.
  Later, when revenue allows: CA and signing keys in a KMS/HSM so a breach cannot copy them. Before launch we only
  check that release signing cannot be done from the prod server and write the private runbook.
- **Package repositories (apt/yum/Homebrew with GPG, like Tailscale)** (decided 2026-11-18): after launch, publish signed
  apt, yum/dnf and Homebrew repositories so `apt install paperboat` and `brew install paperboat` work and update with the
  system. At launch first install is the fixed installer verified with the release key (`cli/tools/install.sh`).
  Prior art: Tailscale `scripts/installer.sh` (GPG-signed apt/yum repos) and NetBird `release_files/install.sh`.
- **KMS/HSM for CA and signing keys** (decided 2026-11-18): when revenue allows, hold the CA and signing keys in a KMS/HSM so a
  breach cannot copy them.
- **Status page: move to a hosted provider when revenue allows; swap the adapter.** Ours (`status/`) stays until then. The seams: probes post through
  one client (`tools/probe/status_report.py`), and the admin panel reaches incidents and maintenance through one server-side interface
  (`admin/lib/server/status-provider.ts`); a hosted provider (incident.io, Atlassian Statuspage) means one new adapter there plus publishing
  component states from `status/lib/tick.ts`.
- **Shared contracts not merged yet** (skipped on purpose by the dedup worktree; code health only, no user-visible gain):
  release index (move release policy to `shared/`, validate at the release gate and in the client), terminal attach
  descriptor (an optional field becomes required; client and server deploy together), tunnel config snapshot
  (hash-relevant field tags and two diverging validators must become one). Also still to check: inspector, tunnel view
  types, config assignment.
- **One error tracker: self-hosted GlitchTip (user decision 2026-12-15).** No sentry.io SaaS anywhere; the Sentry SDKs stay
  because GlitchTip speaks their protocol. GlitchTip takes errors only; logs, traces, metrics, cron monitors and detectors
  are not offered. Post-launch: a paid hosted tracker would be a new decision, not a second path.
- **Release safety still post-launch by design:** upgrade matrix (old/new client × server × edge) and release channels
  (dev, beta, stable).
- **Admin panel data:** device/browser and country insights need the console and site to send `$browser` /
  `$device_type` with their events; retention needs new explicit events (privacy decision first).
- **TUI:** `huh` forms only if a real multi-field form appears (e.g. `pb env set` name + hidden value); a real Windows
  console check of the narrow-terminal hint (headless runs are fixed at 120 columns).
- Post-launch: delete the unused hardened connector reader in shared/connectorprotocol (ReadFrame/ReadFrameAllowed/HandleFrame/ApplySnapshot): added with tests only (2d7557333), no shipped binary calls it (F21-35).

### From the final launch batch (26 Nov)

- Mac first open right after a daemon restart: handshake_lease takes 0.9–1.4 s and no other dial holds the token, so the cause is still unknown. Next step: trace inside acquireHandshake and the warm channel, and check that the step timer measures what it says. Other costs: application_authenticate ~0.7 s, 3 stream_authorize/admission calls in series ~0.5 s, resolve ~0.4 s. Evidence: fixwr/first-open-steps.md §7.
- **Machine-event fan-out (2026-11-26):** `private_routes` and `machine_services` are account-wide topics, so one
  machine's route or service change wakes every machine of the account. On the 72-machine smoke account that was ≈41
  moves/min (private_routes 16, machine_services 12, peer_network 8, inventory 5) and ≈35–38 wait answers/min per host
  process. Publish those two topics only to machines that can use the route or service (migrations 217/448, ~10× fewer
  answers); 800 ms coalescing alone saves ~1.4×, so it was not done.
- **Relay update failover (2026-11-27):** updating the only relay of a region drops relayed connections for 5–50 s
  (no relay handover: the old relay stops before the new one is ready). Not a launch blocker: launch has EU and US
  regions. Once a US node exists, check that relayed pairs fail over to the other region during a relay update.
- **Pre-launch live checks to turn into E2E rows (2026-11-27):** new Windows computer reaching peers outbound; GitHub
  disconnect and reconnect; drain and resume of one relay (staging only); `pb doctor` with an offline peer; parallel
  fleet install and pairing; web terminal keys typed in the first second; Windows service remove and reinstall.
- **Mac tests touch the real daemon (2026-11-27):** some `cli` `hostruntimecmd` tests on macOS act on the real
  `paperboatd` launchd job. Make them use a test-only label or a fake, so a test run never disturbs an installed pb.
- **Ctrl-C false failure on Linux (2026-11-27, rare):** Ctrl-C at a narrow moment of `pb install` / `pb update` can print
  "failed ... privileged cleanup returned an invalid result" although the new version installed and is ready. From code
  reading: the cancel check in `install_running_unix.go` reads a context cancelled later (`context.AfterFunc`), and the
  install's commit is not checked before calling it failed.
- **Ctrl-C during a Mac restore (2026-11-27, device-checked):** on a paired Mac, Ctrl-C does not stop the automatic
  restore; the old version comes back and `~/.local/bin/pb install` finishes cleanly (recovery step if in doubt). The
  text is wrong, though: it says the install failed, suggests approving administrator access and adds "privileged
  cleanup returned an invalid result", and never says the old version was restored. On an installed but not signed-in
  Mac, `machineguard` stayed on the new version after the rollback and `pb install` did not replace it; not known
  whether Ctrl-C causes that (next check: the same rollback without Ctrl-C).
- **One cancel path (2026-11-27):** Ctrl-C handling is per-step (install, update, restore, preview), so each review finds
  a new case; after launch, one shared cancel/outcome path for all steps.
- **Sign-up and email verification (2026-11-27):** `signup_policy` create-new branch doesn't check `EmailVerified`;
  relies on AuthKit's default email verification.
- **Preview unreachable faults can flood Sentry (2026-11-27):** `machine_unreachable` files a support/Sentry fault per
  attempt (httpapi `captureSupportWarning`, up to 3 per user create through the CLI retry). Check its Sentry level and
  grouping, so an edge outage does not flood Sentry.
- **`pb preview` retry budget (2026-11-27):** the 10 s budget counts only the waits, not the requests.
- **Pool runner host keys (2026-11-27):** `linuxpool.sh` trusts pool hosts by `accept-new`
  (`~/.ssh/linuxpool_known_hosts`). Record each runner's host-key fingerprint at start (from the runner's own log) and
  connect with strict checking, so a replaced or foreign VM on a slot is refused (linuxpool-9, 2026-11-27).
- **Edge drops every name on a late full ingress answer (2026-11-28):** if all decisions in a full answer have already
  expired when it arrives, `edge/internal/control/ingress.go` accepts it as an empty set and drops every hostname until
  the next good fetch (an "unchanged" answer that late keeps the current set). Needs a fetch close to the 10 s limit
  with synced clocks. Fix: treat an all-expired full answer like a failed fetch.
- **localapi peer stream half-close (2026-11-28):** when the server closes its send side first while the client is
  still uploading, the client's later half-close counts as a hangup (`cli/internal/localapi/peer_hangup_unix.go:98`)
  and the last unread upload bytes can be lost. Pre-existing, Linux and macOS; found in review of 7303fd6df.

### Host service on demand (Linux/macOS) — after launch (held 2026-12-02)

The root `host-service` idles at ~24 MB Pss on every Linux/macOS machine even though keep-awake is off by default.
- **Windows keeps it always on:** it also handles `activate_update` (hostservice/server_windows.go:239), managed-SSH
  `reconcile_ssh_authorized_keys` (:254), diagnostics and the lid policy.
- **Linux/macOS:** only `apply_availability` + `diagnostics` (hostservice/server.go). Readers of its socket: hostd's
  availability client (availability/availability_unix.go:125), `pb daemon status` (daemoncmd/service_status_unix.go:16),
  doctor (hostruntimecmd/doctor_unix.go:207,213,232). With no state file it starts with DesiredMode keep_awake until
  hostd applies allow_sleep.
- **Dead code to remove then:** `--listen-address` is parsed but unused on Unix (hostruntimecmd/host_service_unix.go:27).
- **Design (path trigger):** hostd (unprivileged) can't start a root unit, and launchd socket activation needs cgo.
  hostd creates a user-owned flag file in a persistent per-uid dir; systemd `.path` (PathExists) / launchd
  `KeepAlive{PathState}` starts the service (also at boot offline). On allow_sleep the service restores sleep, removes
  the flag and exits 0; hostd treats "no flag + no socket + allow_sleep" as observed; doctor/status treat an inactive
  unit as healthy when the flag is absent.
- **Touches:** unit/plist rendering (new .path unit, PathState), service/composition.go host component (no start or
  probe at install; .path unit through update/rollback/uninstall), availability client, server exit on allow_sleep,
  doctor, status, purge. Estimate 4–6 h plus device checks (fresh install, on/off, reboot, update, uninstall: no orphans).

## Stray planning files: open items by area (swept 30 Nov)

Open items from `research/` and the repo-root planning files that were not yet on this list. Source file in brackets. Items marked "after the public-repo move" wait for that move (user decision).

### CI and merge gates
- Arm main protection plus merge queue enforcement, after the public-repo move [research/ci-comparison-20261130.md:31]
- PRs run the race matrix, not vet only [research/ci-comparison-20261130.md:32]
- Alert on red main push failures [research/ci-comparison-20261130.md:33]
- Tree-clean guard after every test run [research/ci-comparison-20261130.md:34]
- Core e2e runs on PRs, path-filtered [research/ci-comparison-20261130.md:35]
- Require `go generate` to be a no-op [research/ci-comparison-20261130.md:36]
- Nightly govulncheck for every module [research/ci-comparison-20261130.md:37]
- One writer module cache, lookup-only readers [research/ci-comparison-20261130.md:38]
- Bench smoke on every run [research/ci-comparison-20261130.md:39]
- CODEOWNERS plus approval on release, migrations, runtime, after the public-repo move [research/ci-comparison-20261130.md:40]

### e2e and test infrastructure
- PR / nightly / release test tiers with a deploy gate, plus a duration scheduler [research/e2e-framework-design.md:5, research/e2e-practices-20261130.md:113, research/e2e-v1-format.md:108]
- Post-launch checks move out of device-smoke later [research/e2e-framework-design.md:115, research/e2e-v1-format.md:108]
- Platform ssh/account/wait parity, listed as a follow-up [research/e2e-framework-design.md:106]
- First-pass areas and tags need owner confirmation [research/e2e-framework-design.md:195]
- 38 delete candidates need owner confirmation [research/e2e-framework-design.md:196]
- `fleet_up.py` not yet proven live [research/e2e-framework-design.md:206]
- Hermetic fake control plane plus bridge lab, thin live gate [research/e2e-practices-20261130.md:109]
- Ephemeral account/team per test, per-test ports [research/e2e-practices-20261130.md:110]
- Generated matrix plus Codecov flags, OpenAPI diff gate [research/e2e-practices-20261130.md:111]
- Retry with flaky label, plus nightly repeats and artifacts [research/e2e-practices-20261130.md:112]
- Test-only seeding API replacing browser/Stripe setup [research/e2e-practices-20261130.md:114]
- Netem virtual-Internet job for relay and drain paths [research/e2e-practices-20261130.md:115]
- Drop the shared long-lived paid team; ephemeral contexts [research/e2e-practices-20261130.md:116]
- Golden existing-vs-partial tally needs a decision [research/test-lists-20261130.md:355]
- 70 F21 post-class rows deferred to post-launch [research/f21-split.md:3]
- S1-10 test: post-launch, not written [research/launch-gap-claims.md:14]
- F21-70 test: post-launch, not written [research/launch-gap-claims.md:14]

### Open launch-gap cells (not yet run)
- S4-07: claimed-node logs, restart, update not covered [research/launch-gap-list.md:21]
- F2-10: macOS and Windows signin cells still open [research/launch-gap-list.md:23]
- F3-11: 1 s stop and latency unproven [research/launch-gap-list.md:24]
- C306: macOS tunnel-address cell still open [research/launch-gap-list.md:25]
- F9-07: private tunnel access-login not run [research/launch-gap-list.md:28]
- F9-08: rename-keeps-machines in-use refusal not run [research/launch-gap-list.md:29]
- F9-09: Docker other-user elevated port untested; default private access covers loopback ports [research/launch-gap-list.md:30, :56]
- F9-10: browser 5xx live-status gating unproven [research/launch-gap-list.md:31]
- F11-07: macOS and Windows schema cells still open [research/launch-gap-list.md:33]
- F13-03T: free-zero Pro-10 TCP gating lacks device proof [research/launch-gap-list.md:35]
- F13-07: live plus_alias_signup rerun pending [research/launch-gap-list.md:36]
- F14-01: release-to-new guard-revision case still fails [research/launch-gap-list.md:37]
- X-24: Ctrl-C flood on GUI terminals still open [research/launch-gap-list.md:38]
- F19-16: Stripe sandbox console check pending [research/launch-gap-list.md:39]
- F25-13: macOS and Windows generation-0 cells open [research/launch-gap-list.md:42]
- W-16: everyone / plan / team audiences not run [research/launch-gap-list.md:43]
- S1-11: WorkOS sign-in via console dev origin [research/launch-gap-list.md:55]
- X-08: same-line cross-OS conflict gives a single result [research/launch-gap-list.md:57]
- X-09: config worker managed on each OS [research/launch-gap-list.md:58]
- X-39: reachability by service model and machine state [research/launch-gap-list.md:59]
- X-42: cross-OS reachability checks and diagnostics [research/launch-gap-list.md:60]
- X-43: inspector replay across OSes [research/launch-gap-list.md:61]
- F21-163: Windows hostd per-generation handover [research/launch-gap-list.md:62]

### Install and platforms
- `install.sh` setup, pair, token, name, port, recovery and version options unrun [research/launch-gap-list.md:175]

### Engineering and held items
- Pangolin adopt: half-open detection via read deadlines [research/pangolin-design-20261130.md:168]
- Pangolin adopt: batch high-frequency presence writes [research/pangolin-design-20261130.md:172]
- Pangolin adopt: bound labels, suppress transient-failure logs [research/pangolin-design-20261130.md:175]
- Pangolin adopt: key auth limits by credential ID [research/pangolin-design-20261130.md:178]
- Pangolin adopt: drain device sockets in stages on restart [research/pangolin-design-20261130.md:183]
- Config conflict compare removed for launch (11-30, user): server endpoint POST /v1/config-sync/environments/{id}/conflicts/{rev}/connection, its admission table, the config_compare peer scope and the host reader are unreachable (no client calls them); remove them with openapi + generated api-schema.d.ts after launch.
- Container send as the enrolled machine (Tailscale/NetBird model): server route authenticating the machine credential + permission rule (initiator, team machines, audit), hostd send endpoint, CLI routing. Post-launch; user decision 12-01.
- Inventory-driven uninstall (install-time manifest), post-launch (user decision 12-01): today uninstall re-discovers what to remove at uninstall time (final_inventory gate cli purge_unix.go:414 leftovers(); purge stages purge_unix.go:573-835; Windows install_windows.go:2483, purge_sweep_windows.go:456; machine guard live enumeration; ownedpaths allowlist). Only install-metadata.json is persisted, so anything uninstall does not know to look for is missed (repeated leftover bugs 11-25..12-01). Proposal: install records every unit/service, process, dir, PATH hook, cert, firewall rule, scheduled task, registry entry and account it creates in one manifest; uninstall removes exactly that, stops every pb process of the install, and fails if anything remains. Risks: rollback journals for partial installs, the shared multi-account machine guard (recordsRemain purge_unix.go:386), process races. Size (from code, unchallenged): ~700-900 impl + 500-700 test lines, ~10 files, 24-40 h. Reference how Tailscale/NetBird uninstall before design.
- Home relay from magicsock's netcheck (Tailscale model), post-launch (user decision 12-02). Today our self-probe (cli/internal/peertransport/tailnet/home_relay.go, daemoncmd/relay_latency.go newRelayWatcher) picks home and mesh sets it: engine.go:187 `lb.homeDERP = reg.RegionID`, regional.go:82-97 `homeDERP = regions[0]`, engine_backend.go:124 derpRegionIDLocked, ordered by relayRegionsSelectedFirst (regional_recovery.go:799,802, authorized_udp.go:295). Plan: (1) feed the fork's control-connected signal from renewal state (success → health GotStreamedMapResponse, failure → SetOutOfPollNetMap, health/health.go:740/757): without it magicsock maybeSetNearestDERP (wgengine/magicsock/derp.go:192) never moves home after the first pick; (2) home = NetInfo.PreferredDERP (engine SetNetInfoCallback), remove homeDERP/regions[0]; (3) delete home_relay.go + watcher; (4) pb status home from engine, pb relay list latency from GetLastNetcheckReport with ReSTUN on demand (idle engines stop periodic netcheck after 45 s). Netcheck works against our relays as-is (STUN on the WSS port, relay main.go:256; regionForNode STUNPort). Parked WIP: local branch wip-netcheck-home in the t3-477e08d4 worktree. Size ~2 h + suites. Measure home + failover in G-32 before shipping.
- Per-pair relay removal + Tailscale region layout, post-launch (user 12-02). Tailscale has no per-pair relay choice: sends go to the peer's advertised home region. Remove the per-pair probe/choice/promotion (tailnet/regional_recovery.go ~840-1060), regional_selection.go, and mesh reply routes (mesh/regional.go setPeerRelayRegion/replyRoute); keep per-relay grants + refusal fence, updateServices, relayDown recheck. Also move to one DERP region per geographic region with several relay nodes (today regionalID is per node, relay.go:293), which needs grant and drain rework. Failover risk: becomes detection + netcheck (≤5 s) + endpoint report reaching peers; needs a prompt home-change push (urgent refresh + server machine-event fan-out). Note: /home/ubuntu/e2e-runs/notes/per-pair-relay-removal.md. Size 3-4 h + grants/drain rework.

### After launch (user 2026-12-22)
- MCP gateway: publish MCP servers through Paperboat with rules per tool and person. The site says "coming soon".
- Mobile apps done properly: iOS, and Android on large screens, foldables and TV. Until then the Android APK is linked from the Apps page.
- Desktop app.
- Screen access to a machine (for example with Sunshine and Moonlight), as an optional module chosen when installing pb or added later with pb. Nothing decided yet.
- "Lock my machines": an optional switch, off by default, so that even someone who takes over Paperboat's servers cannot get into a person's machines (user decision 2026-12-22; the model is Tailscale's Tailnet Lock, `tka` in its source). Today machines trust access our server signs and the peer keys it lists, as with Tailscale without its lock. With the switch on, a person has a signed list of their devices; only a device on the list adds another, every machine checks the list itself, and our server only stores it. Everyone else keeps today's behaviour: signing in is always enough to get back, also after losing every device, with no approval of new browsers and no notices about keys. Whoever turns it on gets recovery codes and is told that losing all devices and the codes means pairing again. It has to cover terminals (native, browser, shared), exec, SSH certificates, files, private access, ENV, recordings, recipes, API tokens, phones and teammates. First estimate: about 22,000 lines with tests, in 11 steps, the signed list first; reuse the per-device keys, no copied master key. It cannot protect against a changed web console page, which our server delivers; pb and the app can.
