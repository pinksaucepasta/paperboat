-- +goose Up
SET LOCAL lock_timeout = '5s';
-- A machine's own name (private access) belongs to the machine, also while a temporary tunnel serves it. The lease is
-- written before its tunnel, so it says here which one this is.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.reserve_managed_hostname() RETURNS trigger
LANGUAGE plpgsql SET search_path TO paperboat,pg_catalog AS $$
DECLARE host text; kind text; resource text; service_port integer := 0;
BEGIN
 IF TG_TABLE_NAME='tunnels' THEN
  host := substring(NEW.stable_endpoint from 9); kind := 'tunnel'; resource := NEW.id;
  IF EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=NEW.id AND l.owner_machine_id<>NEW.created_by_host_id) THEN
   RAISE EXCEPTION 'the owner of a tunnel lease is the machine of the tunnel' USING ERRCODE='23514';
  END IF;
  IF EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=NEW.id AND l.owner_session_kind='lazy_runtime') THEN
   SELECT 'machine',p.machine_id,substring(p.target_address from ':([0-9]+)$')::integer INTO kind,resource,service_port
   FROM lazy_access_policies p WHERE p.hostname=host AND p.machine_id=NEW.created_by_host_id AND p.account_id=NEW.account_id AND p.deleted_at IS NULL;
   IF NOT FOUND THEN RAISE EXCEPTION 'tunnel hostname has no exact lazy policy' USING ERRCODE='23514'; END IF;
  END IF;
 ELSIF TG_TABLE_NAME='lazy_access_policies' THEN
  host := NEW.hostname; kind := 'machine'; resource := NEW.machine_id;
  service_port := substring(NEW.target_address from ':([0-9]+)$')::integer;
 ELSE
  host := substring(NEW.endpoint from 9); kind := 'preview'; resource := NEW.id;
  IF NEW.owner_session_kind='lazy_runtime' THEN
   SELECT 'machine',p.machine_id,substring(p.target_address from ':([0-9]+)$')::integer INTO kind,resource,service_port
   FROM lazy_access_policies p WHERE p.hostname=host AND p.machine_id=NEW.owner_machine_id AND p.account_id=NEW.account_id AND p.target_address=NEW.target_address AND p.target_scheme=NEW.target_scheme AND p.deleted_at IS NULL;
   IF NOT FOUND THEN RAISE EXCEPTION 'preview hostname has no exact lazy policy' USING ERRCODE='23514'; END IF;
  END IF;
 END IF;
 PERFORM claim_managed_hostname(host,kind,resource,service_port);
 RETURN NEW;
END $$;
-- +goose StatementEnd

-- One row per tunnel that has a lease, with its one route's target: a temporary tunnel, or (converted) one just made lasting
-- whose temporary route still runs next to the lasting one.
CREATE VIEW paperboat.leased_tunnels AS
 SELECT t.id, t.name, t.stable_endpoint AS endpoint, t.account_id, t.owner_team_id, t.created_by_actor_id AS actor_id,
  l.owner_machine_id, l.owner_session_id, l.owner_session_kind,
  r.id AS tunnel_route_id, r.origin_scheme AS target_scheme, r.origin_address AS target_address, r.host_override AS host_header,
  t.access_mode, l.lease_deadline, t.expires_at AS user_deadline, l.last_renewed_at,
  l.allocation_state, l.edge_state, l.origin_state, l.ready_at,
  coalesce(l.end_reason, 'active')::text AS terminal_state, t.created_at, t.deleted_at AS stopped_at, t.generation,
  (l.converted_at IS NOT NULL)::boolean AS converted
 FROM paperboat.tunnel_leases l
 JOIN paperboat.tunnels t ON t.id = l.tunnel_id
 JOIN paperboat.tunnel_routes r ON r.id = 'rte_' || t.id || '_default';

