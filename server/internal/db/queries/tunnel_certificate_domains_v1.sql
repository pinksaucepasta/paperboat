-- name: ListDueTunnelCertificateDomainsV1 :many
SELECT d.*
FROM tunnel_domains AS d
WHERE d.deleted_at IS NULL
  AND EXISTS(SELECT 1 FROM workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified')
  AND d.conflict_state = 'clear'
  AND NOT (d.certificate_state IN ('renewing','failed') AND d.certificate_retry_at > sqlc.arg(now)::timestamptz)
  -- A first certificate is issued only once every live edge holding the route serves its current generation, so
  -- it reaches both edges of the pair and domain.create (what `domain add --wait` polls) ends when either answers.
  -- Filtered here, not skipped by the worker, so waiting domains never fill the batch.
  -- The route of a temporary tunnel has the tunnel's id and a revision of its own.
  AND (d.certificate_reference IS NOT NULL OR coalesce((SELECT bool_and((er.tunnel_route_id IS NULL OR er.revision=r.generation)
    AND paperboat.endpoint_route_ready(er.id,sqlc.arg(now)::timestamptz,true))
    FROM tunnel_routes r JOIN endpoint_routes er ON er.tunnel_route_id=r.id OR er.id=r.tunnel_id WHERE r.id=d.route_id),false))
  AND (
    d.certificate_state IN ('issuing','renewing','failed')
    OR d.certificate_expires_at <= sqlc.arg(now)::timestamptz
    -- The workspace domain renewed: this hostname serves a copy of the certificate it replaced.
    OR EXISTS(SELECT 1 FROM workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.certificate_expires_at<>d.certificate_expires_at)
    OR (
      d.certificate_state = 'ready'
      AND EXISTS (
        SELECT 1
        FROM tunnel_certificate_records AS cert
        WHERE cert.domain_id = d.id
          AND cert.certificate_reference = d.certificate_reference
          AND cert.target_kind = 'durable_route'
          AND cert.leaf_hostname IS NULL
          AND cert.state = 'active'
          AND EXISTS (
            SELECT 1
            FROM tunnel_route_ready_edges_v1 AS ready
            WHERE ready.account_id = d.account_id
              AND ready.tunnel_id = d.tunnel_id
              AND ready.route_id = d.route_id
              AND NOT EXISTS (
                SELECT 1
                FROM tunnel_certificate_edge_distributions AS edge_cert
                WHERE edge_cert.certificate_id = cert.id
                  AND edge_cert.edge_node_id = ready.edge_node_id
                  AND edge_cert.edge_process_epoch = ready.edge_process_epoch
                  AND edge_cert.edge_assignment_generation = ready.assignment_generation
                  AND edge_cert.observed_certificate_generation = cert.certificate_generation
                  AND edge_cert.state = 'active'
              )
          )
      )
    )
  )
ORDER BY d.certificate_expires_at NULLS FIRST, d.id
LIMIT sqlc.arg(row_limit);

-- name: ListReadyTunnelCertificateEdgesV1 :many
-- The edges serving a domain's route (tunnel_route_ready_edges_v1).
SELECT ready.edge_node_id, ready.edge_process_epoch, ready.assignment_generation
FROM tunnel_route_ready_edges_v1 AS ready
JOIN tunnel_domains AS d
  ON d.route_id = ready.route_id AND d.tunnel_id = ready.tunnel_id AND d.account_id = ready.account_id
-- Live edges only: a first certificate is all-or-nothing, so a draining, stale or restarted edge must not fail it.
JOIN control_tunnel_nodes AS n ON n.id = ready.edge_node_id AND n.process_epoch = ready.edge_process_epoch
WHERE d.id = sqlc.arg(domain_id)
  AND n.ready AND n.state = 'ready' AND n.drain_deadline IS NULL AND n.roles @> ARRAY['edge']::text[]
  AND n.last_heartbeat_at > now() - interval '15 seconds' AND n.registry_expires_at > now()
ORDER BY ready.edge_node_id, ready.edge_process_epoch, ready.assignment_generation;

-- name: ListOnDemandWildcardDomainsForEdgeV1 :many
SELECT d.*
FROM tunnel_domains AS d
WHERE d.certificate_strategy = 'on_demand_leaf'
  AND d.match_type = 'one_label_wildcard'
  AND EXISTS(SELECT 1 FROM workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified')
  AND d.conflict_state = 'clear'
  AND paperboat.tunnel_domain_certificate_serves(d.certificate_state,d.certificate_reference,d.certificate_expires_at)
  AND d.deleted_at IS NULL
  AND EXISTS (
    SELECT 1
    FROM tunnel_route_ready_edges_v1 AS a
    WHERE a.route_id = d.route_id AND a.tunnel_id = d.tunnel_id AND a.account_id = d.account_id
      AND a.edge_node_id = sqlc.arg(edge_node_id)
      AND a.edge_process_epoch = sqlc.arg(edge_process_epoch)
  )
  AND EXISTS (
    SELECT 1
    FROM tunnel_certificate_records AS cert
    WHERE cert.domain_id = d.id
      AND cert.certificate_reference = d.certificate_reference
      AND cert.target_kind = 'durable_route'
      AND cert.leaf_hostname IS NULL
      AND cert.state = 'active'
  )
ORDER BY d.id
LIMIT sqlc.arg(row_limit);

-- name: GetExactTunnelCertificateDomainForEdgeV1 :one
-- A verified custom domain the edge serves, with an active certificate: the edge asks for it when it has none (or
-- only one about to expire) because the push that carried it missed this edge.
SELECT d.*
FROM tunnel_domains AS d
WHERE d.match_type = 'exact'
  AND d.hostname = sqlc.arg(hostname)
  AND EXISTS(SELECT 1 FROM workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified')
  AND d.conflict_state = 'clear'
  AND paperboat.tunnel_domain_certificate_serves(d.certificate_state,d.certificate_reference,d.certificate_expires_at)
  AND d.deleted_at IS NULL
  AND EXISTS (
    SELECT 1
    FROM tunnel_route_ready_edges_v1 AS a
    WHERE a.route_id = d.route_id AND a.tunnel_id = d.tunnel_id AND a.account_id = d.account_id
      AND a.edge_node_id = sqlc.arg(edge_node_id)
      AND a.edge_process_epoch = sqlc.arg(edge_process_epoch)
  )
ORDER BY d.id
LIMIT 1;

-- name: MarkTunnelDomainCertificateReadyV1 :one
UPDATE tunnel_domains
SET certificate_state = 'ready',
    certificate_reference = sqlc.arg(certificate_reference),
    certificate_expires_at = sqlc.arg(certificate_expires_at),
    certificate_renewal_attempted_at = sqlc.arg(now),
    certificate_failure_code = NULL,
    certificate_failure_attempts = 0,
    certificate_retry_at = NULL,
    caa_state = 'ready',
    generation = generation + 1,
    updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(domain_id)
  AND generation = sqlc.arg(expected_generation)
  AND workspace_domain_verified(workspace_domain_id)
  AND conflict_state = 'clear'
  AND deleted_at IS NULL
RETURNING *;

-- name: MarkTunnelDomainCertificateFailureV1 :one
UPDATE tunnel_domains
SET certificate_state = CASE WHEN certificate_state = 'ready' THEN 'renewing' ELSE 'failed' END,
    certificate_renewal_attempted_at = sqlc.arg(now),
    certificate_failure_code = sqlc.arg(failure_code),
    certificate_failure_attempts = certificate_failure_attempts + 1,
    certificate_retry_at = sqlc.arg(retry_at),
    generation = generation + 1,
    updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(domain_id)
  AND generation = sqlc.arg(expected_generation)
  AND workspace_domain_verified(workspace_domain_id)
  AND deleted_at IS NULL
RETURNING *;
