-- name: ListPrivateAccessRoutesForMachineV1 :many
WITH private_routes AS (
  SELECT a.account_id,
         'tunnel'::text AS resource_kind,
         a.route_id AS resource_id,
         ''::text AS tunnel_name,
         ''::text AS route_name,
         a.route_id AS operation_id,
         ''::text AS connector_id,
         a.connector_session_id AS carrier_session_id,
         a.route_id,
         a.route_generation,
         1::bigint AS session_generation,
         a.process_generation,
         a.config_generation,
         1::bigint AS assignment_generation,
         a.edge_node_id,
         a.edge_process_epoch,
         'http'::text AS protocol,
         regexp_replace(p.endpoint, '^https://', '') AS hostname,
         a.edge_endpoints,
         a.expires_at,
         a.carrier_tunnel_id AS tunnel_id,
	         a.connector_id AS carrier_connector_id,
	         a.route_id AS assignment_id,
	         a.config_content_hash,
	         'exact'::text AS match_type,
	         ''::text AS wildcard_suffix
	         ,a.edge_carrier_server_spki_sha256
	         ,a.edge_carrier_server_certificate_chain_pem
	         ,paperboat.own_edge_address_v1(n.id)::text AS edge_address
  FROM leased_tunnel_routes AS a
  JOIN leased_tunnels AS p ON p.id = a.tunnel_id AND p.account_id = a.account_id
  JOIN control_tunnel_nodes AS n ON n.id = a.edge_node_id AND n.process_epoch = a.edge_process_epoch
  WHERE a.account_id = sqlc.arg(account_id)
    AND p.access_mode = 'private'
    AND p.owner_machine_id <> sqlc.arg(machine_id)
    AND p.terminal_state = 'active'
    AND p.lease_deadline > sqlc.arg(now)
    AND a.expires_at > sqlc.arg(now)
    AND (((n.state='ready' AND n.ready) OR (n.state='draining' AND n.drain_deadline>sqlc.arg(now))) AND (n.drain_deadline IS NULL OR n.drain_deadline>sqlc.arg(now)))
    AND n.last_heartbeat_at > sqlc.arg(now) - interval '2 minutes'
  UNION ALL
  -- Tunnel routes ride the endpoint engine (PLAN 3a): the carrier is the agent's runtime carrier.
  SELECT t.account_id, 'tunnel'::text AS resource_kind, t.id AS resource_id,
         t.name AS tunnel_name, r.name AS route_name,
         ''::text AS operation_id, (ra.admission->'binding'->>'connector_id')::text AS connector_id,
         ra.session_id AS carrier_session_id,
         r.id AS route_id, r.generation AS route_generation, 1::bigint AS session_generation,
         ra.worker_generation AS process_generation,
         (ra.admission->'binding'->>'config_generation')::bigint AS config_generation,
         x.generation AS assignment_generation,
         x.edge_node_id, x.edge_process_epoch, r.protocol,
         CASE WHEN r.protocol = 'http' THEN regexp_replace(COALESCE(r.match_hostname, t.stable_endpoint), '^https://', '') ELSE '' END AS hostname,
         ARRAY['h2://' || n.carrier_endpoint_host || ':' || n.carrier_endpoint_tcp_port::text,
               'h3://' || n.carrier_endpoint_host || ':' || n.carrier_endpoint_quic_port::text]::text[] AS edge_endpoints,
         LEAST(COALESCE(t.expires_at, sqlc.arg(now) + interval '10 minutes'), ra.expires_at, sqlc.arg(now) + interval '10 minutes') AS expires_at,
         (ra.admission->'binding'->>'tunnel_id')::text AS tunnel_id,
         (ra.admission->'binding'->>'connector_id')::text AS carrier_connector_id,
         ('epa_' || x.route_id)::text AS assignment_id, (ra.admission->>'config_content_hash')::text AS config_content_hash,
         CASE WHEN r.match_type = 'managed' THEN 'managed_exact' ELSE r.match_type END AS match_type,
         CASE WHEN r.match_type = 'one_label_wildcard' THEN regexp_replace(r.match_hostname, '^\\*\\.', '') ELSE '' END AS wildcard_suffix
         ,n.carrier_server_spki_sha256 AS edge_carrier_server_spki_sha256
         ,n.carrier_server_certificate_chain_pem AS edge_carrier_server_certificate_chain_pem
         ,paperboat.own_edge_address_v1(n.id)::text AS edge_address
  FROM endpoint_edge_assignments AS x
  JOIN endpoints AS e ON e.id = x.endpoint_id AND e.kind = 'tunnel' AND e.desired_state = 'active'
  JOIN tunnels AS t ON t.id = e.tunnel_id
  JOIN endpoint_routes AS er ON er.id = x.route_id
  JOIN tunnel_routes AS r ON r.id = er.tunnel_route_id AND r.tunnel_id = t.id
  JOIN current_tunnel_route_viewer_policy AS v ON v.route_id = r.id
  JOIN runtime_carrier_attachments AS ra
    ON ra.machine_id = e.agent_machine_id AND ra.edge_node_id = x.edge_node_id
   AND ra.edge_process_epoch = x.edge_process_epoch AND ra.session_id = x.carrier_session_id
  JOIN control_tunnel_nodes AS n ON n.id = x.edge_node_id AND n.process_epoch = x.edge_process_epoch
  WHERE t.account_id = sqlc.arg(account_id)
    AND x.desired = 'active' AND x.observed_ready AND v.effective_access_mode = 'private'
    AND t.desired_state = 'active' AND t.deleted_at IS NULL AND r.desired_state = 'active' AND r.deleted_at IS NULL
    AND ra.expires_at > sqlc.arg(now)
    AND (((n.state='ready' AND n.ready) OR (n.state='draining' AND n.drain_deadline>sqlc.arg(now))) AND (n.drain_deadline IS NULL OR n.drain_deadline>sqlc.arg(now)))
    AND n.last_heartbeat_at > sqlc.arg(now) - interval '2 minutes'
    AND n.carrier_endpoint_host IS NOT NULL
    AND n.carrier_endpoint_tcp_port IS NOT NULL
    AND n.carrier_endpoint_quic_port IS NOT NULL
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
  SELECT a.account_id, 'tunnel'::text AS resource_kind, a.route_id AS resource_id,
         ''::text AS tunnel_name, ''::text AS route_name,
         a.route_id AS operation_id, ''::text AS connector_id, a.connector_session_id AS carrier_session_id,
         a.route_id, a.route_generation, 1::bigint AS session_generation,
         a.process_generation, a.config_generation, 1::bigint AS assignment_generation,
         a.edge_node_id, a.edge_process_epoch, 'http'::text AS protocol, regexp_replace(p.endpoint, '^https://', '') AS hostname,
	         a.edge_endpoints, a.expires_at, a.carrier_tunnel_id AS tunnel_id, a.connector_id AS carrier_connector_id,
	         a.route_id AS assignment_id, a.config_content_hash,
	         'exact'::text AS match_type, ''::text AS wildcard_suffix
	         ,a.edge_carrier_server_spki_sha256
	         ,a.edge_carrier_server_certificate_chain_pem
	         ,paperboat.own_edge_address_v1(n.id)::text AS edge_address
  FROM leased_tunnel_routes AS a
  JOIN leased_tunnels AS p ON p.id = a.tunnel_id AND p.account_id = a.account_id
  JOIN control_tunnel_nodes AS n ON n.id = a.edge_node_id AND n.process_epoch = a.edge_process_epoch
  WHERE a.edge_node_id = sqlc.arg(edge_node_id) AND a.edge_process_epoch = sqlc.arg(edge_process_epoch)
    AND p.access_mode = 'private' AND p.terminal_state = 'active' AND p.lease_deadline > sqlc.arg(now)
    AND a.expires_at > sqlc.arg(now)
    AND (((n.state='ready' AND n.ready) OR (n.state='draining' AND n.drain_deadline>sqlc.arg(now))) AND (n.drain_deadline IS NULL OR n.drain_deadline>sqlc.arg(now)))
    AND n.last_heartbeat_at > sqlc.arg(now) - interval '2 minutes'
  UNION ALL
  -- Tunnel routes ride the endpoint engine (PLAN 3a): the carrier is the agent's runtime carrier.
  SELECT t.account_id, 'tunnel'::text AS resource_kind, t.id AS resource_id,
         t.name AS tunnel_name, r.name AS route_name,
         ''::text AS operation_id, (ra.admission->'binding'->>'connector_id')::text AS connector_id,
         ra.session_id AS carrier_session_id,
         r.id AS route_id, r.generation AS route_generation, 1::bigint AS session_generation,
         ra.worker_generation AS process_generation,
         (ra.admission->'binding'->>'config_generation')::bigint AS config_generation,
         x.generation AS assignment_generation,
         x.edge_node_id, x.edge_process_epoch, r.protocol,
         CASE WHEN r.protocol = 'http' THEN regexp_replace(COALESCE(r.match_hostname, t.stable_endpoint), '^https://', '') ELSE '' END AS hostname,
         ARRAY['h2://' || n.carrier_endpoint_host || ':' || n.carrier_endpoint_tcp_port::text,
               'h3://' || n.carrier_endpoint_host || ':' || n.carrier_endpoint_quic_port::text]::text[] AS edge_endpoints,
         LEAST(COALESCE(t.expires_at, sqlc.arg(now) + interval '10 minutes'), ra.expires_at, sqlc.arg(now) + interval '10 minutes') AS expires_at,
         (ra.admission->'binding'->>'tunnel_id')::text AS tunnel_id,
         (ra.admission->'binding'->>'connector_id')::text AS carrier_connector_id,
         ('epa_' || x.route_id)::text AS assignment_id, (ra.admission->>'config_content_hash')::text AS config_content_hash,
         CASE WHEN r.match_type = 'managed' THEN 'managed_exact' ELSE r.match_type END AS match_type,
         CASE WHEN r.match_type = 'one_label_wildcard' THEN regexp_replace(r.match_hostname, '^\\*\\.', '') ELSE '' END AS wildcard_suffix
         ,n.carrier_server_spki_sha256 AS edge_carrier_server_spki_sha256
         ,n.carrier_server_certificate_chain_pem AS edge_carrier_server_certificate_chain_pem
         ,paperboat.own_edge_address_v1(n.id)::text AS edge_address
  FROM endpoint_edge_assignments AS x
  JOIN endpoints AS e ON e.id = x.endpoint_id AND e.kind = 'tunnel' AND e.desired_state = 'active'
  JOIN tunnels AS t ON t.id = e.tunnel_id
  JOIN endpoint_routes AS er ON er.id = x.route_id
  JOIN tunnel_routes AS r ON r.id = er.tunnel_route_id AND r.tunnel_id = t.id
  JOIN current_tunnel_route_viewer_policy AS v ON v.route_id = r.id
  JOIN runtime_carrier_attachments AS ra
    ON ra.machine_id = e.agent_machine_id AND ra.edge_node_id = x.edge_node_id
   AND ra.edge_process_epoch = x.edge_process_epoch AND ra.session_id = x.carrier_session_id
  JOIN control_tunnel_nodes AS n ON n.id = x.edge_node_id AND n.process_epoch = x.edge_process_epoch
  WHERE x.edge_node_id = sqlc.arg(edge_node_id) AND x.edge_process_epoch = sqlc.arg(edge_process_epoch)
    AND x.desired = 'active' AND x.observed_ready AND v.effective_access_mode = 'private'
    AND t.desired_state = 'active' AND t.deleted_at IS NULL AND r.desired_state = 'active' AND r.deleted_at IS NULL
    AND ra.expires_at > sqlc.arg(now)
    AND (((n.state='ready' AND n.ready) OR (n.state='draining' AND n.drain_deadline>sqlc.arg(now))) AND (n.drain_deadline IS NULL OR n.drain_deadline>sqlc.arg(now)))
    AND n.last_heartbeat_at > sqlc.arg(now) - interval '2 minutes'
    AND n.carrier_endpoint_host IS NOT NULL
    AND n.carrier_endpoint_tcp_port IS NOT NULL
    AND n.carrier_endpoint_quic_port IS NOT NULL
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
