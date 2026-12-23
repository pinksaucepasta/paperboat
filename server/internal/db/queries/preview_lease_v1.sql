-- Temporary tunnels: a tunnel with a lease (tunnel_leases, migration 831), read as one row through leased_tunnels.
-- Every write takes the lease row before the tunnel row.

-- name: GetPreviewLeaseV1 :one
SELECT p.* FROM leased_tunnels AS p
WHERE p.id = sqlc.arg(id) AND p.account_id = sqlc.arg(account_id);

-- name: CreateTunnelLeaseV1 :exec
-- Before the tunnel's own row: the tunnel's address check reads the owner kind from here.
INSERT INTO tunnel_leases (tunnel_id, owner_machine_id, owner_session_id, owner_session_kind, lease_deadline, last_renewed_at)
VALUES (sqlc.arg(tunnel_id), sqlc.arg(owner_machine_id), sqlc.arg(owner_session_id), sqlc.arg(owner_session_kind), sqlc.arg(lease_deadline), sqlc.arg(now));

-- name: GetPreviewLeaseCreateOperationV1 :one
SELECT * FROM operations
WHERE resource_kind = 'tunnel' AND resource_id = sqlc.arg(resource_id) AND account_id = sqlc.arg(account_id) AND operation_type = 'tunnel.create'
ORDER BY created_at DESC, id LIMIT 1;

-- name: CompletePreviewLeaseCreateOperationV1 :one
UPDATE operations
SET phase = 'ready', state = 'succeeded', progress = 100,
    retrying = false, outcome = 'changed', updated_at = sqlc.arg(updated_at),
    completed_at = sqlc.arg(completed_at)
WHERE id = sqlc.arg(id) AND account_id = sqlc.arg(account_id)
  AND state IN ('pending','running')
RETURNING id, account_id, idempotency_key, request_hash, operation_type, resource_kind, resource_id,
          phase, state, progress, retrying, next_retry_at, error_code, outcome, result_reference,
          correlation_id, created_at, updated_at, completed_at;

-- name: FailPreviewLeaseCreateOperationV1 :one
UPDATE operations
SET phase = 'failed', state = 'failed', progress = 100,
    retrying = false, error_code = sqlc.arg(error_code), outcome = 'unchanged',
    updated_at = sqlc.arg(updated_at), completed_at = sqlc.arg(completed_at)
WHERE id = sqlc.arg(id) AND account_id = sqlc.arg(account_id)
  AND state IN ('pending','running')
RETURNING id, account_id, idempotency_key, request_hash, operation_type, resource_kind, resource_id,
          phase, state, progress, retrying, next_retry_at, error_code, outcome, result_reference,
          correlation_id, created_at, updated_at, completed_at;

-- A dispatch timeout or connection loss is not proof that the host did not
-- accept the one-shot request. Keep the lease active and mark only the
-- original create operation uncertain so a later replay can retry the same
-- operation/lease without reporting readiness.
-- name: MarkPreviewLeaseCreateOperationUncertainV1 :one
UPDATE operations AS operation
SET phase = 'dispatch', state = 'uncertain', progress = 60,
    retrying = true, error_code = sqlc.arg(error_code), outcome = 'uncertain',
    updated_at = sqlc.arg(updated_at), completed_at = NULL
WHERE operation.id = (
	SELECT candidate.id FROM operations AS candidate
	WHERE candidate.account_id = sqlc.arg(account_id)
	  AND candidate.resource_kind = 'tunnel'
	  AND candidate.resource_id = sqlc.arg(resource_id)
	  AND candidate.operation_type = 'tunnel.create'
	ORDER BY candidate.created_at DESC, candidate.id LIMIT 1
)
AND operation.account_id = sqlc.arg(account_id)
AND operation.state IN ('pending','running','uncertain')
RETURNING id, account_id, idempotency_key, request_hash, operation_type, resource_kind, resource_id,
          phase, state, progress, retrying, next_retry_at, error_code, outcome, result_reference,
          correlation_id, created_at, updated_at, completed_at;

-- name: ListPreviewLeasesV1 :many
-- One page of the temporary tunnels the account may manage, ended ones too when the state asks for them
-- (listed_tunnel_ids: each host check once per host, each row decided only until the page is full).
SELECT c.* FROM leased_tunnels AS c
WHERE c.id IN (SELECT paperboat.listed_tunnel_ids(sqlc.arg(account_id)::text, sqlc.arg(workspace_set)::boolean, sqlc.narg(workspace_team_id)::text,
  sqlc.arg(q)::text, sqlc.arg(state)::text, 'temporary', sqlc.arg(owner)::text, sqlc.arg(machine_id)::text,
  sqlc.narg(after_created_at)::timestamptz, sqlc.narg(after_id)::text,
  CASE WHEN sqlc.narg(scoped_token)::text IS NULL THEN sqlc.arg(row_limit)::integer END)) -- the page is cut after a token's scope
 AND (sqlc.narg(scoped_token)::text IS NULL OR paperboat.api_token_scope_sees_item(sqlc.narg(scoped_token)::text, 'tunnel', c.id))
