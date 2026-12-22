-- +goose Up
-- The functions the hot paths still ran as SQL functions (runtime observation, carrier attachment, the edges' ingress pull,
-- access checks). A SQL function holding a sublink is not inlined, and PostgreSQL 17 parses and plans it, and every SQL
-- function nested in it, again for each calling statement: 170-1,090 us a call. PL/pgSQL with a generic plan keeps the plan
-- for the session (the pattern of migrations 296, 553 and 554). Bodies, volatility and results are unchanged;
-- use_column resolves a name that is both an argument and a column the way a SQL function does.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_capability_allowed(actor text, machine text, capability text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT capability=ANY(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage','private_access']) AND (
  (EXISTS(SELECT 1 FROM user_machines WHERE id=machine AND user_id=actor AND owner_team_id IS NULL AND revoked_at IS NULL AND deleted_at IS NULL)
   -- the owner's personal policy is the home policy: no deny rule for the action there, no deny lookup (lists call this per row)
   AND NOT (EXISTS(SELECT 1 FROM workspace_policies w JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action = capability AND r.deny
     WHERE w.owner_account = actor) AND machine_policy_denies(actor, machine, capability)))
  OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=machine AND team_machine_capability_allowed(actor,b.team_id,machine,capability))
 ));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_management_allowed(actor text, machine text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM user_machines m WHERE m.id=machine AND m.deleted_at IS NULL AND (
  (m.owner_team_id IS NULL AND m.user_id=actor) OR EXISTS(SELECT 1 FROM teams t JOIN team_members member USING(team_id) WHERE t.team_id=m.owner_team_id AND t.deleted_at IS NULL AND member.account_id=actor AND member.active AND (t.owner_account=actor OR member.role='admin'))
 )));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_policy_denies(actor text, machine text, capability text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT coalesce(range_agg(r.ports) @> int4range(1, 65536), false)
  FROM user_machines m
  -- two indexed lookups (workspace_policies_owner / team_id), not one CASE join no index serves
  JOIN LATERAL (SELECT w.id FROM workspace_policies w WHERE m.owner_team_id IS NULL AND w.owner_account = m.user_id
   UNION ALL SELECT w.id FROM workspace_policies w WHERE w.team_id = m.owner_team_id) p ON true
  JOIN workspace_policy_rules r ON r.policy_id = p.id AND r.action = capability AND r.deny
  WHERE m.id = machine
   AND (r.subject_kind = 'all' OR (m.owner_team_id IS NULL AND actor = m.user_id AND ((r.subject_kind = 'role' AND r.subject_id IN ('owner', 'admin', 'member'))
     OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = p.id AND g.group_name = r.subject_id AND g.account_id = actor)))))
   AND (r.target_kind = 'all_machines'
     OR (r.target_kind = 'machine' AND r.target_id = m.id)
     OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = m.id))));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_policy_denies_port(actor text, machine text, capability text, port integer)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT coalesce(bool_or(r.ports @> port), false)
  FROM user_machines m
  -- two indexed lookups (workspace_policies_owner / team_id), not one CASE join no index serves
  JOIN LATERAL (SELECT w.id FROM workspace_policies w WHERE m.owner_team_id IS NULL AND w.owner_account = m.user_id
   UNION ALL SELECT w.id FROM workspace_policies w WHERE w.team_id = m.owner_team_id) p ON true
  JOIN workspace_policy_rules r ON r.policy_id = p.id AND r.action = capability AND r.deny
  WHERE m.id = machine
   AND (r.subject_kind = 'all' OR (m.owner_team_id IS NULL AND actor = m.user_id AND ((r.subject_kind = 'role' AND r.subject_id IN ('owner', 'admin', 'member'))
     OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = p.id AND g.group_name = r.subject_id AND g.account_id = actor)))))
   AND (r.target_kind = 'all_machines'
     OR (r.target_kind = 'machine' AND r.target_id = m.id)
     OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = m.id))));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.node_pool_eligible(wanted_node text, wanted_account text, wanted_capability text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT CASE WHEN wanted_capability='tunnel' THEN paperboat.node_workspace_edge_eligible(wanted_node,wanted_account,NULL)
 WHEN wanted_capability='relay' THEN EXISTS(SELECT 1 FROM paperboat.control_tunnel_nodes n
 LEFT JOIN paperboat.selfhost_installations i ON i.node_id=n.id
 LEFT JOIN paperboat.managed_node_authority m ON m.node_id=n.id
 LEFT JOIN paperboat.operator_regions r ON r.id=m.region_id
 LEFT JOIN paperboat.selfhost_pool_policies p ON p.scope_kind='account' AND p.scope_id=wanted_account AND p.capability='relay'
 WHERE n.id=wanted_node AND (
 ((i.id IS NULL OR(i.scope_kind='global' AND i.state='active' AND i.claim_complete AND octet_length(n.tls_spki_sha256)=32)) AND(m.node_id IS NULL OR(m.retired_at IS NULL AND r.enabled)) AND coalesce(p.mode,'mixed')='mixed' AND(n.allowed_account_ids IS NULL OR wanted_account=ANY(n.allowed_account_ids))) OR
 (i.scope_kind<>'global' AND i.state='active' AND i.claim_complete AND octet_length(n.tls_spki_sha256)=32 AND i.capability='relay' AND paperboat.selfhost_scope_visible(i.scope_kind,i.scope_id,wanted_account) AND(p.scope_id IS NULL OR i.id=ANY(p.installation_ids))))) ELSE false END);
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.node_preview_eligible(wanted_node text, wanted_account text, wanted_preview text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM paperboat.preview_leases p JOIN paperboat.control_tunnel_nodes ingress ON ingress.id=wanted_node WHERE p.id=wanted_preview AND p.account_id=wanted_account
 AND paperboat.node_workspace_edge_eligible(wanted_node,wanted_account,p.owner_team_id)
 AND(NOT EXISTS(SELECT 1 FROM paperboat.selfhost_placements WHERE resource_kind='preview' AND resource_id=p.id) OR EXISTS(SELECT 1 FROM paperboat.selfhost_placements placement JOIN paperboat.selfhost_installations i ON i.id=placement.installation_id WHERE placement.resource_kind='preview' AND placement.resource_id=p.id AND i.node_id=wanted_node))
 AND(paperboat.workspace_edge_mode(wanted_account,p.owner_team_id)='managed-only' OR ((wanted_node IN(SELECT node_id FROM paperboat.publication_edge_nodes('preview',p.id)) OR paperboat.publication_edge_node_draining_held('preview',p.id,wanted_node)) AND EXISTS(SELECT 1 FROM paperboat.preview_domains d WHERE d.preview_id=p.id AND d.account_id=wanted_account AND d.deleted_at IS NULL AND paperboat.workspace_domain_verified(d.workspace_domain_id) AND d.conflict_state='clear' AND paperboat.selfhost_publication_hostname_allowed(d.hostname) AND (ingress.public_ingress_ipv4 IS NOT NULL OR ingress.public_ingress_ipv6 IS NOT NULL) AND (ingress.public_ingress_ipv4 IS NULL OR EXISTS(SELECT 1 FROM jsonb_array_elements(d.expected_records) record WHERE record->>'type'='A' AND record->>'value'=host(ingress.public_ingress_ipv4))) AND (ingress.public_ingress_ipv6 IS NULL OR EXISTS(SELECT 1 FROM jsonb_array_elements(d.expected_records) record WHERE record->>'type'='AAAA' AND record->>'value'=host(ingress.public_ingress_ipv6))))))) OR paperboat.selfhost_preview_handoff_held(wanted_node,wanted_account,wanted_preview));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.preview_management_allowed(actor text, preview text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM preview_leases p JOIN user_machines m ON m.id=p.owner_machine_id WHERE m.deleted_at IS NULL AND p.id=preview
  AND preview_management_decision(actor, p.id, p.account_id, p.owner_team_id, p.access_mode, m.user_id, m.owner_team_id, m.configured_capabilities,
   CASE WHEN p.owner_team_id IS NOT NULL THEN workspace_publisher_host_capability_allowed(actor, p.owner_team_id, m.id, 'preview_manage') END,
   CASE WHEN p.owner_team_id IS NULL AND p.access_mode IN ('private','team') THEN machine_capability_allowed(actor, m.id, 'preview_manage') END)));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.team_machine_capability_allowed(actor text, team text, machine text, capability text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT capability=ANY(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage','private_access'])
  AND team_machine_bound_for(actor, team, machine)
  AND NOT isempty(workspace_policy_ports(actor, team, machine, capability)));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_edge_set_allows(wanted_node text, wanted_account text, wanted_team text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT NOT EXISTS (SELECT 1 FROM paperboat.workspace_edge_sets s
    WHERE s.scope_kind = CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END
      AND s.scope_id = coalesce(wanted_team, wanted_account) AND cardinality(s.regions) > 0)
  OR EXISTS (SELECT 1 FROM paperboat.workspace_edge_sets s JOIN paperboat.control_tunnel_nodes n ON n.id = wanted_node
    WHERE s.scope_kind = CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END
      AND s.scope_id = coalesce(wanted_team, wanted_account) AND n.region = ANY (s.regions)));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_navigation_gated(wanted_kind text, wanted_id text, wanted_account text, wanted_team text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT wanted_team IS NULL
  -- Only Paperboat-managed edges: a publication placed on the owner's own self-hosted edge is exempt on any plan.
  AND NOT EXISTS(SELECT 1 FROM paperboat.selfhost_placements sp WHERE sp.resource_kind=wanted_kind AND sp.resource_id=wanted_id)
  AND coalesce((SELECT w.product_code FROM paperboat.billing_workspaces w
   WHERE w.user_id=wanted_account AND w.team_id IS NULL AND paperboat.billing_workspace_paid_until(w)>now()),'') NOT LIKE 'pro-%'
  AND NOT EXISTS(SELECT 1 FROM paperboat.billing_workspace_grants g WHERE g.workspace_id='personal:'||wanted_account
   AND g.kind='public_browser' AND g.revoked_at IS NULL AND (g.ends_at IS NULL OR g.ends_at>now()))
  AND paperboat.workspace_edge_mode(wanted_account,NULL) IS DISTINCT FROM 'self-hosted-only');
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machines_audience_accounts(wanted text[])
 RETURNS text[]
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT coalesce(array_agg(DISTINCT audience.account_id), '{}'::text[]) FROM (
  SELECT own.user_id AS account_id FROM paperboat.user_machines own WHERE own.id = ANY (wanted) AND own.owner_team_id IS NULL
  UNION
  SELECT member.account_id FROM paperboat.user_machines own
   JOIN paperboat.team_members member ON member.team_id = own.owner_team_id AND member.active
   WHERE own.id = ANY (wanted) AND own.owner_team_id IS NOT NULL
  UNION
  SELECT allowed.account_id FROM paperboat.team_resource_bindings b
   CROSS JOIN LATERAL paperboat.workspace_policy_audience(b.team_id, b.resource_id) AS allowed(account_id)
   WHERE b.resource_kind = 'machine' AND b.resource_id = ANY (wanted) AND b.active
 ) audience);
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.selfhost_handoff_node_held(wanted_kind text, wanted_resource text, wanted_route text, wanted_node text, wanted_account text, wanted_team text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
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
 -- The new placement serving this route (tunnel) or preview on its node ends the handoff; a handoff belongs to the
 -- drain that recorded it (until = that drain's deadline).
 AND NOT (wanted_kind='tunnel' AND EXISTS(SELECT 1 FROM paperboat.endpoint_edge_assignments x JOIN paperboat.endpoints e ON e.id=x.endpoint_id JOIN paperboat.endpoint_routes er ON er.id=x.route_id AND er.endpoint_id=e.id WHERE e.tunnel_id=wanted_resource AND er.tunnel_route_id=wanted_route AND x.edge_node_id=target.node_id AND x.desired='active' AND x.observed_ready))
 AND NOT (wanted_kind='preview' AND EXISTS(SELECT 1 FROM paperboat.preview_routes a WHERE a.preview_id=wanted_resource AND a.edge_node_id=target.node_id AND a.state='ready' AND a.edge_ready))));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.selfhost_preview_handoff_held(wanted_node text, wanted_account text, wanted_preview text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM paperboat.preview_leases p WHERE p.id=wanted_preview AND p.account_id=wanted_account
 AND paperboat.selfhost_handoff_node_held('preview',p.id,NULL,wanted_node,wanted_account,p.owner_team_id)
 AND EXISTS(SELECT 1 FROM paperboat.preview_domains d WHERE d.preview_id=p.id AND d.account_id=wanted_account AND d.deleted_at IS NULL AND paperboat.workspace_domain_verified(d.workspace_domain_id) AND d.conflict_state='clear' AND paperboat.selfhost_publication_hostname_allowed(d.hostname))));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.team_machine_bound_for(actor text, team text, machine text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT team_paid_entitled(team) AND EXISTS (
  SELECT 1 FROM teams t JOIN team_members member USING(team_id)
  JOIN team_resource_bindings b USING(team_id)
  JOIN user_machines m ON m.id=b.resource_id
  WHERE t.team_id=team AND t.deleted_at IS NULL AND member.account_id=actor AND member.active
   AND b.resource_kind='machine' AND b.active AND m.id=machine AND m.revoked_at IS NULL AND m.deleted_at IS NULL
   AND ((m.owner_team_id IS NULL AND b.owner_account=m.user_id) OR m.owner_team_id=t.team_id))
  AND team_member_sso_ok(team, actor));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.team_member_sso_ok(team text, account text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT coalesce((SELECT NOT t.sso_required OR t.owner_account=account OR m.sso_exempt
   OR m.sso_verified_at > now() - make_interval(secs => t.sso_session_seconds)
  FROM teams t JOIN team_members m ON m.team_id=t.team_id AND m.account_id=account AND m.active
  WHERE t.team_id=team), false));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.team_paid_entitled(team text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM billing_workspaces w JOIN teams t ON t.team_id=w.team_id
 WHERE w.team_id=team AND w.user_id IS NULL AND NOT t.suspended AND t.deleted_at IS NULL
 AND w.period_start<=now() AND now()<billing_workspace_paid_until(w)));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_policy_ports(actor text, team text, machine text, capability text)
 RETURNS int4multirange
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT CASE WHEN capability = 'private_access' AND NOT coalesce((SELECT allow_private_access FROM workspace_policies WHERE team_id = team), false)
  THEN '{}'::int4multirange ELSE workspace_policy_rule_ports(actor, team, machine, capability) END);
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_policy_rule_ports(actor text, team text, machine text, capability text)
 RETURNS int4multirange
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT CASE WHEN machine_policy_denies(actor, machine, capability) THEN '{}'::int4multirange ELSE (
 WITH p AS (SELECT id FROM workspace_policies WHERE team_id = team),
 actor_role AS (
  SELECT CASE WHEN t.owner_account = actor THEN 'owner' ELSE member.role END AS role
  FROM teams t JOIN team_members member USING (team_id)
  WHERE t.team_id = team AND member.account_id = actor AND member.active
 ), targeted AS (
  SELECT r.* FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id
  WHERE r.action = capability AND r.target_kind = 'machine' AND r.target_id = machine
  UNION ALL
  SELECT r.* FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id
  WHERE r.action = capability AND r.target_kind = 'all_machines'
  UNION ALL
  SELECT r.* FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id
  WHERE r.action = capability AND r.target_kind = 'tag'
   AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = machine)
 ), matching AS (
  SELECT r.deny, r.ports FROM targeted r CROSS JOIN actor_role a
  WHERE r.subject_kind = 'all'
     OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = a.role OR (r.subject_id = 'admin' AND a.role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id AND g.account_id = actor))
 )
 SELECT coalesce((SELECT range_agg(ports) FROM matching WHERE NOT deny), '{}'::int4multirange)
      - coalesce((SELECT range_agg(ports) FROM matching WHERE deny), '{}'::int4multirange)
 ) END);
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_publisher_host_capability_allowed(actor text, team text, machine text, capability text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT capability=ANY(ARRAY['preview_manage','tunnel_manage'])
 AND EXISTS(SELECT 1 FROM users WHERE id=actor AND status='active') AND NOT machine_policy_denies(actor, machine, capability) AND CASE WHEN team IS NULL THEN EXISTS(
  SELECT 1 FROM user_machines m WHERE m.id=machine AND m.user_id=actor AND m.owner_team_id IS NULL
   AND m.deleted_at IS NULL AND m.revoked_at IS NULL
 ) ELSE EXISTS(SELECT 1 FROM teams t JOIN team_members member USING(team_id) JOIN user_machines m ON m.id=machine
 WHERE t.team_id=team AND t.deleted_at IS NULL AND NOT t.suspended AND member.account_id=actor AND member.active
 AND ((m.user_id=actor AND m.owner_team_id IS NULL AND m.deleted_at IS NULL AND m.revoked_at IS NULL)
 OR team_machine_capability_allowed(actor,team,machine,capability))) END);
