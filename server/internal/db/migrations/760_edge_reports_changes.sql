-- +goose Up
-- An edge reports a carrier or a route when its state changes, not every few seconds, so one old report says nothing any
-- more. What says that an edge still reports is its own carriers_reported_at, as for carriers since migration 735. The
-- function is that of migration 745 and the view that of 201 with this one condition replaced.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.endpoint_route_ready(wanted_route text, at timestamptz, every_holder boolean)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
BEGIN
 RETURN (SELECT coalesce(CASE WHEN every_holder THEN bool_and(x.observed_ready AND n.carriers_reported_at>at-interval '2 minutes')
  ELSE bool_or(x.observed_ready AND n.carriers_reported_at>at-interval '2 minutes') END,false)
 FROM paperboat.endpoint_edge_assignments x
 JOIN paperboat.endpoints e ON e.id=x.endpoint_id AND e.desired_state='active'
 JOIN paperboat.endpoint_routes er ON er.id=x.route_id
 JOIN paperboat.runtime_carrier_attachments ra ON ra.machine_id=e.agent_machine_id AND ra.edge_node_id=x.edge_node_id
  AND ra.edge_process_epoch=x.edge_process_epoch AND ra.session_id=x.carrier_session_id
 JOIN paperboat.control_tunnel_nodes n ON n.id=x.edge_node_id AND n.process_epoch=x.edge_process_epoch
 WHERE x.route_id=wanted_route AND x.desired='active' AND ra.expires_at>at AND ra.drain_until IS NULL AND (NOT every_holder OR ra.ready OR ra.ever_ready OR ra.attached_at>now()-interval '45 seconds')
  AND n.state='ready' AND n.ready AND n.roles @> ARRAY['edge']::text[]
  AND n.registry_expires_at>at AND n.last_heartbeat_at>at-interval '15 seconds' AND n.drain_deadline IS NULL
  AND CASE e.kind WHEN 'tunnel' THEN paperboat.node_route_eligible(n.id,e.account_id,er.tunnel_route_id)
   ELSE paperboat.node_preview_eligible(n.id,e.account_id,e.preview_lease_id) END);
END
$function$;
-- +goose StatementEnd
CREATE OR REPLACE VIEW paperboat.preview_routes AS
 SELECT p.id AS preview_id,
    p.account_id,
    x.route_id AS operation_id,
    p.owner_machine_id,
    p.owner_session_id,
    p.owner_machine_id AS host_id,
    COALESCE((ra.admission -> 'binding'::text) ->> 'tunnel_id'::text, ''::text)::text AS tunnel_id,
    COALESCE((ra.admission -> 'binding'::text) ->> 'connector_id'::text, ''::text)::text AS connector_id,
    ra.session_id AS connector_session_id,
    ra.worker_generation AS process_generation,
    COALESCE(((ra.admission -> 'binding'::text) ->> 'config_generation'::text)::bigint, 0::bigint)::bigint AS config_generation,
    x.route_id,
    r.revision AS route_generation,
    1::bigint AS lease_generation,
    COALESCE(ra.admission ->> 'config_content_hash'::text, ''::text)::text AS config_content_hash,
    x.edge_node_id,
    x.edge_process_epoch,
    x.generation AS attachment_generation,
    ra.public_identity_key AS machine_identity_public_key,
    COALESCE(ARRAY( SELECT jsonb_array_elements_text(ra.admission -> 'edge_endpoints'::text) AS jsonb_array_elements_text), '{}'::text[])::text[] AS edge_endpoints,
    COALESCE((ra.admission -> 'binding'::text) ->> 'edge_carrier_server_spki_sha256'::text, ''::text)::text AS edge_carrier_server_spki_sha256,
    COALESCE((ra.admission -> 'binding'::text) ->> 'edge_carrier_server_certificate_chain_pem'::text, ''::text)::text AS edge_carrier_server_certificate_chain_pem,
        CASE
            WHEN p.ready_at IS NOT NULL THEN 'ready'::text
            ELSE 'edge_ready'::text
        END AS state,
    true AS edge_ready,
    p.ready_at IS NOT NULL AS origin_ready,
    ra.expires_at,
    true AS endpoint
   FROM paperboat.endpoint_edge_assignments x
     JOIN paperboat.endpoint_routes r ON r.id = x.route_id
     JOIN paperboat.endpoints e ON e.id = x.endpoint_id AND e.kind = 'preview'::text AND e.desired_state = 'active'::text
     JOIN paperboat.preview_leases p ON p.id = e.preview_lease_id
     JOIN paperboat.runtime_carrier_attachments ra ON ra.machine_id = e.agent_machine_id AND ra.edge_node_id = x.edge_node_id AND ra.edge_process_epoch = x.edge_process_epoch AND ra.session_id = x.carrier_session_id
     JOIN paperboat.control_tunnel_nodes n ON n.id = x.edge_node_id AND n.process_epoch = x.edge_process_epoch AND n.last_heartbeat_at > (now() - '00:00:30'::interval)
  WHERE x.desired = 'active'::text AND x.observed_ready AND n.carriers_reported_at > (now() - '00:02:00'::interval) AND ra.expires_at > now() AND (EXISTS ( SELECT 1
           FROM paperboat.user_machines m
          WHERE m.id = e.agent_machine_id AND m.revoked_at IS NULL AND m.deleted_at IS NULL));

-- +goose Down
-- Forward only.
