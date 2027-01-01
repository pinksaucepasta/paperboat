-- Tunnel lifecycle queries are kept in their own sqlc input so tunnel API work
-- can evolve independently from the leases and the route API.

-- name: ListTunnelPageV1 :one
-- One page of the tunnels the account may manage, temporary ones too, with how many there are (tunnel_page, migration 1342).
-- The state 'current' is what runs, then what is paused.
SELECT t.live::bigint AS live, t.paused::bigint AS paused, t.total::bigint AS total, t.ids::text[] AS ids, t.owners::text[] AS owners
FROM paperboat.tunnel_page(sqlc.arg(account_id)::text, sqlc.arg(workspace_set)::boolean, sqlc.narg(workspace_team_id)::text,
  sqlc.arg(q)::text, sqlc.arg(state)::text, sqlc.arg(lifetime)::text, sqlc.arg(owner)::text, sqlc.arg(machine_id)::text, sqlc.narg(scoped_token)::text,
  sqlc.arg(service_id)::text, sqlc.arg(after_paused)::boolean, sqlc.narg(after_created_at)::timestamptz, sqlc.narg(after_id)::text, sqlc.arg(row_limit)::integer) AS t(live, paused, total, ids, owners);

-- name: ListTunnelsByIDV1 :many
SELECT * FROM tunnels WHERE id = ANY(sqlc.arg(ids)::text[]) ORDER BY array_position(sqlc.arg(ids)::text[], id);

-- name: CountRunningTunnelsV1 :one
-- The counts of ListTunnelPageV1, for a list of ended tunnels.
SELECT t.live::bigint AS live, t.paused::bigint AS paused
FROM paperboat.tunnel_page(sqlc.arg(account_id)::text, sqlc.arg(workspace_set)::boolean, sqlc.narg(workspace_team_id)::text,
  sqlc.arg(q)::text, '', sqlc.arg(lifetime)::text, sqlc.arg(owner)::text, sqlc.arg(machine_id)::text, sqlc.narg(scoped_token)::text,
  sqlc.arg(service_id)::text, false, NULL, NULL, 0) AS t(live, paused, total, ids, owners);

-- name: UpdateTunnelFieldsV1 :one
UPDATE tunnels
SET name = CASE
      WHEN sqlc.arg(name_set)::boolean THEN sqlc.narg(name)::text
      ELSE name
    END,
    access_mode = CASE
      WHEN sqlc.arg(access_mode_set)::boolean THEN sqlc.narg(access_mode)::text
      ELSE access_mode
    END,
    expires_at = CASE
      WHEN sqlc.arg(expires_at_set)::boolean THEN sqlc.narg(expires_at)::timestamptz
      ELSE expires_at
    END,
    generation = generation + 1,
    updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id)
  AND account_id = sqlc.arg(account_id)
  AND generation = sqlc.arg(expected_generation)
  AND desired_state <> 'deleted'
RETURNING *;

-- name: MakeTunnelLastingV1 :one
UPDATE tunnels
SET name = CASE WHEN sqlc.arg(name)::text = '' THEN name ELSE sqlc.arg(name)::text END, expires_at = NULL,
    summary_code = CASE WHEN desired_state = 'paused' THEN 'paused' ELSE 'pending' END, summary_transitioned_at = sqlc.arg(now), generation = generation + 1, updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND desired_state <> 'deleted'
RETURNING *;

-- name: GetOwnedActiveTunnelHostV1 :one
SELECT id
FROM user_machines
WHERE id = sqlc.arg(host_id)
  AND tunnel_host_allowed(sqlc.arg(account_id)::text,id)
  AND deleted_at IS NULL
  AND revoked_at IS NULL
  AND public_identity_key IS NOT NULL
FOR NO KEY UPDATE;

-- name: GetTeamOwnerOfHostV1 :one
-- The team that owns one of the account's live machines, or the live machine itself when it asks: a team machine gets tunnel access only from its team's grants.
SELECT owner_team_id::text AS team_id
FROM user_machines
WHERE id = sqlc.arg(host_id)
  AND (user_id = sqlc.arg(account_id) OR id = sqlc.arg(account_id))
  AND owner_team_id IS NOT NULL
  AND deleted_at IS NULL
  AND revoked_at IS NULL;

-- name: ListExpiredTunnelsV1 :many
-- A temporary tunnel ends with its lease instead.
SELECT *
FROM tunnels
WHERE NOT EXISTS (SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id = tunnels.id)
  AND expires_at IS NOT NULL
  AND expires_at <= sqlc.arg(now)
  AND desired_state <> 'deleted'
  AND summary_code <> 'expired'
ORDER BY expires_at ASC, id ASC
LIMIT sqlc.arg(row_limit)
FOR UPDATE SKIP LOCKED;

-- name: MarkExpiredTunnelV1 :one
UPDATE tunnels
SET summary_code = 'expired', summary_transitioned_at = sqlc.arg(now), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id)
  AND account_id = sqlc.arg(account_id)
  AND expires_at IS NOT NULL
  AND expires_at <= sqlc.arg(now)
  AND desired_state <> 'deleted'
  AND summary_code <> 'expired'
RETURNING *;

-- name: HasActivePrivateTCPRouteV1 :one
SELECT EXISTS (
  SELECT 1
  FROM tunnel_routes
  WHERE tunnel_id = sqlc.arg(tunnel_id)
    AND deleted_at IS NULL
    AND desired_state = 'active'
    AND (protocol = 'private_tcp' OR origin_scheme IN ('tcp', 'udp') OR (protocol = 'http' AND match_type = 'catch_all'))
) AS has_active_private_tcp_route;