END
$function$;
-- +goose StatementEnd

-- +goose Down
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_capability_allowed(actor text, machine text, capability text)
 RETURNS boolean
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 SELECT capability=ANY(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage','private_access']) AND (
  (EXISTS(SELECT 1 FROM user_machines WHERE id=machine AND user_id=actor AND owner_team_id IS NULL AND revoked_at IS NULL AND deleted_at IS NULL)
   -- the owner's personal policy is the home policy: no deny rule for the action there, no deny lookup (lists call this per row)
   AND NOT (EXISTS(SELECT 1 FROM workspace_policies w JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action = capability AND r.deny
     WHERE w.owner_account = actor) AND machine_policy_denies(actor, machine, capability)))
  OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=machine AND team_machine_capability_allowed(actor,b.team_id,machine,capability))
 );
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_management_allowed(actor text, machine text)
 RETURNS boolean
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 SELECT EXISTS(SELECT 1 FROM user_machines m WHERE m.id=machine AND m.deleted_at IS NULL AND (
  (m.owner_team_id IS NULL AND m.user_id=actor) OR EXISTS(SELECT 1 FROM teams t JOIN team_members member USING(team_id) WHERE t.team_id=m.owner_team_id AND t.deleted_at IS NULL AND member.account_id=actor AND member.active AND (t.owner_account=actor OR member.role='admin'))
 ));
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_policy_denies(actor text, machine text, capability text)
 RETURNS boolean
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 SELECT coalesce(range_agg(r.ports) @> int4range(1, 65536), false)
  FROM user_machines m
  -- two indexed lookups (workspace_policies_owner / team_id), not one CASE join no index serves
  JOIN LATERAL (SELECT w.id FROM workspace_policies w WHERE m.owner_team_id IS NULL AND w.owner_account = m.user_id
   UNION ALL SELECT w.id FROM workspace_policies w WHERE w.team_id = m.owner_team_id) p ON true
  JOIN workspace_policy_rules r ON r.policy_id = p.id AND r.action = capability AND r.deny
  WHERE m.id = machine
   AND (r.subject_kind = 'all' OR (m.owner_team_id IS NULL AND actor = m.user_id AND ((r.subject_kind = 'role' AND r.subject_id IN ('owner', 'admin', 'member'))
     OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = p.id AND g.group_name = r.subject_id AND g.account_id = actor)))))
   AND (r.target_kind = 'all_machines'
     OR (r.target_kind = 'machine' AND r.target_id = m.id)
     OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = m.id)));
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_policy_denies_port(actor text, machine text, capability text, port integer)
 RETURNS boolean
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 SELECT coalesce(bool_or(r.ports @> port), false)
  FROM user_machines m
  -- two indexed lookups (workspace_policies_owner / team_id), not one CASE join no index serves
  JOIN LATERAL (SELECT w.id FROM workspace_policies w WHERE m.owner_team_id IS NULL AND w.owner_account = m.user_id
   UNION ALL SELECT w.id FROM workspace_policies w WHERE w.team_id = m.owner_team_id) p ON true
  JOIN workspace_policy_rules r ON r.policy_id = p.id AND r.action = capability AND r.deny
  WHERE m.id = machine
   AND (r.subject_kind = 'all' OR (m.owner_team_id IS NULL AND actor = m.user_id AND ((r.subject_kind = 'role' AND r.subject_id IN ('owner', 'admin', 'member'))
     OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = p.id AND g.group_name = r.subject_id AND g.account_id = actor)))))
   AND (r.target_kind = 'all_machines'
     OR (r.target_kind = 'machine' AND r.target_id = m.id)
     OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = m.id)));
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.node_pool_eligible(wanted_node text, wanted_account text, wanted_capability text)
 RETURNS boolean
 LANGUAGE sql
 STABLE
