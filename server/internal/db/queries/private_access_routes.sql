-- name: ListPrivateAccessRoutesForMachineV1 :many
WITH private_routes AS (
  -- The carrier is the agent's runtime carrier; the accessor dials the same edge endpoints the agent was given.
  SELECT t.account_id, 'tunnel'::text AS resource_kind, t.id AS resource_id,
         t.name AS tunnel_name, r.name AS route_name,
         (ra.admission->'binding'->>'connector_id')::text AS connector_id,
         ra.session_id AS carrier_session_id,
         r.id AS route_id, r.generation AS route_generation, 1::bigint AS session_generation,
         ra.worker_generation AS process_generation,
         (ra.admission->'binding'->>'config_generation')::bigint AS config_generation,
         x.generation AS assignment_generation,
         x.edge_node_id, x.edge_process_epoch, r.protocol,
         CASE WHEN r.protocol = 'http' THEN regexp_replace(COALESCE(r.match_hostname, '*.' || r.wildcard_suffix, t.stable_endpoint), '^https://', '') ELSE '' END AS hostname,
         ARRAY(SELECT jsonb_array_elements_text(ra.admission->'edge_endpoints'))::text[] AS edge_endpoints,
         LEAST(COALESCE(t.expires_at, sqlc.arg(now)::timestamptz + interval '10 minutes'), l.lease_deadline, ra.expires_at, sqlc.arg(now) + interval '10 minutes')::timestamptz AS expires_at,
         (ra.admission->'binding'->>'tunnel_id')::text AS tunnel_id,
         (ra.admission->'binding'->>'connector_id')::text AS carrier_connector_id,
         ('epa_' || x.route_id)::text AS assignment_id, (ra.admission->>'config_content_hash')::text AS config_content_hash,
         (CASE WHEN r.match_type = 'managed' THEN 'managed_exact' ELSE r.match_type END)::text AS match_type,
         COALESCE(r.wildcard_suffix, '')::text AS wildcard_suffix
         ,n.carrier_server_spki_sha256::text AS edge_carrier_server_spki_sha256
         ,n.carrier_server_certificate_chain_pem::text AS edge_carrier_server_certificate_chain_pem
         ,paperboat.own_edge_address_v1(n.id)::text AS edge_address
  FROM endpoint_edge_assignments AS x
  JOIN endpoints AS e ON e.id = x.endpoint_id AND e.desired_state = 'active'
  JOIN tunnels AS t ON t.id = e.tunnel_id
  LEFT JOIN tunnel_leases AS l ON l.tunnel_id = t.id
  JOIN endpoint_routes AS er ON er.id = x.route_id
  JOIN tunnel_routes AS r ON r.id = er.tunnel_route_id AND r.tunnel_id = t.id
  JOIN current_tunnel_route_viewer_policy AS v ON v.route_id = r.id
  JOIN runtime_carrier_attachments AS ra
    ON ra.machine_id = e.agent_machine_id AND ra.edge_node_id = x.edge_node_id
   AND ra.edge_process_epoch = x.edge_process_epoch AND ra.session_id = x.carrier_session_id
  JOIN control_tunnel_nodes AS n ON n.id = x.edge_node_id AND n.process_epoch = x.edge_process_epoch
  WHERE t.account_id = sqlc.arg(account_id)
    AND x.desired = 'active' AND x.observed_ready AND v.effective_access_mode = 'private'
    AND (t.expires_at IS NULL OR t.expires_at > sqlc.arg(now))
    AND t.desired_state = 'active' AND t.deleted_at IS NULL AND r.desired_state = 'active' AND r.deleted_at IS NULL
    AND EXISTS (SELECT 1 FROM tunnel_has_name(t.id, COALESCE(r.match_hostname, '*.' || r.wildcard_suffix, substring(t.stable_endpoint from 9))))
    AND (l.tunnel_id IS NULL OR (l.end_reason IS NULL AND l.lease_deadline > sqlc.arg(now)))
    AND ra.expires_at > sqlc.arg(now)
    AND (((n.state='ready' AND n.ready) OR (n.state='draining' AND n.drain_deadline>sqlc.arg(now))) AND (n.drain_deadline IS NULL OR n.drain_deadline>sqlc.arg(now)))
    AND n.last_heartbeat_at > sqlc.arg(now) - interval '2 minutes'
)
SELECT routes.*,
       machine.id AS accessor_machine_id,
       machine.installation_generation,
       machine.public_identity_key AS accessor_public_key
FROM private_routes AS routes
JOIN user_machines AS machine
  ON machine.id = sqlc.arg(machine_id)
 AND machine.user_id = routes.account_id
 AND machine.state = 'online' AND machine.online
 AND machine.revoked_at IS NULL AND machine.deleted_at IS NULL
 AND machine.public_identity_key IS NOT NULL
ORDER BY routes.resource_kind, routes.resource_id, routes.route_id;