-- A leased tunnel's route on each edge that says it serves it, while the lease runs. The route has the tunnel's id, so the agent knows what it
-- serves without asking. carrier_tunnel_id is the connection's own id, not the tunnel's.
CREATE VIEW paperboat.leased_tunnel_routes AS
 SELECT e.tunnel_id, e.account_id, l.owner_machine_id, l.owner_session_id, l.owner_machine_id AS host_id,
  COALESCE(ra.admission->'binding'->>'tunnel_id', '')::text AS carrier_tunnel_id,
  COALESCE(ra.admission->'binding'->>'connector_id', '')::text AS connector_id,
  ra.session_id AS connector_session_id, ra.worker_generation AS process_generation,
  COALESCE((ra.admission->'binding'->>'config_generation')::bigint, 0)::bigint AS config_generation,
  x.route_id, r.revision AS route_generation,
  COALESCE(ra.admission->>'config_content_hash', '')::text AS config_content_hash,
  x.edge_node_id, x.edge_process_epoch, x.generation AS attachment_generation, ra.public_identity_key AS machine_identity_public_key,
  COALESCE(ARRAY(SELECT jsonb_array_elements_text(ra.admission->'edge_endpoints')), '{}')::text[] AS edge_endpoints,
  COALESCE(ra.admission->'binding'->>'edge_carrier_server_spki_sha256', '')::text AS edge_carrier_server_spki_sha256,
  COALESCE(ra.admission->'binding'->>'edge_carrier_server_certificate_chain_pem', '')::text AS edge_carrier_server_certificate_chain_pem,
  (l.ready_at IS NOT NULL)::boolean AS origin_ready,
  LEAST(ra.expires_at, now() + interval '10 minutes')::timestamptz AS expires_at
 FROM paperboat.endpoint_edge_assignments x
 JOIN paperboat.endpoint_routes r ON r.id = x.route_id
 JOIN paperboat.endpoints e ON e.id = x.endpoint_id AND e.kind = 'lease' AND e.desired_state = 'active'
 JOIN paperboat.tunnel_leases l ON l.tunnel_id = e.tunnel_id AND l.end_reason IS NULL AND l.lease_deadline > now()
  AND (l.serves_until IS NULL OR l.serves_until > now())
 JOIN paperboat.runtime_carrier_attachments ra ON ra.machine_id = e.agent_machine_id AND ra.edge_node_id = x.edge_node_id
  AND ra.edge_process_epoch = x.edge_process_epoch AND ra.session_id = x.carrier_session_id
 JOIN paperboat.control_tunnel_nodes n ON n.id = x.edge_node_id AND n.process_epoch = x.edge_process_epoch AND n.last_heartbeat_at > now() - interval '30 seconds'
 WHERE x.desired = 'active' AND x.observed_ready AND n.carriers_reported_at > now() - interval '2 minutes' AND ra.expires_at > now()
  AND EXISTS(SELECT 1 FROM paperboat.user_machines m WHERE m.id = e.agent_machine_id AND m.revoked_at IS NULL AND m.deleted_at IS NULL);

-- The edges a tunnel route's certificate goes to: once each, by the lasting route where an edge serves both.
CREATE OR REPLACE VIEW paperboat.tunnel_route_ready_edges_v1 AS
 SELECT e.account_id, e.tunnel_id, er.tunnel_route_id AS route_id, ea.edge_node_id, ea.edge_process_epoch, ea.generation AS assignment_generation
 FROM paperboat.endpoint_edge_assignments ea
 JOIN paperboat.endpoint_routes er ON er.id = ea.route_id
 JOIN paperboat.endpoints e ON e.id = er.endpoint_id
 WHERE e.kind = 'tunnel' AND e.desired_state = 'active' AND ea.desired = 'active' AND ea.observed_ready
UNION ALL
 SELECT e.account_id, e.tunnel_id, 'rte_' || e.tunnel_id || '_default', ea.edge_node_id, ea.edge_process_epoch, ea.generation
 FROM paperboat.endpoint_edge_assignments ea
 JOIN paperboat.endpoints e ON e.id = ea.endpoint_id
 JOIN paperboat.tunnel_leases l ON l.tunnel_id = e.tunnel_id AND l.end_reason IS NULL AND l.lease_deadline > now()
 WHERE e.kind = 'lease' AND e.desired_state = 'active' AND ea.desired = 'active' AND ea.observed_ready
  AND NOT EXISTS(SELECT 1 FROM paperboat.endpoint_edge_assignments lasting WHERE lasting.route_id = 'rte_' || e.tunnel_id || '_default'
   AND lasting.edge_node_id = ea.edge_node_id AND lasting.desired = 'active' AND lasting.observed_ready);