AS $function$
 SELECT CASE WHEN wanted_capability='tunnel' THEN paperboat.node_workspace_edge_eligible(wanted_node,wanted_account,NULL)
 WHEN wanted_capability='relay' THEN EXISTS(SELECT 1 FROM paperboat.control_tunnel_nodes n
 LEFT JOIN paperboat.selfhost_installations i ON i.node_id=n.id
 LEFT JOIN paperboat.managed_node_authority m ON m.node_id=n.id
 LEFT JOIN paperboat.operator_regions r ON r.id=m.region_id
 LEFT JOIN paperboat.selfhost_pool_policies p ON p.scope_kind='account' AND p.scope_id=wanted_account AND p.capability='relay'
 WHERE n.id=wanted_node AND (
 ((i.id IS NULL OR(i.scope_kind='global' AND i.state='active' AND i.claim_complete AND octet_length(n.tls_spki_sha256)=32)) AND(m.node_id IS NULL OR(m.retired_at IS NULL AND r.enabled)) AND coalesce(p.mode,'mixed')='mixed' AND(n.allowed_account_ids IS NULL OR wanted_account=ANY(n.allowed_account_ids))) OR
 (i.scope_kind<>'global' AND i.state='active' AND i.claim_complete AND octet_length(n.tls_spki_sha256)=32 AND i.capability='relay' AND paperboat.selfhost_scope_visible(i.scope_kind,i.scope_id,wanted_account) AND(p.scope_id IS NULL OR i.id=ANY(p.installation_ids))))) ELSE false END;
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.node_preview_eligible(wanted_node text, wanted_account text, wanted_preview text)
 RETURNS boolean
 LANGUAGE sql
 STABLE