-- name: ListPrivateAccessCarrierAdmissionsForEdgeV1 :many
WITH private_routes AS (
  -- The carrier is the agent's runtime carrier; the accessor dials the same edge endpoints the agent was given.
  SELECT t.account_id, 'tunnel'::text AS resource_kind, t.id AS resource_id,
         t.name AS tunnel_name, r.name AS route_name,
         (ra.admission->'binding'->>'connector_id')::text AS connector_id,
         ra.session_id AS carrier_session_id,
         r.id AS route_id, r.generation AS route_generation, 1::bigint AS session_generation,
         ra.worker_generation AS process_generation,
         (ra.admission->'binding'->>'config_generation')::bigint AS config_generation,
         x.generation AS assignment_generation,
         x.edge_node_id, x.edge_process_epoch, r.protocol,
         CASE WHEN r.protocol = 'http' THEN regexp_replace(COALESCE(r.match_hostname, '*.' || r.wildcard_suffix, t.stable_endpoint), '^https://', '') ELSE '' END AS hostname,
         ARRAY(SELECT jsonb_array_elements_text(ra.admission->'edge_endpoints'))::text[] AS edge_endpoints,
         LEAST(COALESCE(t.expires_at, sqlc.arg(now)::timestamptz + interval '10 minutes'), l.lease_deadline, ra.expires_at, sqlc.arg(now) + interval '10 minutes')::timestamptz AS expires_at,
         (ra.admission->'binding'->>'tunnel_id')::text AS tunnel_id,
         (ra.admission->'binding'->>'connector_id')::text AS carrier_connector_id,
         ('epa_' || x.route_id)::text AS assignment_id, (ra.admission->>'config_content_hash')::text AS config_content_hash,
         (CASE WHEN r.match_type = 'managed' THEN 'managed_exact' ELSE r.match_type END)::text AS match_type,
         COALESCE(r.wildcard_suffix, '')::text AS wildcard_suffix
         ,n.carrier_server_spki_sha256::text AS edge_carrier_server_spki_sha256
         ,n.carrier_server_certificate_chain_pem::text AS edge_carrier_server_certificate_chain_pem
         ,paperboat.own_edge_address_v1(n.id)::text AS edge_address
  FROM endpoint_edge_assignments AS x
  JOIN endpoints AS e ON e.id = x.endpoint_id AND e.desired_state = 'active'
  JOIN tunnels AS t ON t.id = e.tunnel_id
  LEFT JOIN tunnel_leases AS l ON l.tunnel_id = t.id
  JOIN endpoint_routes AS er ON er.id = x.route_id
  JOIN tunnel_routes AS r ON r.id = er.tunnel_route_id AND r.tunnel_id = t.id
  JOIN current_tunnel_route_viewer_policy AS v ON v.route_id = r.id
  JOIN runtime_carrier_attachments AS ra
    ON ra.machine_id = e.agent_machine_id AND ra.edge_node_id = x.edge_node_id
   AND ra.edge_process_epoch = x.edge_process_epoch AND ra.session_id = x.carrier_session_id
  JOIN control_tunnel_nodes AS n ON n.id = x.edge_node_id AND n.process_epoch = x.edge_process_epoch
  WHERE x.edge_node_id = sqlc.arg(edge_node_id) AND x.edge_process_epoch = sqlc.arg(edge_process_epoch)
    AND x.desired = 'active' AND x.observed_ready AND v.effective_access_mode = 'private'
    AND (t.expires_at IS NULL OR t.expires_at > sqlc.arg(now))
    AND t.desired_state = 'active' AND t.deleted_at IS NULL AND r.desired_state = 'active' AND r.deleted_at IS NULL
    AND EXISTS (SELECT 1 FROM tunnel_has_name(t.id, COALESCE(r.match_hostname, '*.' || r.wildcard_suffix, substring(t.stable_endpoint from 9))))
    AND (l.tunnel_id IS NULL OR (l.end_reason IS NULL AND l.lease_deadline > sqlc.arg(now)))
    AND ra.expires_at > sqlc.arg(now)
    AND (((n.state='ready' AND n.ready) OR (n.state='draining' AND n.drain_deadline>sqlc.arg(now))) AND (n.drain_deadline IS NULL OR n.drain_deadline>sqlc.arg(now)))
    AND n.last_heartbeat_at > sqlc.arg(now) - interval '2 minutes'
)
SELECT routes.*,
       machine.id AS accessor_machine_id,
       machine.installation_generation,
       machine.public_identity_key AS accessor_public_key
FROM private_routes AS routes
JOIN user_machines AS machine
  ON machine.user_id = routes.account_id
 AND machine.state = 'online' AND machine.online
 AND machine.revoked_at IS NULL AND machine.deleted_at IS NULL
 AND machine.public_identity_key IS NOT NULL
ORDER BY routes.resource_kind, routes.resource_id, routes.route_id, machine.id;