ORDER BY c.created_at DESC, c.id DESC
LIMIT sqlc.arg(row_limit);

-- name: CountPreviewLeasesV1 :one
-- Every temporary tunnel ListPreviewLeasesV1 can page through with the same filters.
SELECT count(*) FROM (SELECT paperboat.listed_tunnel_ids(sqlc.arg(account_id)::text, sqlc.arg(workspace_set)::boolean,
  sqlc.narg(workspace_team_id)::text, sqlc.arg(q)::text, sqlc.arg(state)::text, 'temporary', sqlc.arg(owner)::text, sqlc.arg(machine_id)::text, NULL, NULL, NULL) AS id) AS c
WHERE sqlc.narg(scoped_token)::text IS NULL OR paperboat.api_token_scope_sees_item(sqlc.narg(scoped_token)::text, 'tunnel', c.id);

-- name: RenewPreviewLeaseV1 :execrows
-- The owner's session is what authorizes a renewal. It changes nothing a reader sees, so it moves no generation, and
-- repeating it is harmless.
UPDATE tunnel_leases
SET lease_deadline = sqlc.arg(lease_deadline), last_renewed_at = sqlc.arg(now)
WHERE tunnel_id = sqlc.arg(id)
  AND owner_machine_id = sqlc.arg(owner_machine_id)
  AND owner_session_id = sqlc.arg(owner_session_id)
  AND end_reason IS NULL;

-- name: EndTunnelLeasesV1 :many
-- Ends temporary tunnels: the lease keeps why, the tunnel is deleted (its row stays for the history) and the edges drop
-- its route. A tunnel made lasting is not temporary any more and is left alone.
WITH ended AS (
  UPDATE tunnel_leases l
  SET end_reason = sqlc.arg(end_reason)::text, allocation_state = sqlc.arg(allocation_state)::text, edge_state = 'released'
  WHERE l.tunnel_id = ANY(sqlc.arg(ids)::text[]) AND l.end_reason IS NULL AND l.converted_at IS NULL
  RETURNING l.tunnel_id
), dropped AS (
  UPDATE endpoints e SET desired_state = 'removed', updated_at = sqlc.arg(now)
  FROM ended WHERE e.tunnel_id = ended.tunnel_id AND e.kind = 'lease'
), unrouted AS (
  UPDATE tunnel_routes r SET desired_state = 'deleted', deleted_at = sqlc.arg(now), updated_at = sqlc.arg(now), generation = r.generation + 1
  FROM ended WHERE r.tunnel_id = ended.tunnel_id AND r.desired_state <> 'deleted'
)
UPDATE tunnels t
SET desired_state = 'deleted', deleted_at = sqlc.arg(now), updated_at = sqlc.arg(now), generation = t.generation + 1
FROM ended WHERE t.id = ended.tunnel_id
RETURNING t.id;

-- name: LockTunnelLeaseV1 :one
SELECT tunnel_id FROM tunnel_leases WHERE tunnel_id = sqlc.arg(id) FOR UPDATE;

-- name: ObserveTunnelLeaseV1 :one
-- What the owner machine reports about the running tunnel; false when the tunnel changed meanwhile. It moves the
-- generation, except next to a lasting route: there the generation is the tunnel's configuration, and a change of it
-- deletes this lease, so the tunnel's row is not even locked (a change locks the tunnel before the lease).
WITH observed AS (
  UPDATE tunnel_leases
  SET allocation_state = sqlc.arg(allocation_state)::text, edge_state = sqlc.arg(edge_state)::text, origin_state = sqlc.arg(origin_state)::text,
      ready_at = CASE WHEN sqlc.arg(allocation_state)::text = 'ready' AND sqlc.arg(edge_state)::text = 'ready' AND sqlc.arg(origin_state)::text = 'ready'
        THEN COALESCE(ready_at, sqlc.arg(now)::timestamptz) ELSE ready_at END
  WHERE tunnel_id = sqlc.arg(id) AND end_reason IS NULL
  RETURNING tunnel_id, converted_at
), moved AS (
  UPDATE tunnels t SET generation = t.generation + 1
  FROM observed WHERE t.id = observed.tunnel_id AND observed.converted_at IS NULL AND t.generation = sqlc.arg(expected_generation)
  RETURNING t.id
)
SELECT (EXISTS(SELECT 1 FROM moved) OR EXISTS(SELECT 1 FROM observed WHERE converted_at IS NOT NULL))::boolean AS observed;