AS $function$
 SELECT EXISTS(SELECT 1 FROM paperboat.preview_leases p JOIN paperboat.control_tunnel_nodes ingress ON ingress.id=wanted_node WHERE p.id=wanted_preview AND p.account_id=wanted_account
 AND paperboat.node_workspace_edge_eligible(wanted_node,wanted_account,p.owner_team_id)
 AND(NOT EXISTS(SELECT 1 FROM paperboat.selfhost_placements WHERE resource_kind='preview' AND resource_id=p.id) OR EXISTS(SELECT 1 FROM paperboat.selfhost_placements placement JOIN paperboat.selfhost_installations i ON i.id=placement.installation_id WHERE placement.resource_kind='preview' AND placement.resource_id=p.id AND i.node_id=wanted_node))
 AND(paperboat.workspace_edge_mode(wanted_account,p.owner_team_id)='managed-only' OR ((wanted_node IN(SELECT node_id FROM paperboat.publication_edge_nodes('preview',p.id)) OR paperboat.publication_edge_node_draining_held('preview',p.id,wanted_node)) AND EXISTS(SELECT 1 FROM paperboat.preview_domains d WHERE d.preview_id=p.id AND d.account_id=wanted_account AND d.deleted_at IS NULL AND paperboat.workspace_domain_verified(d.workspace_domain_id) AND d.conflict_state='clear' AND paperboat.selfhost_publication_hostname_allowed(d.hostname) AND (ingress.public_ingress_ipv4 IS NOT NULL OR ingress.public_ingress_ipv6 IS NOT NULL) AND (ingress.public_ingress_ipv4 IS NULL OR EXISTS(SELECT 1 FROM jsonb_array_elements(d.expected_records) record WHERE record->>'type'='A' AND record->>'value'=host(ingress.public_ingress_ipv4))) AND (ingress.public_ingress_ipv6 IS NULL OR EXISTS(SELECT 1 FROM jsonb_array_elements(d.expected_records) record WHERE record->>'type'='AAAA' AND record->>'value'=host(ingress.public_ingress_ipv6))))))) OR paperboat.selfhost_preview_handoff_held(wanted_node,wanted_account,wanted_preview);
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.preview_management_allowed(actor text, preview text)
 RETURNS boolean
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 SELECT EXISTS(SELECT 1 FROM preview_leases p JOIN user_machines m ON m.id=p.owner_machine_id WHERE m.deleted_at IS NULL AND p.id=preview
  AND preview_management_decision(actor, p.id, p.account_id, p.owner_team_id, p.access_mode, m.user_id, m.owner_team_id, m.configured_capabilities,
   CASE WHEN p.owner_team_id IS NOT NULL THEN workspace_publisher_host_capability_allowed(actor, p.owner_team_id, m.id, 'preview_manage') END,
   CASE WHEN p.owner_team_id IS NULL AND p.access_mode IN ('private','team') THEN machine_capability_allowed(actor, m.id, 'preview_manage') END));
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.team_machine_capability_allowed(actor text, team text, machine text, capability text)
 RETURNS boolean
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 SELECT capability=ANY(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage','private_access'])
  AND team_machine_bound_for(actor, team, machine)
  AND NOT isempty(workspace_policy_ports(actor, team, machine, capability));
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_edge_set_allows(wanted_node text, wanted_account text, wanted_team text)
 RETURNS boolean
 LANGUAGE sql
 STABLE
AS $function$
 SELECT NOT EXISTS (SELECT 1 FROM paperboat.workspace_edge_sets s
    WHERE s.scope_kind = CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END
      AND s.scope_id = coalesce(wanted_team, wanted_account) AND cardinality(s.regions) > 0)
  OR EXISTS (SELECT 1 FROM paperboat.workspace_edge_sets s JOIN paperboat.control_tunnel_nodes n ON n.id = wanted_node
    WHERE s.scope_kind = CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END
      AND s.scope_id = coalesce(wanted_team, wanted_account) AND n.region = ANY (s.regions));
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_navigation_gated(wanted_kind text, wanted_id text, wanted_account text, wanted_team text)
 RETURNS boolean
 LANGUAGE sql
 STABLE
AS $function$
 SELECT wanted_team IS NULL
  -- Only Paperboat-managed edges: a publication placed on the owner's own self-hosted edge is exempt on any plan.
  AND NOT EXISTS(SELECT 1 FROM paperboat.selfhost_placements sp WHERE sp.resource_kind=wanted_kind AND sp.resource_id=wanted_id)
  AND coalesce((SELECT w.product_code FROM paperboat.billing_workspaces w
   WHERE w.user_id=wanted_account AND w.team_id IS NULL AND paperboat.billing_workspace_paid_until(w)>now()),'') NOT LIKE 'pro-%'
  AND NOT EXISTS(SELECT 1 FROM paperboat.billing_workspace_grants g WHERE g.workspace_id='personal:'||wanted_account
   AND g.kind='public_browser' AND g.revoked_at IS NULL AND (g.ends_at IS NULL OR g.ends_at>now()))
  AND paperboat.workspace_edge_mode(wanted_account,NULL) IS DISTINCT FROM 'self-hosted-only';
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machines_audience_accounts(wanted text[])
 RETURNS text[]
 LANGUAGE sql
 STABLE
AS $function$
 SELECT coalesce(array_agg(DISTINCT audience.account_id), '{}'::text[]) FROM (
  SELECT own.user_id AS account_id FROM paperboat.user_machines own WHERE own.id = ANY (wanted) AND own.owner_team_id IS NULL
  UNION
  SELECT member.account_id FROM paperboat.user_machines own
   JOIN paperboat.team_members member ON member.team_id = own.owner_team_id AND member.active
   WHERE own.id = ANY (wanted) AND own.owner_team_id IS NOT NULL
  UNION
  SELECT allowed.account_id FROM paperboat.team_resource_bindings b
   CROSS JOIN LATERAL paperboat.workspace_policy_audience(b.team_id, b.resource_id) AS allowed(account_id)
   WHERE b.resource_kind = 'machine' AND b.resource_id = ANY (wanted) AND b.active
 ) audience;
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.selfhost_handoff_node_held(wanted_kind text, wanted_resource text, wanted_route text, wanted_node text, wanted_account text, wanted_team text)
 RETURNS boolean
 LANGUAGE sql
 STABLE
AS $function$
 SELECT EXISTS(SELECT 1 FROM paperboat.selfhost_placement_handoffs h JOIN paperboat.control_tunnel_nodes n ON n.id=h.from_node_id
 JOIN paperboat.selfhost_placements placement ON placement.resource_kind=h.resource_kind AND placement.resource_id=h.resource_id
 JOIN paperboat.selfhost_installations target ON target.id=placement.installation_id
 WHERE h.resource_kind=wanted_kind AND h.resource_id=wanted_resource AND h.from_node_id=wanted_node AND h.until>now() AND h.until=n.drain_deadline AND target.node_id<>wanted_node
 AND paperboat.node_workspace_edge_eligible(n.id,wanted_account,wanted_team)
 AND n.state='draining' AND n.drain_deadline>now() AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.registry_expires_at>now()
 AND n.roles @> ARRAY['edge']::text[] AND n.transports @> ARRAY['http2','http3']::text[]
 AND n.public_ingress_verified_at IS NOT NULL AND(n.public_ingress_ipv4 IS NOT NULL OR n.public_ingress_ipv6 IS NOT NULL)
 -- The new placement serving this route (tunnel) or preview on its node ends the handoff; a handoff belongs to the
 -- drain that recorded it (until = that drain's deadline).
 AND NOT (wanted_kind='tunnel' AND EXISTS(SELECT 1 FROM paperboat.endpoint_edge_assignments x JOIN paperboat.endpoints e ON e.id=x.endpoint_id JOIN paperboat.endpoint_routes er ON er.id=x.route_id AND er.endpoint_id=e.id WHERE e.tunnel_id=wanted_resource AND er.tunnel_route_id=wanted_route AND x.edge_node_id=target.node_id AND x.desired='active' AND x.observed_ready))
 AND NOT (wanted_kind='preview' AND EXISTS(SELECT 1 FROM paperboat.preview_routes a WHERE a.preview_id=wanted_resource AND a.edge_node_id=target.node_id AND a.state='ready' AND a.edge_ready)));
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.selfhost_preview_handoff_held(wanted_node text, wanted_account text, wanted_preview text)
 RETURNS boolean
 LANGUAGE sql
 STABLE
AS $function$
 SELECT EXISTS(SELECT 1 FROM paperboat.preview_leases p WHERE p.id=wanted_preview AND p.account_id=wanted_account
 AND paperboat.selfhost_handoff_node_held('preview',p.id,NULL,wanted_node,wanted_account,p.owner_team_id)
 AND EXISTS(SELECT 1 FROM paperboat.preview_domains d WHERE d.preview_id=p.id AND d.account_id=wanted_account AND d.deleted_at IS NULL AND paperboat.workspace_domain_verified(d.workspace_domain_id) AND d.conflict_state='clear' AND paperboat.selfhost_publication_hostname_allowed(d.hostname)));
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.team_machine_bound_for(actor text, team text, machine text)
 RETURNS boolean
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 SELECT team_paid_entitled(team) AND EXISTS (
  SELECT 1 FROM teams t JOIN team_members member USING(team_id)
  JOIN team_resource_bindings b USING(team_id)
  JOIN user_machines m ON m.id=b.resource_id
  WHERE t.team_id=team AND t.deleted_at IS NULL AND member.account_id=actor AND member.active
   AND b.resource_kind='machine' AND b.active AND m.id=machine AND m.revoked_at IS NULL AND m.deleted_at IS NULL
   AND ((m.owner_team_id IS NULL AND b.owner_account=m.user_id) OR m.owner_team_id=t.team_id))
  AND team_member_sso_ok(team, actor);
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.team_member_sso_ok(team text, account text)
 RETURNS boolean
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 SELECT coalesce((SELECT NOT t.sso_required OR t.owner_account=account OR m.sso_exempt
   OR m.sso_verified_at > now() - make_interval(secs => t.sso_session_seconds)
  FROM teams t JOIN team_members m ON m.team_id=t.team_id AND m.account_id=account AND m.active
  WHERE t.team_id=team), false);
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.team_paid_entitled(team text)
 RETURNS boolean
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 SELECT EXISTS(SELECT 1 FROM billing_workspaces w JOIN teams t ON t.team_id=w.team_id
 WHERE w.team_id=team AND w.user_id IS NULL AND NOT t.suspended AND t.deleted_at IS NULL
 AND w.period_start<=now() AND now()<billing_workspace_paid_until(w));
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_policy_ports(actor text, team text, machine text, capability text)
 RETURNS int4multirange
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 SELECT CASE WHEN capability = 'private_access' AND NOT coalesce((SELECT allow_private_access FROM workspace_policies WHERE team_id = team), false)
  THEN '{}'::int4multirange ELSE workspace_policy_rule_ports(actor, team, machine, capability) END;
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_policy_rule_ports(actor text, team text, machine text, capability text)
 RETURNS int4multirange
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 SELECT CASE WHEN machine_policy_denies(actor, machine, capability) THEN '{}'::int4multirange ELSE (
 WITH p AS (SELECT id FROM workspace_policies WHERE team_id = team),
 actor_role AS (
  SELECT CASE WHEN t.owner_account = actor THEN 'owner' ELSE member.role END AS role
  FROM teams t JOIN team_members member USING (team_id)
  WHERE t.team_id = team AND member.account_id = actor AND member.active
 ), targeted AS (
  SELECT r.* FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id
  WHERE r.action = capability AND r.target_kind = 'machine' AND r.target_id = machine
  UNION ALL
  SELECT r.* FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id
  WHERE r.action = capability AND r.target_kind = 'all_machines'
  UNION ALL
  SELECT r.* FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id
  WHERE r.action = capability AND r.target_kind = 'tag'
   AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = machine)
 ), matching AS (
  SELECT r.deny, r.ports FROM targeted r CROSS JOIN actor_role a
  WHERE r.subject_kind = 'all'
     OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = a.role OR (r.subject_id = 'admin' AND a.role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id AND g.account_id = actor))
 )
 SELECT coalesce((SELECT range_agg(ports) FROM matching WHERE NOT deny), '{}'::int4multirange)
      - coalesce((SELECT range_agg(ports) FROM matching WHERE deny), '{}'::int4multirange)
 ) END;
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_publisher_host_capability_allowed(actor text, team text, machine text, capability text)
 RETURNS boolean
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 SELECT capability=ANY(ARRAY['preview_manage','tunnel_manage'])
 AND EXISTS(SELECT 1 FROM users WHERE id=actor AND status='active') AND NOT machine_policy_denies(actor, machine, capability) AND CASE WHEN team IS NULL THEN EXISTS(
  SELECT 1 FROM user_machines m WHERE m.id=machine AND m.user_id=actor AND m.owner_team_id IS NULL
   AND m.deleted_at IS NULL AND m.revoked_at IS NULL
 ) ELSE EXISTS(SELECT 1 FROM teams t JOIN team_members member USING(team_id) JOIN user_machines m ON m.id=machine
 WHERE t.team_id=team AND t.deleted_at IS NULL AND NOT t.suspended AND member.account_id=actor AND member.active
 AND ((m.user_id=actor AND m.owner_team_id IS NULL AND m.deleted_at IS NULL AND m.revoked_at IS NULL)
 OR team_machine_capability_allowed(actor,team,machine,capability))) END;
$function$;
-- +goose StatementEnd