-- An inspector credential names the generation of the tunnel's route, which a rename or a report of the machine leaves alone.
CREATE OR REPLACE VIEW paperboat.inspector_native_admissions AS
 SELECT i.credential_id,
    i.account_id,
    i.owner_account_id,
    i.native_cli_session_id,
    i.native_machine_id,
    i.expires_at
   FROM ((((paperboat.inspector_credentials i
     JOIN paperboat.cli_client_sessions c ON (((c.id = i.native_cli_session_id) AND (c.user_id = i.account_id) AND (c.state = 'active'::text) AND (c.revoked_at IS NULL))))
     JOIN paperboat.user_machines m ON (((m.id = i.native_machine_id) AND (m.user_id = i.owner_account_id) AND (m.installation_generation = i.native_machine_generation) AND (m.deleted_at IS NULL) AND (m.revoked_at IS NULL))))
     JOIN paperboat.users actor ON (((actor.id = i.account_id) AND (actor.status = 'active'::text))))
     JOIN paperboat.users owner ON (((owner.id = i.owner_account_id) AND (owner.status = 'active'::text))))
  WHERE ((i.revoked_at IS NULL) AND (((i.team_id IS NULL) AND (i.account_id = i.owner_account_id)) OR (EXISTS ( SELECT 1
           FROM (((paperboat.teams t
             JOIN paperboat.team_members tm ON (((tm.team_id = t.team_id) AND (tm.account_id = i.account_id))))
             JOIN paperboat.team_resource_bindings b ON (((b.team_id = t.team_id) AND (b.resource_kind = i.resource_kind) AND (b.resource_id = i.resource_id))))
             JOIN paperboat.workspace_policies w ON ((w.team_id = t.team_id)))
          WHERE ((t.team_id = i.team_id) AND (t.deleted_at IS NULL) AND (t.generation = i.team_generation) AND tm.active AND (tm.membership_generation = i.membership_generation) AND b.active AND (b.owner_account = i.owner_account_id) AND (b.generation = i.binding_generation) AND (w.version = i.grant_generation) AND paperboat.workspace_policy_resource_allowed(i.account_id, t.team_id, i.resource_kind, i.resource_id, i.action))))) AND ((i.resource_kind = 'tunnel'::text) AND (EXISTS ( SELECT 1
           FROM (paperboat.tunnels t
             JOIN paperboat.tunnel_routes r ON ((r.tunnel_id = t.id)))
          WHERE ((t.id = i.resource_id) AND (t.account_id = i.owner_account_id) AND (t.desired_state = 'active'::text) AND (t.deleted_at IS NULL) AND ((t.expires_at IS NULL) OR (t.expires_at > now())) AND (r.id = i.route_id) AND (r.generation = i.route_generation) AND (r.generation = i.target_generation) AND (r.generation = i.resource_generation) AND (r.desired_state = 'active'::text) AND (r.deleted_at IS NULL) AND (t.created_by_host_id = i.native_machine_id)
           AND (NOT EXISTS ( SELECT 1 FROM paperboat.tunnel_leases l WHERE l.tunnel_id = t.id AND l.converted_at IS NULL AND (l.end_reason IS NOT NULL OR l.lease_deadline <= now()))))))));

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.peer_network_inspector_admissions(
 wanted_endpoint text, wanted_account text, at_time timestamptz, admitted text[])
 RETURNS TABLE(credential_id text, native_cli_session_id text, native_machine_id text,
 account_id text, owner_account_id text, expires_at timestamptz)
 LANGUAGE plpgsql STABLE
 SET plan_cache_mode TO 'force_generic_plan'
 SET join_collapse_limit TO 1
AS $function$
BEGIN
 RETURN QUERY
 SELECT i.credential_id,i.native_cli_session_id,i.native_machine_id,
        i.account_id,i.owner_account_id,
        least(i.expires_at,
          (SELECT l.lease_deadline FROM paperboat.tunnel_leases l WHERE l.tunnel_id=c.resource_id AND l.converted_at IS NULL),
          (SELECT t.expires_at FROM paperboat.tunnels t WHERE t.id=c.resource_id))
 FROM paperboat.inspector_native_admissions i
 JOIN paperboat.inspector_credentials c ON c.credential_id=i.credential_id
 WHERE ((i.native_cli_session_id=wanted_endpoint AND i.account_id=wanted_account)
     OR (i.native_machine_id=wanted_endpoint AND i.owner_account_id=wanted_account))
 AND (i.expires_at>at_time OR i.credential_id=ANY(admitted))
 ORDER BY (i.credential_id=ANY(admitted)) DESC,i.credential_id LIMIT 257;