-- name: ListLapsedTunnelLeasesV1 :many
-- lease_deadline is never later than the tunnel's own end time, so this finds both.
SELECT l.tunnel_id
FROM tunnel_leases AS l JOIN tunnels AS t ON t.id = l.tunnel_id
WHERE l.end_reason IS NULL AND l.converted_at IS NULL AND l.lease_deadline <= sqlc.arg(now)::timestamptz
  -- A foreground tunnel lives as long as its command runs, however long the owner machine is offline or asleep: a lapsed
  -- lease_deadline only ends it once its owner has been online for a grace and still did not renew. An end time ends any.
  AND (t.expires_at <= sqlc.arg(now)::timestamptz OR NOT (l.owner_session_kind = 'foreground' OR (l.owner_session_kind = 'local_lease' AND t.expires_at IS NULL))
    OR EXISTS (SELECT 1 FROM user_machines m WHERE m.id = l.owner_machine_id AND m.state = 'online' AND m.online
      AND m.deleted_at IS NULL AND m.revoked_at IS NULL AND m.updated_at <= sqlc.arg(owner_cutoff)::timestamptz))
ORDER BY l.lease_deadline, l.tunnel_id
LIMIT sqlc.arg(row_limit)
FOR UPDATE OF l SKIP LOCKED;

-- name: ListLostTunnelLeasesV1 :many
SELECT l.tunnel_id
FROM tunnel_leases AS l JOIN tunnels AS t ON t.id = l.tunnel_id
WHERE l.end_reason IS NULL AND l.converted_at IS NULL
  AND ((l.lease_deadline > sqlc.arg(now)::timestamptz AND (
      (l.owner_session_kind = 'lazy_runtime' AND l.last_renewed_at <= sqlc.arg(owner_cutoff)::timestamptz)
      -- A foreground tunnel is kept while its owner machine is offline or asleep (the machine goes offline 90 s after its
      -- last heartbeat, so the grace is the long one), and a machine that just woke has the owner cutoff to renew first.
      -- It is lost only when its owner has been online and settled and the command still does not renew: the command died.
      OR ((l.owner_session_kind = 'foreground' OR (l.owner_session_kind = 'local_lease' AND t.expires_at IS NULL)) AND l.last_renewed_at <= sqlc.arg(background_owner_cutoff)::timestamptz
        AND EXISTS (SELECT 1 FROM user_machines m WHERE m.id = l.owner_machine_id AND m.state = 'online' AND m.online
          AND m.deleted_at IS NULL AND m.revoked_at IS NULL AND m.updated_at <= sqlc.arg(owner_cutoff)::timestamptz))
      -- A background tunnel is owned by the host runtime, which may be restarting (an update); it keeps its address for a
      -- longer grace so the runtime can resume it.
      OR (l.owner_session_kind = 'local_lease' AND t.expires_at IS NOT NULL AND l.last_renewed_at <= sqlc.arg(background_owner_cutoff)::timestamptz)
      OR (l.owner_session_kind = 'lazy_runtime' AND NOT EXISTS (
        SELECT 1 FROM lazy_access_policies policy
        JOIN lazy_runtime_owners runtime ON runtime.machine_id = policy.machine_id
        JOIN user_machines machine ON machine.id = policy.machine_id
        JOIN lazy_activations activation ON activation.policy_id = policy.id
        JOIN tunnel_routes route ON route.id = 'rte_' || t.id || '_default'
        WHERE 'https://' || policy.hostname = t.stable_endpoint
          AND policy.account_id = t.account_id AND policy.machine_id = l.owner_machine_id
          AND policy.target_scheme = route.origin_scheme AND policy.target_address = route.origin_address AND policy.access_mode = t.access_mode
          AND activation.state IN ('running', 'ready')
          AND (activation.tunnel_id IS NULL OR activation.tunnel_id = t.id)
          AND policy.deleted_at IS NULL AND policy.expires_at > sqlc.arg(now)::timestamptz
          AND policy.generation = activation.policy_generation
          AND runtime.boot_id = activation.boot_id AND runtime.expires_at > sqlc.arg(now)::timestamptz
          AND l.owner_session_id = activation.owner_session_id
          AND runtime.account_id = policy.account_id
          AND runtime.installation_generation = policy.installation_generation
          AND machine.installation_generation = policy.installation_generation
          AND machine.environment_id = policy.environment_id AND machine.seat_state = 'occupied' AND machine.state = 'online' AND machine.online
          AND machine.user_id = policy.account_id AND machine.deleted_at IS NULL AND machine.revoked_at IS NULL
      ))))
    -- The owner machine was revoked or removed: nothing can renew the lease.
    OR EXISTS (SELECT 1 FROM user_machines m WHERE m.id = l.owner_machine_id AND (m.revoked_at IS NOT NULL OR m.deleted_at IS NOT NULL)
      AND (l.owner_session_kind = 'foreground' OR (l.owner_session_kind = 'local_lease' AND t.expires_at IS NULL))))
ORDER BY l.last_renewed_at, l.tunnel_id
LIMIT sqlc.arg(row_limit)
FOR UPDATE OF l SKIP LOCKED;
