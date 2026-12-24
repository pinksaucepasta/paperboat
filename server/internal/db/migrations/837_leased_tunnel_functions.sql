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

-- One row per temporary tunnel, ended ones too, with its one route's target. What it does now is the tunnel's own health
-- (tunnels.summary_code), which the edges and the machine report the same way for every tunnel.
CREATE VIEW paperboat.leased_tunnels AS
 SELECT t.id, t.name, t.stable_endpoint AS endpoint, t.account_id, t.owner_team_id, t.created_by_actor_id AS actor_id,
  l.owner_machine_id, l.owner_session_id, l.owner_session_kind,
  r.id AS tunnel_route_id, r.origin_scheme AS target_scheme, r.origin_address AS target_address, r.host_override AS host_header,
  t.access_mode, l.lease_deadline, t.expires_at AS user_deadline, l.last_renewed_at, t.summary_code,
  coalesce(l.end_reason, 'active')::text AS terminal_state, t.created_at, t.deleted_at AS stopped_at, t.generation
 FROM paperboat.tunnel_leases l
 JOIN paperboat.tunnels t ON t.id = l.tunnel_id
 JOIN paperboat.tunnel_routes r ON r.id = 'rte_' || t.id || '_default';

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
           AND (NOT EXISTS ( SELECT 1 FROM paperboat.tunnel_leases l WHERE l.tunnel_id = t.id AND (l.end_reason IS NOT NULL OR l.lease_deadline <= now()))))))));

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
          (SELECT l.lease_deadline FROM paperboat.tunnel_leases l WHERE l.tunnel_id=c.resource_id),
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
   AND (host_capabilities @> ARRAY['tunnel_host']::text[] OR EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=$3))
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
    AND (host_capabilities @> ARRAY['tunnel_host']::text[] OR EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=$2)))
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
  SELECT t.* FROM tunnels AS t LEFT JOIN tunnel_leases AS l ON l.tunnel_id = t.id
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
     WHEN 'ended' THEN l.end_reason IS NOT NULL OR (t.desired_state='active' AND t.expires_at<=now())
     WHEN 'stopped' THEN l.end_reason IN ('stopped','failed')
     WHEN 'owner_disconnected' THEN l.end_reason='owner_lost'
     WHEN 'connecting' THEN l.tunnel_id IS NOT NULL AND t.desired_state='active' AND t.summary_code<>'ready'
     WHEN 'ready' THEN l.tunnel_id IS NOT NULL AND t.desired_state='active' AND t.summary_code='ready'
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
