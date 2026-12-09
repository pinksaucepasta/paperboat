# L11 final user-facing names (WIP marker; this file is dropped before the final batch push)

## Logs (activity)
- Console: nav "Logs", route /logs; /activity and /machines/<id>/activity redirect there. Views: Activity, Network,
  Streaming (segmented control). data-* hooks: data-logs-view (activity|network|streaming), data-log-row,
  data-log-drawer, data-logs-retention. Header: "Kept for N days on <plan>." (+ "Stream to S3 or HTTPS to keep longer." on teams)
- GET /v1/activity: area ∈ account|machines|sessions|network|files|environment|team|billing|support|other; unknown -> 400
  (invalid). action = comma list (<= 20). Each event: "area", "phrase". Page: "retention_days".
- pb team activity reads /v1/activity?area=team (legacy team feed route removed).
- Audit stream NDJSON lines carry "log":"audit" | "log":"flow".

## Network flows
- GET /v1/flows ?workspace&machine_id&src_account_id&consumer&outcome&since&until&cursor&limit(1-200).
  Row: id, started_at, last_seen, ended_at, duration_ms, open, source{account_id,email,machine_id,machine_name},
  destination{machine_id,machine_name,target}, protocol, path{mode,node_id}, bytes_up, bytes_down,
  outcome ("allowed" | "denied"), reason, count, access_session_id. Page: flows, next_cursor, retention_days, dropped.
- Denied reasons: header_invalid, deadline_passed, credential, scope, unavailable, login_not_allowed, revoked (host);
  policy, machine_not_in_workspace, team_sso_required (server, path.mode "server").
- Plan: Free has NO flow logs -> GET /v1/flows and /v1/flows/export answer 409 "plan_required"; console Network view
  shows the upgrade empty state. Pro 30 d, Team 90 d. Export (csv|json) Team only; audit event team.flows_exported.
- Host upload POST /v1/usage/native-flows (machine proof). Flows appear within about 5 minutes.
- Audit streams: PUT body "include_flows": true (seeded at current max, no replay). Console switch "Include network flows".
- E2E: run flow checks on a Pro/Team workspace; a Free cell must expect 409 plan_required.

## Exec recording
- Auto: team `record` rule records the account's `pb exec` runs. Manual: `pb exec --record <machine> -- <argv>`
  (same recording_admins_only rule and refusal text as `pb recordings start`). NO manual stop for exec.
- Nothing printed to the command's stdout/stderr. `pb exec --json` output gains "recording": {"id","trigger"} when recorded.
- Recording list item: "kind" ("terminal" | "exec"), "run_as", "exit_code", "command_sealed" (E2E-sealed, base64),
  "key_generation". GET recordings list accepts ?kind=terminal|exec. `pb recordings list` shows kind, run_as, exit code;
  command only when the local vault is unlocked, else "(locked)".
- Console recordings list: Kind column "Terminal" / "Command", filter "Show: All / Terminals / Commands";
  locked vault shows "Unlock to see command".
- Recording events: stdout AND stderr are both "o" (standard asciicast, no "e"); final "m" marker "exited <code>"
  (or "killed <signal>" / "timed out"); stdin never recorded.