END
$function$;
-- +goose StatementEnd

-- A leased route may be served by the same edges as the tunnel's lasting one.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.endpoint_route_ready(wanted_route text, at timestamp with time zone, every_holder boolean) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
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
   WHEN 'lease' THEN paperboat.node_route_eligible(n.id,e.account_id,'rte_'||e.tunnel_id||'_default')
   ELSE paperboat.node_preview_eligible(n.id,e.account_id,e.preview_lease_id) END);
END
$$;
-- +goose StatementEnd

-- The managed address of a leased tunnel is not served by every live edge yet.
-- +goose StatementBegin
CREATE FUNCTION paperboat.leased_tunnel_pending(wanted_tunnel text) RETURNS boolean
LANGUAGE plpgsql STABLE SET plan_cache_mode TO 'force_generic_plan' AS $$
DECLARE tunnel_account text; tunnel_team text;
BEGIN
 SELECT account_id,owner_team_id INTO tunnel_account,tunnel_team FROM paperboat.tunnels WHERE id=wanted_tunnel;
 IF NOT FOUND THEN
  RETURN false;
 END IF;
 RETURN paperboat.workspace_edge_mode(tunnel_account,tunnel_team)='managed-only' AND (
 NOT EXISTS (SELECT 1 FROM paperboat.leased_tunnel_routes a WHERE a.tunnel_id=wanted_tunnel AND a.origin_ready)
 OR NOT EXISTS (SELECT 1 FROM paperboat.endpoints e JOIN paperboat.endpoint_routes er ON er.endpoint_id=e.id
  WHERE e.tunnel_id=wanted_tunnel AND e.kind='lease' AND paperboat.endpoint_route_ready(er.id,now(),true)));
END $$;
-- +goose StatementEnd

-- A leased tunnel's route on the new node ends its handoff too.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.selfhost_handoff_node_held(wanted_kind text, wanted_resource text, wanted_route text, wanted_node text, wanted_account text, wanted_team text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM paperboat.selfhost_placement_handoffs h JOIN paperboat.control_tunnel_nodes n ON n.id=h.from_node_id
 JOIN paperboat.selfhost_placements placement ON placement.resource_kind=h.resource_kind AND placement.resource_id=h.resource_id
 JOIN paperboat.selfhost_installations target ON target.id=placement.installation_id
 WHERE h.resource_kind=wanted_kind AND h.resource_id=wanted_resource AND h.from_node_id=wanted_node AND h.until>now() AND h.until=n.drain_deadline AND target.node_id<>wanted_node
 AND paperboat.node_workspace_edge_eligible(n.id,wanted_account,wanted_team)
 AND n.state='draining' AND n.drain_deadline>now() AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.registry_expires_at>now()
 AND n.roles @> ARRAY['edge']::text[] AND n.transports @> ARRAY['http2','http3']::text[]
 AND n.public_ingress_verified_at IS NOT NULL AND(n.public_ingress_ipv4 IS NOT NULL OR n.public_ingress_ipv6 IS NOT NULL)
 -- The new placement serving this route on its node ends the handoff; a handoff belongs to the
 -- drain that recorded it (until = that drain's deadline).
 AND NOT (wanted_kind='tunnel' AND EXISTS(SELECT 1 FROM paperboat.endpoint_edge_assignments x JOIN paperboat.endpoints e ON e.id=x.endpoint_id JOIN paperboat.endpoint_routes er ON er.id=x.route_id AND er.endpoint_id=e.id WHERE e.tunnel_id=wanted_resource AND (er.tunnel_route_id=wanted_route OR (e.kind='lease' AND wanted_route IN (wanted_resource,'rte_'||wanted_resource||'_default'))) AND x.edge_node_id=target.node_id AND x.desired='active' AND x.observed_ready))
 AND NOT (wanted_kind='preview' AND EXISTS(SELECT 1 FROM paperboat.preview_routes a WHERE a.preview_id=wanted_resource AND a.edge_node_id=target.node_id AND a.state='ready' AND a.edge_ready))));
