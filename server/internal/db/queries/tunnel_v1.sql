-- Tunnel lifecycle queries are kept in their own sqlc input so tunnel API work
-- can evolve independently from the leases and the route API.

-- name: ListTunnelPageV1 :one
-- One page of the tunnels the account may manage, temporary ones too (listed_tunnel_ids, migration 997), with how many
-- there are: one permission pass answers both. The state 'current' is what runs, then what is paused.
WITH seen AS MATERIALIZED (
 SELECT c.id, c.account_id, c.created_at, c.desired_state='paused' AS paused,
  c.desired_state='active' AND (c.expires_at IS NULL OR c.expires_at>now()) AS live
 FROM tunnels AS c WHERE c.id IN (SELECT paperboat.listed_tunnel_ids(sqlc.arg(account_id)::text, sqlc.arg(workspace_set)::boolean, sqlc.narg(workspace_team_id)::text,
   sqlc.arg(q)::text, CASE WHEN sqlc.arg(state)::text IN ('current','live','paused') THEN '' ELSE sqlc.arg(state)::text END, sqlc.arg(lifetime)::text,
   sqlc.arg(owner)::text, sqlc.arg(machine_id)::text, NULL, NULL, NULL))
  AND (sqlc.narg(scoped_token)::text IS NULL OR paperboat.api_token_scope_sees_item(sqlc.narg(scoped_token)::text, 'tunnel', c.id))
  AND (sqlc.arg(service_id)::text='' OR EXISTS (SELECT 1 FROM tunnel_routes AS r WHERE r.tunnel_id=c.id AND r.service_id=sqlc.arg(service_id)::text AND r.deleted_at IS NULL))
), wanted AS MATERIALIZED (
 SELECT s.id, s.account_id, s.created_at, sqlc.arg(state)::text='current' AND s.paused AS later FROM seen AS s
 WHERE CASE sqlc.arg(state)::text WHEN 'current' THEN s.live OR s.paused WHEN 'live' THEN s.live WHEN 'paused' THEN s.paused ELSE true END
), page AS MATERIALIZED (
 SELECT w.id, w.account_id, row_number() OVER (ORDER BY w.later, w.created_at DESC, w.id DESC) AS place FROM wanted AS w
 WHERE sqlc.narg(after_id)::text IS NULL OR w.later>sqlc.arg(after_paused)::boolean
  OR (w.later=sqlc.arg(after_paused)::boolean AND (w.created_at, w.id)<(sqlc.narg(after_created_at)::timestamptz, sqlc.narg(after_id)::text))
 ORDER BY w.later, w.created_at DESC, w.id DESC LIMIT sqlc.arg(row_limit)
)
SELECT (SELECT count(*) FROM seen WHERE seen.live)::bigint AS live, (SELECT count(*) FROM seen WHERE seen.paused)::bigint AS paused,
 (SELECT count(*) FROM wanted)::bigint AS total,
 ARRAY(SELECT page.id FROM page ORDER BY page.place)::text[] AS ids, ARRAY(SELECT page.account_id FROM page ORDER BY page.place)::text[] AS owners;

-- name: ListTunnelsByIDV1 :many
SELECT * FROM tunnels WHERE id = ANY(sqlc.arg(ids)::text[]) ORDER BY array_position(sqlc.arg(ids)::text[], id);

-- name: CountRunningTunnelsV1 :one
-- The counts of ListTunnelPageV1, for a list of ended tunnels.
SELECT count(*) FILTER (WHERE c.desired_state='active' AND (c.expires_at IS NULL OR c.expires_at>now())) AS live,
       count(*) FILTER (WHERE c.desired_state='paused') AS paused
FROM tunnels AS c WHERE c.id IN (SELECT paperboat.listed_tunnel_ids(sqlc.arg(account_id)::text, sqlc.arg(workspace_set)::boolean,
  sqlc.narg(workspace_team_id)::text, sqlc.arg(q)::text, '', sqlc.arg(lifetime)::text, sqlc.arg(owner)::text, sqlc.arg(machine_id)::text, NULL, NULL, NULL))
 AND (sqlc.narg(scoped_token)::text IS NULL OR paperboat.api_token_scope_sees_item(sqlc.narg(scoped_token)::text, 'tunnel', c.id))
  AND (sqlc.arg(service_id)::text='' OR EXISTS (SELECT 1 FROM tunnel_routes AS r WHERE r.tunnel_id=c.id AND r.service_id=sqlc.arg(service_id)::text AND r.deleted_at IS NULL));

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
    summary_code = CASE
      WHEN sqlc.arg(expires_at_set)::boolean
        AND summary_code = 'expired'
        AND (sqlc.narg(expires_at)::timestamptz IS NULL OR sqlc.narg(expires_at)::timestamptz > sqlc.arg(now)::timestamptz)
        THEN 'pending'
      ELSE summary_code
    END,
    summary_transitioned_at = CASE
      WHEN sqlc.arg(expires_at_set)::boolean
        AND summary_code = 'expired'
        AND (sqlc.narg(expires_at)::timestamptz IS NULL OR sqlc.narg(expires_at)::timestamptz > sqlc.arg(now)::timestamptz)
        THEN sqlc.arg(now)::timestamptz
      ELSE summary_transitioned_at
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
  AND machine_capability_allowed(sqlc.arg(account_id)::text,id,'tunnel_manage')
  AND deleted_at IS NULL
  AND revoked_at IS NULL
  AND public_identity_key IS NOT NULL
FOR NO KEY UPDATE;

-- name: GetTeamOwnerOfHostV1 :one
-- The team that owns one of the account's live machines: a team machine gets tunnel access only from its team's grants.
SELECT owner_team_id::text AS team_id
FROM user_machines
WHERE id = sqlc.arg(host_id)
  AND user_id = sqlc.arg(account_id)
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