END
$$;
-- +goose StatementEnd

-- Traffic of a leased route is the tunnel's traffic, whichever revision of the route carried it.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.record_edge_bandwidth(p_operation text, p_workspace text, p_actor text, p_node text, p_route text, p_revision bigint, p_direction text, p_bytes bigint, p_start timestamp with time zone, p_end timestamp with time zone) RETURNS void
    LANGUAGE plpgsql
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 PERFORM paperboat.record_bandwidth('edge:'||p_operation,r.workspace,
 CASE WHEN r.preview_id IS NOT NULL THEN 'preview' WHEN r.tunnel_id IS NOT NULL THEN 'tunnel' ELSE 'route' END,
 coalesce(r.preview_id,r.tunnel_id,p_route),coalesce(r.name,p_route),'',coalesce(m.id,''),coalesce(m.alias,''),
 'edge',CASE WHEN i.scope_kind IN ('account','team') THEN 'self_hosted' WHEN n.id IS NOT NULL THEN 'managed' ELSE 'unknown' END,
 p_node,coalesce(i.name,p_node),CASE WHEN p_direction='ingress' THEN p_bytes ELSE 0 END,CASE WHEN p_direction='egress' THEN p_bytes ELSE 0 END,p_start,p_end,p_actor)
 FROM (SELECT p.id preview_id,t.id tunnel_id,CASE WHEN p.id IS NOT NULL THEN p.endpoint ELSE t.name END AS name,coalesce(p.owner_machine_id,t.created_by_host_id) machine_id,
   coalesce(p_workspace,CASE WHEN p.id IS NOT NULL THEN coalesce('team:'||p.owner_team_id,'personal:'||p.account_id) WHEN t.id IS NOT NULL THEN coalesce('team:'||t.owner_team_id,'personal:'||t.account_id) END) workspace
  FROM (SELECT 1) one
  LEFT JOIN LATERAL (SELECT e.preview_lease_id AS preview_id FROM paperboat.endpoint_routes er JOIN paperboat.endpoints e ON e.id=er.endpoint_id AND e.kind='preview' WHERE er.id=p_route AND er.revision=p_revision LIMIT 1) pa ON true
  LEFT JOIN paperboat.preview_leases p ON p.id=pa.preview_id
  LEFT JOIN paperboat.tunnel_routes tr ON tr.id=p_route
  LEFT JOIN LATERAL (SELECT e.tunnel_id FROM paperboat.endpoint_routes er JOIN paperboat.endpoints e ON e.id=er.endpoint_id AND e.kind='lease' WHERE er.id=p_route) leased ON true
  LEFT JOIN paperboat.tunnels t ON t.id=coalesce(tr.tunnel_id,leased.tunnel_id) AND p.id IS NULL) r
 LEFT JOIN paperboat.user_machines m ON m.id=r.machine_id
 LEFT JOIN paperboat.selfhost_installations i ON i.node_id=p_node
 LEFT JOIN paperboat.control_tunnel_nodes n ON n.id=p_node
 WHERE r.workspace IS NOT NULL;
END $$;
-- +goose StatementEnd

-- Who may manage a tunnel. New here: with hosting switched off on their machine, its owner still sees and stops the temporary
-- tunnels on it (private access runs its own there); a lasting one stays hidden until hosting is on again.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_tunnel_management_decision(actor text, team text, tunnel_id text, tunnel_account text, tunnel_team text, access_mode text, host_user text, host_team text, host_capabilities text[], host_manage boolean)
 RETURNS boolean
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 SELECT (CASE WHEN team IS NULL THEN tunnel_team IS NULL AND tunnel_account=actor AND host_team IS NULL AND host_user=actor
   AND (host_capabilities @> ARRAY['tunnel_host']::text[] OR EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=$3 AND l.converted_at IS NULL))
  ELSE (host_capabilities @> ARRAY['tunnel_host']::text[] OR (tunnel_account=actor AND host_user=actor AND host_team IS NULL))
   AND (access_mode IN ('private','team') OR (tunnel_account=actor AND host_user=actor AND host_team IS NULL))
   AND (tunnel_team=team OR (tunnel_team IS NULL AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id=team
    AND b.resource_kind='tunnel' AND b.resource_id=$3 AND b.owner_account=tunnel_account AND b.active))) END)
  AND (team IS NULL OR coalesce(host_manage, false));
$function$;
CREATE OR REPLACE FUNCTION paperboat.tunnel_management_decision(actor text, tunnel_id text, tunnel_account text, tunnel_team text, access_mode text, deleted boolean, host_user text, host_team text, host_capabilities text[], team_host_manage boolean, host_manage boolean)
 RETURNS boolean
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 SELECT (tunnel_team IS NOT NULL AND workspace_tunnel_management_decision(actor, tunnel_team, $2, tunnel_account, tunnel_team,
   access_mode, host_user, host_team, host_capabilities, team_host_manage))
  OR (tunnel_team IS NULL AND ((tunnel_account=actor AND host_team IS NULL AND host_user=actor
    AND (host_capabilities @> ARRAY['tunnel_host']::text[] OR EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=$2 AND l.converted_at IS NULL)))
   OR (access_mode IN ('private','team') AND NOT deleted AND host_capabilities @> ARRAY['tunnel_host']::text[]
    AND coalesce(host_manage, false))));
$function$;
-- +goose StatementEnd

-- One page of the tunnels an account may manage, temporary ones too. '' lists those that exist now, 'all' also the ended
-- temporary ones (kept for the history).
-- +goose StatementBegin
CREATE FUNCTION paperboat.listed_tunnel_ids(actor text, workspace_set boolean, workspace_team text, q text, state text, lifetime text,
    owner text, machine text, after_created_at timestamptz, after_id text, row_limit integer) RETURNS SETOF text
LANGUAGE plpgsql STABLE SET search_path TO 'paperboat','pg_catalog' SET plan_cache_mode TO 'force_custom_plan' AS $$
#variable_conflict use_column
BEGIN
 -- Without a team only the account's own machines count (hosts below): no tunnel on one of them, no list.
 IF NOT EXISTS(SELECT 1 FROM team_members AS tm WHERE tm.account_id = actor AND tm.active)
  AND NOT EXISTS(SELECT 1 FROM user_machines AS m JOIN tunnels AS t ON t.created_by_host_id = m.id
   WHERE m.user_id = actor AND (listed_tunnel_ids.state IN ('all','ended','stopped','expired','owner_disconnected','deleted') OR t.deleted_at IS NULL)) THEN
  RETURN;
 END IF;
 RETURN QUERY
 WITH rules AS (
   -- The allow rules for tunnel_manage in the account's teams whose subject may be the account (any role: a superset).
   SELECT tm.team_id, r.policy_id, r.target_kind, r.target_id FROM team_members AS tm
   JOIN workspace_policies AS p ON p.team_id = tm.team_id
   JOIN workspace_policy_rules AS r ON r.policy_id = p.id AND r.action = 'tunnel_manage' AND NOT r.deny
   WHERE tm.account_id = actor AND tm.active
     AND (r.subject_kind IN ('all', 'role') OR (r.subject_kind = 'account' AND r.subject_id = actor)
       OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups AS g
         WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id AND g.account_id = actor)))
 ), targets AS (
   SELECT r.team_id, r.target_id AS machine_id FROM rules AS r WHERE r.target_kind = 'machine'
   UNION
   SELECT r.team_id, tg.machine_id FROM rules AS r
   JOIN workspace_policy_tags AS tg ON tg.policy_id = r.policy_id AND tg.tag = r.target_id WHERE r.target_kind = 'tag'
 ), hosts AS (
   SELECT m.id FROM user_machines AS m WHERE m.user_id = actor AND m.owner_team_id IS NULL
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN targets AS t ON t.team_id = b.team_id AND t.machine_id = b.resource_id
   WHERE b.resource_kind = 'machine' AND b.active
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN rules AS r ON r.team_id = b.team_id AND r.target_kind = 'all_machines'
   WHERE b.resource_kind = 'machine' AND b.active
 ), candidates AS MATERIALIZED (
  SELECT t.* FROM tunnels AS t LEFT JOIN tunnel_leases AS l ON l.tunnel_id = t.id AND l.converted_at IS NULL
  WHERE t.created_by_host_id IN (SELECT hosts.id FROM hosts)
    AND (t.account_id = actor OR t.access_mode IN ('private', 'team'))
    AND (q='' OR position(lower(q) in lower(t.id||' '||t.name||' '||t.stable_endpoint||' '||t.created_by_host_id))>0)
    AND (lifetime='' OR (lifetime='temporary') = (l.tunnel_id IS NOT NULL))
    -- The states of a live tunnel, as a condition its index answers: the CASE below hides deleted_at from the planner.
    AND (state IN ('all','ended','stopped','expired','owner_disconnected','deleted') OR t.deleted_at IS NULL)
    AND CASE state
     WHEN '' THEN true
     WHEN 'all' THEN t.deleted_at IS NULL OR l.tunnel_id IS NOT NULL
     WHEN 'live' THEN t.desired_state='active' AND (t.expires_at IS NULL OR t.expires_at>now())
     WHEN 'expired' THEN l.end_reason='expired' OR (t.desired_state='active' AND t.expires_at<=now())
     WHEN 'ended' THEN l.end_reason IS NOT NULL
     WHEN 'stopped' THEN l.end_reason IN ('stopped','failed')
     WHEN 'owner_disconnected' THEN l.end_reason='owner_lost'
     WHEN 'allocating' THEN l.allocation_state<>'ready'
     WHEN 'connecting' THEN l.allocation_state='ready' AND (l.edge_state<>'ready' OR l.origin_state<>'ready')
     WHEN 'ready' THEN l.allocation_state='ready' AND l.edge_state='ready' AND l.origin_state='ready'
     WHEN 'deleted' THEN t.deleted_at IS NOT NULL AND l.tunnel_id IS NULL
     ELSE t.desired_state=state END
    AND (owner='' OR (owner='mine' AND t.account_id=actor) OR (owner='shared' AND t.account_id<>actor) OR t.account_id=owner)
    AND (machine='' OR t.created_by_host_id=machine)
    AND (after_created_at IS NULL OR (t.created_at, t.id) < (after_created_at, after_id))
 ), used AS MATERIALIZED (
  SELECT m.* FROM user_machines AS m WHERE m.deleted_at IS NULL AND m.id IN (SELECT t.created_by_host_id FROM candidates AS t)
 ), host_rights AS MATERIALIZED (
  SELECT m.id, machine_capability_allowed(actor, m.id, 'tunnel_manage') AS manage FROM used AS m
 ), team_rights AS MATERIALIZED (
  SELECT m.id, t.team_id, workspace_publisher_host_capability_allowed(actor, t.team_id, m.id, 'tunnel_manage') AS manage
  FROM used AS m CROSS JOIN (SELECT c.owner_team_id AS team_id FROM candidates AS c WHERE c.owner_team_id IS NOT NULL
   UNION SELECT workspace_team WHERE workspace_team IS NOT NULL) AS t
 )
 -- Newest first, decided one row at a time until the page is full (OFFSET 0 keeps the order below the filter);
 -- the permission checks run only for the rows that get that far.
 SELECT x.id FROM (
  SELECT t.id, t.account_id, t.owner_team_id, t.access_mode, t.deleted_at IS NOT NULL AS deleted, m.id AS host_id,
   m.user_id AS host_user, m.owner_team_id AS host_team, m.configured_capabilities AS host_capabilities,
   h.manage AS host_manage, own.manage AS own_team_manage, ws.manage AS ws_team_manage
  FROM candidates AS t JOIN used AS m ON m.id = t.created_by_host_id
   LEFT JOIN host_rights AS h ON h.id = m.id
   LEFT JOIN team_rights AS own ON own.id = m.id AND own.team_id = t.owner_team_id
   LEFT JOIN team_rights AS ws ON ws.id = m.id AND ws.team_id = workspace_team
  ORDER BY t.created_at DESC, t.id DESC OFFSET 0
 ) AS x
 WHERE tunnel_management_decision(actor, x.id, x.account_id, x.owner_team_id, x.access_mode, x.deleted, x.host_user,
   x.host_team, x.host_capabilities, x.own_team_manage, x.host_manage)
  AND (NOT workspace_set OR workspace_tunnel_management_decision(actor, workspace_team, x.id, x.account_id, x.owner_team_id,
   x.access_mode, x.host_user, x.host_team, x.host_capabilities, x.ws_team_manage))
 LIMIT row_limit;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
SELECT 1;
