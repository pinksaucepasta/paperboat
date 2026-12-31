-- +goose Up
-- A tunnel on a machine a team owns is the team's. tunnels.account_id is there the account the machine's carrier runs under
-- (user_machines.user_id: whoever added the machine) and says nothing about rights; created_by_actor_id names the maker: a
-- person, or the machine itself when it acts for its team.
SET LOCAL lock_timeout = '5s';

-- A grant somebody got for making the tunnel or browser port, not from an admin.
ALTER TABLE paperboat.team_resource_grants ADD COLUMN automatic boolean NOT NULL DEFAULT false;

-- Whether a grant counts now: on a machine the team owns, one got for making the thing does while its holder may make one there.
-- +goose StatementBegin
CREATE FUNCTION paperboat.grant_counts(g paperboat.team_resource_grants) RETURNS boolean
 LANGUAGE plpgsql STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN NOT g.automatic OR NOT EXISTS(SELECT 1 FROM user_machines m
  WHERE m.id = CASE g.resource_kind WHEN 'tunnel' THEN (SELECT t.created_by_host_id FROM tunnels t WHERE t.id = g.resource_id)
    WHEN 'lazy_policy' THEN (SELECT p.machine_id FROM lazy_access_policies p WHERE p.id = g.resource_id) END
   AND m.owner_team_id = g.team_id AND isempty(workspace_policy_ports(g.account_id, g.team_id, m.id, 'tunnel_manage')));
END
$function$;
-- +goose StatementEnd

-- The account whose own tunnel this is; '' when that is nobody (the machine made it, or its maker left the team).
-- +goose StatementBegin
CREATE FUNCTION paperboat.tunnel_maker(tunnel text) RETURNS text
 LANGUAGE plpgsql STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT CASE WHEN m.owner_team_id IS NULL THEN t.account_id
   WHEN EXISTS(SELECT 1 FROM team_members p WHERE p.team_id = m.owner_team_id AND p.account_id = t.created_by_actor_id AND p.active) THEN t.created_by_actor_id
   ELSE '' END
  FROM tunnels t LEFT JOIN user_machines m ON m.id = t.created_by_host_id WHERE t.id = $1);
END
$function$;
-- +goose StatementEnd

-- Whether the team that owns machine may have a tunnel (or one open to everyone) there, whoever makes it: an active member may
-- do exactly that. A new one the machine makes for its team and one that runs are asked the same. Nobody signs in, so no single
-- sign-on is asked for. A policy tells members apart by role, groups and name only: one of each kind is asked, not all of them.
-- +goose StatementBegin
CREATE FUNCTION paperboat.team_host_acts(team text, machine text, to_everyone boolean) RETURNS boolean
 LANGUAGE plpgsql STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT team_paid_entitled($1) AND EXISTS(
  SELECT 1 FROM user_machines m
  JOIN teams t ON t.team_id = m.owner_team_id AND t.deleted_at IS NULL AND NOT t.suspended
  JOIN team_resource_bindings b ON b.team_id = t.team_id AND b.resource_kind = 'machine' AND b.resource_id = m.id AND b.active
  JOIN workspace_policies w ON w.team_id = t.team_id
  CROSS JOIN LATERAL (SELECT min(p.account_id) AS account_id FROM team_members p JOIN users u ON u.id = p.account_id AND u.status = 'active'
   WHERE p.team_id = t.team_id AND p.active
   GROUP BY CASE WHEN p.account_id = t.owner_account THEN 'owner' ELSE p.role END,
    ARRAY(SELECT g.group_name FROM workspace_policy_groups g WHERE g.policy_id = w.id AND g.account_id = p.account_id ORDER BY 1),
    CASE WHEN EXISTS(SELECT 1 FROM workspace_policy_rules r WHERE r.policy_id = w.id AND r.subject_kind = 'account' AND r.subject_id = p.account_id) THEN p.account_id END) p
  WHERE m.id = $2 AND t.team_id = $1 AND m.deleted_at IS NULL AND m.revoked_at IS NULL
   AND NOT isempty(workspace_policy_ports(p.account_id, t.team_id, m.id, 'tunnel_manage'))
   AND (NOT $3 OR NOT workspace_rule_denies(p.account_id, t.team_id, m.id, 'public_tunnel'))));
END
$function$;
-- +goose StatementEnd

-- Whether actor, a person or the machine itself, may make tunnels on machine in some workspace.
-- +goose StatementBegin
CREATE FUNCTION paperboat.tunnel_host_allowed(actor text, machine text) RETURNS boolean
 LANGUAGE plpgsql STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT machine_capability_allowed($1, $2, 'tunnel_manage') OR ($1 = $2 AND EXISTS(
  SELECT 1 FROM user_machines m WHERE m.id = $2 AND m.owner_team_id IS NOT NULL AND team_host_acts(m.owner_team_id, m.id, false))));
END
$function$;
-- +goose StatementEnd

-- 1016's function; new: the machine itself, for the team that owns it.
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
 IF team IS NOT NULL AND actor = machine THEN
  RETURN capability = 'tunnel_manage' AND team_host_acts(team, machine, false);
 END IF;
 RETURN (SELECT capability=ANY(ARRAY['preview_manage','tunnel_manage'])
 AND EXISTS(SELECT 1 FROM users WHERE id=actor AND status='active') AND NOT machine_policy_denies(actor, machine, capability) AND CASE WHEN team IS NULL THEN EXISTS(
  SELECT 1 FROM user_machines m WHERE m.id=machine AND m.user_id=actor AND m.owner_team_id IS NULL
   AND m.deleted_at IS NULL AND m.revoked_at IS NULL
 ) ELSE EXISTS(SELECT 1 FROM teams t JOIN team_members member USING(team_id) JOIN user_machines m ON m.id=machine
 WHERE t.team_id=team AND t.deleted_at IS NULL AND NOT t.suspended AND member.account_id=actor AND member.active
 AND team_member_sso_ok(t.team_id,actor)
 AND ((m.user_id=actor AND m.owner_team_id IS NULL AND m.deleted_at IS NULL AND m.revoked_at IS NULL)
 OR team_machine_capability_allowed(actor,team,machine,capability))) END);
END
$function$;
-- +goose StatementEnd

-- Whether actor may open a tunnel of team (NULL: Personal) on machine to everyone: on a machine the team owns whoever may
-- make tunnels there, on a personal one its owner, unless a rule denies it.
-- +goose StatementBegin
CREATE FUNCTION paperboat.tunnel_public_allowed(actor text, team text, machine text) RETURNS boolean
 LANGUAGE plpgsql STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT CASE WHEN $2 IS NOT NULL AND $1 = $3 THEN team_host_acts($2, $3, true)
  ELSE workspace_publisher_host_capability_allowed($1, $2, $3, 'tunnel_manage') AND NOT tunnel_public_denied($1, $2, $3)
   AND EXISTS(SELECT 1 FROM user_machines m WHERE m.id = $3 AND (m.owner_team_id = $2 OR (m.owner_team_id IS NULL AND m.user_id = $1))) END);
END
$function$;
-- +goose StatementEnd

-- 997's function; new: who manages tunnels on a team's machine manages its public ones too.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_tunnel_management_decision(actor text, team text, tunnel_id text, tunnel_account text, tunnel_team text, access_mode text, host_user text, host_team text, host_capabilities text[], host_manage boolean)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT (CASE WHEN team IS NULL THEN tunnel_team IS NULL AND tunnel_account=actor AND host_team IS NULL AND host_user=actor
   AND (host_capabilities @> ARRAY['tunnel_host']::text[] OR EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=$3))
  ELSE (host_capabilities @> ARRAY['tunnel_host']::text[] OR (tunnel_account=actor AND host_user=actor AND host_team IS NULL))
   AND (access_mode IN ('private','team') OR host_team=team OR (tunnel_account=actor AND host_user=actor AND host_team IS NULL))
   AND (tunnel_team=team OR (tunnel_team IS NULL AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id=team
    AND b.resource_kind='tunnel' AND b.resource_id=$3 AND b.owner_account=tunnel_account AND b.active))) END)
  AND (team IS NULL OR coalesce(host_manage, false)));
END
$function$;
-- +goose StatementEnd

-- 1016's function; new: a tunnel on a machine its team owns is judged without its maker. It stops when the team loses its
-- plan or is suspended, when the machine leaves the team, or when no active member is left who may make such a tunnel there
-- (team_host_acts). A machine's own services (lazy_runtime) are private access, not tunnels somebody opened. And everywhere a public
-- tunnel stops when a rule denies those to its maker.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_tunnel_stands(maker text, team text, tunnel text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT CASE WHEN $2 IS NULL THEN workspace_tunnel_management_allowed($1,NULL,$3)
   AND NOT EXISTS(SELECT 1 FROM tunnels x WHERE x.id=$3 AND x.access_mode='public' AND tunnel_public_denied($1,NULL,x.created_by_host_id))
  WHEN EXISTS(SELECT 1 FROM tunnels x JOIN user_machines m ON m.id=x.created_by_host_id WHERE x.id=$3 AND m.owner_team_id=$2) THEN EXISTS(
   SELECT 1 FROM tunnels x JOIN user_machines m ON m.id=x.created_by_host_id AND m.deleted_at IS NULL AND m.revoked_at IS NULL
   JOIN teams t ON t.team_id=m.owner_team_id AND t.deleted_at IS NULL AND NOT t.suspended
   JOIN team_resource_bindings b ON b.team_id=t.team_id AND b.resource_kind='machine' AND b.resource_id=m.id AND b.active
   WHERE x.id=$3 AND t.team_id=$2 AND x.owner_team_id=$2 AND team_paid_entitled($2)
    AND (EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=x.id AND l.owner_session_kind='lazy_runtime')
     OR (m.configured_capabilities @> ARRAY['tunnel_host']::text[] AND team_host_acts($2,m.id,x.access_mode='public'))))
  ELSE EXISTS(
  SELECT 1 FROM tunnels x JOIN user_machines m ON m.id=x.created_by_host_id AND m.deleted_at IS NULL AND m.revoked_at IS NULL
  JOIN teams t ON t.team_id=$2 AND t.deleted_at IS NULL AND NOT t.suspended
  JOIN team_members member ON member.team_id=t.team_id AND member.account_id=$1 AND member.active
  WHERE x.id=$3 AND EXISTS(SELECT 1 FROM users u WHERE u.id=$1 AND u.status='active')
   AND NOT machine_policy_denies($1,m.id,'tunnel_manage')
   AND (x.access_mode<>'public' OR NOT tunnel_public_denied($1,$2,m.id))
   AND workspace_tunnel_management_decision($1,$2,x.id,x.account_id,x.owner_team_id,x.access_mode,m.user_id,m.owner_team_id,m.configured_capabilities,
    (m.user_id=$1 AND m.owner_team_id IS NULL) OR (team_paid_entitled($2)
     AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id=$2 AND b.resource_kind='machine' AND b.resource_id=m.id AND b.active
      AND (m.owner_team_id=$2 OR (m.owner_team_id IS NULL AND b.owner_account=m.user_id)))
     AND NOT isempty(workspace_policy_ports($1,$2,m.id,'tunnel_manage'))))) END);
END
$function$;
-- +goose StatementEnd

-- Whether actor may end a tunnel: whoever manages it, and on a team's machine also that machine and the team's owner and
-- admins, whatever the policy says. selected_team counts when selected (a request that names its workspace).
-- +goose StatementBegin
CREATE FUNCTION paperboat.tunnel_end_allowed(actor text, selected boolean, selected_team text, tunnel text) RETURNS boolean
 LANGUAGE plpgsql STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT (tunnel_management_allowed($1, $4) AND (NOT $2 OR workspace_tunnel_management_allowed($1, $3, $4)))
  OR EXISTS(SELECT 1 FROM tunnels t JOIN user_machines m ON m.id = t.created_by_host_id AND m.owner_team_id = t.owner_team_id
   JOIN team_resource_bindings b ON b.team_id = m.owner_team_id AND b.resource_kind = 'machine' AND b.resource_id = m.id AND b.active -- a revoked machine left it
   WHERE t.id = $4 AND (NOT $2 OR t.owner_team_id = $3) AND (m.id = $1 OR machine_management_allowed($1, m.id))));
END
$function$;
-- +goose StatementEnd

-- One page of the tunnels the account may manage and how many there are, in place of 1249's listed_tunnel_ids, which the
-- server before this one still calls (drop it with the next deploy). New: the public tunnels of a team's machine, everything
-- on it for the team's owner and admins, "mine" is what I made, and only the page's tunnels are ordered: the rest is counted.
-- +goose StatementBegin
CREATE FUNCTION paperboat.tunnel_page(actor text, workspace_set boolean, workspace_team text, q text, state text, lifetime text,
    owner text, machine text, token text, service text, after_paused boolean, after_created_at timestamptz, after_id text, row_limit integer)
    RETURNS TABLE(live bigint, paused bigint, total bigint, ids text[], owners text[])
LANGUAGE plpgsql STABLE SET search_path TO 'paperboat','pg_catalog' SET plan_cache_mode TO 'force_custom_plan' AS $$
#variable_conflict use_column
BEGIN
 -- Without a team only the account's own machines count (hosts below): no tunnel on one of them, no list.
 IF NOT EXISTS(SELECT 1 FROM team_members AS tm WHERE tm.account_id = actor AND tm.active)
  AND NOT EXISTS(SELECT 1 FROM user_machines AS m JOIN tunnels AS t ON t.created_by_host_id = m.id
   WHERE m.user_id = actor AND (tunnel_page.state IN ('all','ended','stopped','expired','owner_disconnected','deleted') OR t.deleted_at IS NULL)) THEN
  RETURN QUERY SELECT 0::bigint, 0::bigint, 0::bigint, '{}'::text[], '{}'::text[];
  RETURN;
 END IF;
 RETURN QUERY
 WITH admin_of AS MATERIALIZED (
   -- The teams whose owner or admin the account is: it ends any tunnel on their machines (tunnel_end_allowed), so none of the
   -- rights below is asked for those.
   SELECT tm.team_id FROM team_members AS tm JOIN teams AS tt ON tt.team_id = tm.team_id AND tt.deleted_at IS NULL AND NOT tt.suspended
   WHERE tm.account_id = actor AND tm.active AND (tm.role = 'admin' OR tt.owner_account = actor) AND team_member_sso_ok(tm.team_id, actor)
 ), rules AS (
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
 ), managed AS (
   SELECT m.id FROM user_machines AS m WHERE m.user_id = actor AND m.owner_team_id IS NULL
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN targets AS t ON t.team_id = b.team_id AND t.machine_id = b.resource_id
   WHERE b.resource_kind = 'machine' AND b.active
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN rules AS r ON r.team_id = b.team_id AND r.target_kind = 'all_machines'
   WHERE b.resource_kind = 'machine' AND b.active
 ), hosts AS (
   SELECT m.id FROM managed AS m
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN admin_of AS a ON a.team_id = b.team_id
   WHERE b.resource_kind = 'machine' AND b.active
 ), candidates AS MATERIALIZED (
  SELECT t.id, t.account_id, coalesce(t.owner_team_id, '') AS team, t.access_mode, t.created_by_host_id AS host_id, t.created_at,
   t.deleted_at IS NOT NULL AS deleted, l.tunnel_id IS NOT NULL AS leased, runs.live, runs.paused,
   CASE state WHEN 'current' THEN runs.live OR runs.paused WHEN 'live' THEN runs.live WHEN 'paused' THEN runs.paused ELSE true END AS wanted,
   -- Not EXISTS: the planner would hash every tunnel shared with the workspace for the few that have no team.
   coalesce(CASE WHEN workspace_team IS NOT NULL AND t.owner_team_id IS NULL THEN (SELECT b.active FROM team_resource_bindings AS b
    WHERE b.team_id = workspace_team AND b.resource_kind = 'tunnel' AND b.resource_id = t.id AND b.owner_account = t.account_id AND b.active LIMIT 1) END, false) AS bound
  FROM tunnels AS t LEFT JOIN tunnel_leases AS l ON l.tunnel_id = t.id
   CROSS JOIN LATERAL (SELECT CASE WHEN t.owner_team_id IS NULL THEN t.account_id ELSE t.created_by_actor_id END AS maker) AS made
   CROSS JOIN LATERAL (SELECT t.desired_state='active' AND (t.expires_at IS NULL OR t.expires_at>now()) AS live,
    t.desired_state='paused' AND (t.expires_at IS NULL OR t.expires_at>now()) AS paused) AS runs
  WHERE t.created_by_host_id IN (SELECT hosts.id FROM hosts)
    -- A team's owner or admin as such gets only the team's own tunnels.
    AND (t.owner_team_id IS NOT NULL OR ((t.account_id = actor OR t.access_mode IN ('private', 'team')) AND t.created_by_host_id IN (SELECT m.id FROM managed AS m)))
    -- What workspace_tunnel_management_decision asks of the tunnel's own row, before any permission is looked up.
    AND (NOT workspace_set OR CASE WHEN workspace_team IS NULL THEN t.owner_team_id IS NULL AND t.account_id = actor
     ELSE t.owner_team_id = workspace_team OR t.owner_team_id IS NULL END)
    AND (q='' OR position(lower(q) in lower(t.id||' '||t.name||' '||t.stable_endpoint||' '||t.created_by_host_id))>0)
    AND (lifetime='' OR (lifetime='temporary') = (l.tunnel_id IS NOT NULL))
    -- The states of a live tunnel, as a condition its index answers: the CASE below hides deleted_at from the planner.
    AND (state IN ('all','ended','stopped','expired','owner_disconnected','deleted') OR t.deleted_at IS NULL)
    AND CASE state
     WHEN '' THEN true
     WHEN 'current' THEN true
     WHEN 'live' THEN true
     WHEN 'paused' THEN true
     WHEN 'all' THEN t.deleted_at IS NULL OR l.tunnel_id IS NOT NULL
     WHEN 'expired' THEN l.end_reason='expired' OR (t.deleted_at IS NULL AND t.expires_at<=now())
     WHEN 'ended' THEN l.end_reason IS NOT NULL OR (t.deleted_at IS NULL AND t.expires_at<=now())
     WHEN 'stopped' THEN l.end_reason IN ('stopped','failed')
     WHEN 'owner_disconnected' THEN l.end_reason='owner_lost'
     WHEN 'connecting' THEN l.tunnel_id IS NOT NULL AND t.desired_state='active' AND t.summary_code<>'ready'
     WHEN 'ready' THEN l.tunnel_id IS NOT NULL AND t.desired_state='active' AND t.summary_code='ready'
     WHEN 'deleted' THEN t.deleted_at IS NOT NULL AND l.tunnel_id IS NULL
     ELSE t.desired_state=state END
    AND (owner='' OR CASE owner WHEN 'mine' THEN made.maker=actor WHEN 'shared' THEN made.maker<>actor ELSE made.maker=owner END)
    AND (machine='' OR t.created_by_host_id=machine)
    AND (service='' OR EXISTS(SELECT 1 FROM tunnel_routes AS r WHERE r.tunnel_id=t.id AND r.service_id=service AND r.deleted_at IS NULL))
    AND (token IS NULL OR api_token_scope_sees_item(token, 'tunnel', t.id))
 ), groups AS MATERIALIZED (
  -- The decisions below read of a tunnel its owner, team, access, machine and whether it is deleted, temporary or shared with
  -- the workspace: tunnels alike in all of these get one decision, on any one of them.
  SELECT c.account_id, c.team, nullif(c.team, '') AS owner_team_id, c.access_mode, c.host_id, c.deleted, c.leased, c.bound, min(c.id) AS one,
   count(*) FILTER (WHERE c.live) AS live, count(*) FILTER (WHERE c.paused) AS paused, count(*) FILTER (WHERE c.wanted) AS total
  FROM candidates AS c GROUP BY c.account_id, c.team, c.access_mode, c.host_id, c.deleted, c.leased, c.bound
 ), judged AS MATERIALIZED (
  SELECT g.*, m.user_id AS host_user, m.owner_team_id AS host_team, m.configured_capabilities AS host_capabilities, a.team_id IS NOT NULL AS admins
  FROM groups AS g JOIN user_machines AS m ON m.deleted_at IS NULL AND m.id = g.host_id
  LEFT JOIN admin_of AS a ON a.team_id = m.owner_team_id AND a.team_id = g.owner_team_id AND (NOT workspace_set OR a.team_id = workspace_team)
 ), host_rights AS MATERIALIZED (
  SELECT h.id, machine_capability_allowed(actor, h.id, 'tunnel_manage') AS manage
  FROM (SELECT DISTINCT j.host_id AS id FROM judged AS j WHERE j.owner_team_id IS NULL) AS h
 ), team_rights AS MATERIALIZED (
  SELECT t.id, t.team_id, workspace_publisher_host_capability_allowed(actor, t.team_id, t.id, 'tunnel_manage') AS manage
  FROM (SELECT j.host_id AS id, j.owner_team_id AS team_id FROM judged AS j WHERE j.owner_team_id IS NOT NULL AND NOT j.admins
   UNION SELECT j.host_id, workspace_team FROM judged AS j WHERE workspace_team IS NOT NULL AND NOT j.admins) AS t
 ), allowed AS MATERIALIZED (
  SELECT g.* FROM judged AS g
  LEFT JOIN host_rights AS h ON h.id = g.host_id
  LEFT JOIN team_rights AS own ON own.id = g.host_id AND own.team_id = g.owner_team_id
  LEFT JOIN team_rights AS ws ON ws.id = g.host_id AND ws.team_id = workspace_team
  WHERE g.admins OR (tunnel_management_decision(actor, g.one, g.account_id, g.owner_team_id, g.access_mode, g.deleted, g.host_user,
    g.host_team, g.host_capabilities, own.manage, h.manage)
   -- For the workspace's own tunnel that was this very decision.
   AND (NOT workspace_set OR g.owner_team_id = workspace_team OR workspace_tunnel_management_decision(actor, workspace_team, g.one,
    g.account_id, g.owner_team_id, g.access_mode, g.host_user, g.host_team, g.host_capabilities, ws.manage)))
 ), page AS MATERIALIZED (
  -- 'current' is what runs, then what is paused. IS TRUE keeps the lookup hashed: as a join it may compare every pair.
  SELECT c.id, c.account_id, c.created_at, state = 'current' AND c.paused AS later FROM candidates AS c
  WHERE c.wanted AND ((c.host_id, c.account_id, c.team, c.access_mode, c.deleted, c.leased, c.bound)
     IN (SELECT a.host_id, a.account_id, a.team, a.access_mode, a.deleted, a.leased, a.bound FROM allowed AS a)) IS TRUE
   AND (after_id IS NULL OR (state = 'current' AND c.paused) > after_paused
    OR ((state = 'current' AND c.paused) = after_paused AND (c.created_at, c.id) < (after_created_at, after_id)))
  ORDER BY later, c.created_at DESC, c.id DESC LIMIT row_limit
 )
 SELECT coalesce(sum(a.live), 0)::bigint, coalesce(sum(a.paused), 0)::bigint, coalesce(sum(a.total), 0)::bigint,
  ARRAY(SELECT p.id FROM page AS p ORDER BY p.later, p.created_at DESC, p.id DESC),
  ARRAY(SELECT p.account_id FROM page AS p ORDER BY p.later, p.created_at DESC, p.id DESC)
 FROM allowed AS a;
END $$;
-- +goose StatementEnd

-- 1285's tunnel_service_stands under the name of what it asks: whether actor reaches the service of team at address on machine.
-- +goose StatementBegin
CREATE FUNCTION paperboat.tunnel_service_reached(service text, actor text, team text, machine text, address text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS(SELECT 1 FROM machine_port_names n CROSS JOIN LATERAL (SELECT substring(tunnel_service_reached.address FROM ':([0-9]{1,5})$')::integer AS port) a
  WHERE n.id = service AND n.owner_team_id IS NOT DISTINCT FROM team AND coalesce(n.owner_account_id, actor) = actor
   AND tunnel_service_address(service, machine, a.port) = tunnel_service_reached.address
   AND CASE WHEN n.kind = 'port' THEN EXISTS(SELECT 1 FROM machine_service_authorities(actor, machine, a.port) g WHERE g.team_id IS NOT DISTINCT FROM team)
    ELSE EXISTS(SELECT 1 FROM machine_lan_service_authorities(actor, machine, service, a.port) g WHERE g.team_id IS NOT DISTINCT FROM team) END)
$$;
-- +goose StatementEnd

-- Whether whoever makes a tunnel of a service may: a person who reaches it, or the machine for its team while a member who may
-- make tunnels there reaches it.
-- +goose StatementBegin
CREATE FUNCTION paperboat.tunnel_service_offered(service text, actor text, team text, machine text, address text) RETURNS boolean
 LANGUAGE plpgsql STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT CASE WHEN $3 IS NOT NULL AND $2 = $4 THEN EXISTS(SELECT 1 FROM team_members p JOIN users u ON u.id = p.account_id AND u.status = 'active'
   WHERE p.team_id = $3 AND p.active AND NOT isempty(workspace_policy_ports(p.account_id, $3, $4, 'tunnel_manage')) AND tunnel_service_reached($1, p.account_id, $3, $4, $5))
  ELSE tunnel_service_reached($1, $2, $3, $4, $5) END);
END
$function$;
-- +goose StatementEnd

-- Whether a running tunnel of a service goes on. On a machine its team owns the tunnel is the team's: it goes on while the
-- team's service is there, whoever made it. Elsewhere its owner has to reach the service, as before.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.tunnel_service_stands(service text, actor text, team text, machine text, address text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE WHEN EXISTS(SELECT 1 FROM user_machines m WHERE m.id = machine AND m.owner_team_id = team)
  THEN EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = service AND n.owner_team_id = team
   AND tunnel_service_address(service, machine, substring(tunnel_service_stands.address FROM ':([0-9]{1,5})$')::integer) = tunnel_service_stands.address)
  ELSE tunnel_service_reached(service, actor, team, machine, tunnel_service_stands.address) END
$$;
-- +goose StatementEnd

-- 667's function; new: a tunnel's own person is tunnel_maker's.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_policy_resource_allowed(actor text, team text, kind text, resource text, wanted text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH p AS (SELECT id FROM workspace_policies WHERE team_id = team),
 actor_role AS (
  SELECT CASE WHEN t.owner_account = actor THEN 'owner' ELSE member.role END AS role
  FROM teams t JOIN team_members member USING (team_id)
  WHERE t.team_id = team AND member.account_id = actor AND member.active
 ), res AS (
  SELECT account_id AS owner, owner_machine_id AS machine FROM preview_leases WHERE kind = 'preview' AND id = resource
  UNION ALL
  SELECT tunnel_maker(id), created_by_host_id FROM tunnels WHERE kind = 'tunnel' AND id = resource
 ), mach AS (
  SELECT m.id, CASE WHEN m.owner_team_id IS NULL THEN m.user_id END AS personal
  FROM user_machines m JOIN res ON m.id = res.machine
  JOIN team_resource_bindings b ON b.team_id = team AND b.resource_kind = 'machine' AND b.resource_id = m.id AND b.active
  WHERE m.deleted_at IS NULL
 ), matching AS (
  SELECT r.deny FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id CROSS JOIN actor_role a
  WHERE r.action = wanted
   AND (r.subject_kind = 'all'
     OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = a.role OR (r.subject_id = 'admin' AND a.role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = p.id AND g.group_name = r.subject_id AND g.account_id = actor)))
   AND ((r.target_kind = kind AND r.target_id = resource)
     OR (kind = 'tunnel' AND r.target_kind = 'preview' AND r.target_id = (SELECT h.preview_id FROM preview_handovers h WHERE h.tunnel_id = resource))
     OR EXISTS(SELECT 1 FROM mach WHERE r.target_kind = 'all_machines'
       OR (r.target_kind = 'machine' AND r.target_id = mach.id)
       OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = mach.id))))
 )
 SELECT wanted IN ('inspect', 'replay') AND kind IN ('preview', 'tunnel') AND EXISTS(SELECT 1 FROM actor_role)
  AND (EXISTS(SELECT 1 FROM res WHERE owner = actor) OR EXISTS(SELECT 1 FROM mach WHERE personal = actor)
    OR (EXISTS(SELECT 1 FROM matching WHERE NOT deny) AND NOT EXISTS(SELECT 1 FROM matching WHERE deny)));
$$;
-- +goose StatementEnd

-- Whether actor opens a private tunnel that a team's machine made itself: it has no person of its own, so whoever may make
-- tunnels there does.
-- +goose StatementBegin
CREATE FUNCTION paperboat.machine_made_tunnel_open(actor text, team text, tunnel text) RETURNS boolean
 LANGUAGE plpgsql STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM tunnels t JOIN user_machines m ON m.id = t.created_by_host_id AND m.owner_team_id = $2
   WHERE t.id = $3 AND t.owner_team_id = $2 AND t.created_by_actor_id = m.id AND NOT isempty(workspace_policy_ports($1, $2, m.id, 'tunnel_manage'))));
END
$function$;
-- +goose StatementEnd

-- 1015's function; new: the private TCP tunnels a team's machine made itself (machine_made_tunnel_open), a maker's own
-- grant only while it counts (grant_counts), and a team's machine
-- whose adder's account ended.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_service_authorities(actor text, machine text, port integer) RETURNS TABLE(source_kind text, source_id text, source_generation bigint, team_id text)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH host AS (
 SELECT m.* FROM user_machines m JOIN users owner ON owner.id=m.user_id AND (owner.status='active' OR m.owner_team_id IS NOT NULL)
 WHERE m.id=machine AND port BETWEEN 1 AND 65535 AND m.revoked_at IS NULL AND m.deleted_at IS NULL
 AND m.state NOT IN ('pending','revoked','deleted') AND m.seat_state='occupied'
 AND EXISTS(SELECT 1 FROM users u WHERE u.id=actor AND u.status='active')
 AND NOT machine_policy_denies_port(actor, m.id, 'private_access', port)
 ), explicit AS (
 SELECT 'lazy_policy'::text kind,p.id,p.generation,p.account_id,p.access_mode,NULL::text owner_team_id FROM host m JOIN lazy_access_policies p ON p.machine_id=m.id
 WHERE p.authorization_source='explicit' AND p.installation_generation=m.installation_generation AND p.deleted_at IS NULL AND p.expires_at>now()
 AND p.target_address IN ('127.0.0.1:'||port,'[::1]:'||port)
 UNION ALL
 SELECT 'tunnel',t.id,r.generation,t.account_id,t.access_mode,t.owner_team_id FROM host m JOIN tunnels t ON t.created_by_host_id=m.id JOIN tunnel_routes r ON r.tunnel_id=t.id
 WHERE t.account_id=m.user_id AND t.desired_state='active' AND t.deleted_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>now())
 AND r.protocol='private_tcp' AND r.desired_state='active' AND r.deleted_at IS NULL AND r.origin_address IN ('127.0.0.1:'||port,'[::1]:'||port)
 ), named AS (
 SELECT n.id FROM host m JOIN machine_port_names n ON n.machine_id=m.id AND n.scope='machine' AND n.kind='port' AND n.port=machine_service_authorities.port
 )
 SELECT e.kind,e.id,e.generation,NULL::text FROM explicit e CROSS JOIN host m
 WHERE m.owner_team_id IS NULL AND m.user_id=actor AND e.account_id=m.user_id AND e.access_mode='private' AND e.owner_team_id IS NULL
 AND NOT EXISTS(SELECT 1 FROM service_denies(actor,NULL,m.id,machine_service_authorities.port) d WHERE d.kind='port')
 UNION ALL
 SELECT e.kind,e.id,e.generation,b.team_id FROM explicit e CROSS JOIN host m
 JOIN team_resource_bindings b ON b.resource_kind=e.kind AND b.resource_id=e.id AND b.owner_account=m.user_id AND b.active
 JOIN teams t ON t.team_id=b.team_id AND t.deleted_at IS NULL
 JOIN team_members member ON member.team_id=b.team_id AND member.account_id=actor AND member.active
 WHERE (EXISTS(SELECT 1 FROM team_resource_grants g WHERE g.team_id=b.team_id AND g.account_id=actor AND g.resource_kind=e.kind AND g.resource_id=e.id AND g.active AND g.permission IN ('use','manage') AND grant_counts(g))
  OR (e.kind='tunnel' AND machine_made_tunnel_open(actor,b.team_id,e.id)))
 AND team_paid_entitled(b.team_id) AND team_member_sso_ok(b.team_id,actor) AND (e.owner_team_id IS NULL OR e.owner_team_id=b.team_id) AND (e.owner_team_id=b.team_id OR (m.owner_team_id IS NULL AND e.access_mode='team') OR m.owner_team_id=b.team_id)
 AND NOT EXISTS(SELECT 1 FROM service_denies(actor,b.team_id,m.id,machine_service_authorities.port) d WHERE d.kind='port')
 UNION ALL
 SELECT 'automatic',m.id,m.machine_service_policy_generation,NULL::text FROM host m
 WHERE m.owner_team_id IS NULL AND m.user_id=actor AND NOT EXISTS(SELECT 1 FROM service_denies(actor,NULL,m.id,machine_service_authorities.port) d WHERE d.kind='port')
  AND (((port IN (80,443) OR port>=1024) AND m.personal_auto_enabled)
  OR EXISTS(SELECT 1 FROM named n WHERE service_reach_allowed(actor,NULL,n.id,port)))
 UNION ALL
 SELECT 'automatic',m.id,m.machine_service_policy_generation,b.team_id FROM host m
 JOIN team_resource_bindings b ON b.resource_kind='machine' AND b.resource_id=m.id AND b.active
 WHERE NOT EXISTS(SELECT 1 FROM service_denies(actor,b.team_id,m.id,machine_service_authorities.port) d WHERE d.kind='port')
  AND (team_machine_port_allowed(actor,b.team_id,m.id,port) OR EXISTS(SELECT 1 FROM named n WHERE service_reach_allowed(actor,b.team_id,n.id,port)))
 ;
$$;
-- +goose StatementEnd

-- 602's function; new: whoever made a tunnel or port holds two grants on it, and one number stands for both.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_service_team_fence(actor text, machine text, kind text, source text, team text) RETURNS text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE WHEN team IS NULL THEN 'personal' ELSE (
 SELECT jsonb_build_array(t.generation,member.membership_generation,b.generation,
 CASE WHEN kind IN ('automatic','lan_service','exit') THEN (SELECT p.version FROM workspace_policies p WHERE p.team_id=t.team_id)
 ELSE (SELECT max(g.generation) FROM team_resource_grants g WHERE g.team_id=t.team_id AND g.account_id=actor AND g.resource_kind=kind AND g.resource_id=source AND g.active AND g.permission IN ('use','manage')) END)::text
 FROM teams t JOIN team_members member ON member.team_id=t.team_id AND member.account_id=actor AND member.active
 JOIN team_resource_bindings b ON b.team_id=t.team_id AND b.resource_kind=CASE WHEN kind IN ('automatic','lan_service','exit') THEN 'machine' ELSE kind END
  AND b.resource_id=CASE WHEN kind IN ('automatic','lan_service','exit') THEN machine ELSE source END AND b.active
 WHERE t.team_id=team AND t.deleted_at IS NULL
 ) END;
$$;
-- +goose StatementEnd

-- 1285's function; new: a team's machine whose adder's account ended.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_lan_service_authorities(actor text, machine text, service text, port integer, lan_address text DEFAULT NULL)
    RETURNS TABLE(source_kind text, source_id text, source_generation bigint, team_id text)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH host AS (
 SELECT m.id, m.user_id, m.owner_team_id, n.id AS service_id, n.owner_team_id AS service_team FROM machine_port_names n
 JOIN user_machines m ON m.id = n.machine_id JOIN users owner ON owner.id = m.user_id AND (owner.status = 'active' OR m.owner_team_id IS NOT NULL)
 WHERE n.id = service AND m.id = machine AND n.kind <> 'port'
 AND machine_lan_service_authorities.port BETWEEN 1 AND 65535
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.state NOT IN ('pending', 'revoked', 'deleted') AND m.seat_state = 'occupied'
 AND EXISTS(SELECT 1 FROM users u WHERE u.id = actor AND u.status = 'active')
 )
 SELECT 'lan_service'::text, h.service_id, 1::bigint, h.service_team FROM host h
 WHERE service_reach_allowed(actor, h.service_team, h.service_id, machine_lan_service_authorities.port, lan_address);
$$;
-- +goose StatementEnd

-- 1263's, of a team's machine whoever added it.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_exit_authorities(actor text, machine text)
    RETURNS TABLE(source_kind text, source_id text, source_generation bigint, team_id text)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH host AS (
 SELECT m.id, m.user_id, m.owner_team_id, o.team_id AS offered_in FROM machine_exit_offers o JOIN user_machines m ON m.id = o.machine_id
 JOIN users owner ON owner.id = m.user_id AND (owner.status = 'active' OR m.owner_team_id IS NOT NULL)
 WHERE o.machine_id = machine
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.state NOT IN ('pending', 'revoked', 'deleted') AND m.seat_state = 'occupied'
 AND EXISTS(SELECT 1 FROM users u WHERE u.id = actor AND u.status = 'active')
 )
 SELECT 'exit'::text, h.id, 1::bigint, NULL::text FROM host h WHERE h.offered_in IS NULL AND h.owner_team_id IS NULL AND h.user_id = actor
 UNION ALL
 SELECT 'exit', h.id, 1, h.offered_in FROM host h WHERE h.offered_in IS NOT NULL AND team_exit_node_allowed(actor, h.offered_in, h.id);
$$;
-- +goose StatementEnd

-- 486's, of a team's machine whoever added it: its tunnels are stored under that account, also once it has left the team, and
-- no edge was allowed to serve them then.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.node_workspace_edge_candidate(wanted_node text, wanted_account text, wanted_team text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
BEGIN
 RETURN (SELECT (wanted_team IS NULL OR EXISTS(SELECT 1 FROM paperboat.team_members member WHERE member.team_id=wanted_team AND member.account_id=wanted_account AND member.active)
  OR EXISTS(SELECT 1 FROM paperboat.user_machines m WHERE m.user_id=wanted_account AND m.owner_team_id=wanted_team AND m.deleted_at IS NULL AND m.revoked_at IS NULL))
 AND paperboat.node_edge_eligible_core(wanted_node,wanted_account,wanted_team));
END
$function$;
-- +goose StatementEnd

-- 837's view; new: a team's machine whose adder's account ended.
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
     JOIN paperboat.users owner ON (((owner.id = i.owner_account_id) AND ((owner.status = 'active'::text) OR (m.owner_team_id IS NOT NULL)))))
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

-- A machine that changes hands leaves its browser ports behind: a person's do not become the team's, nor a team's a person's.
-- +goose StatementBegin
CREATE FUNCTION paperboat.end_browser_ports_of_moved_machine() RETURNS trigger
 LANGUAGE plpgsql
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
DECLARE ended text[];
BEGIN
 WITH gone AS (UPDATE lazy_access_policies p SET deleted_at = now(), updated_at = now(), generation = p.generation + 1
  WHERE p.machine_id = NEW.id AND p.deleted_at IS NULL RETURNING p.id)
 SELECT array_agg(gone.id) INTO ended FROM gone;
 UPDATE team_resource_grants g SET active = false, generation = g.generation + 1 WHERE g.resource_kind = 'lazy_policy' AND g.resource_id = ANY(ended) AND g.active;
 UPDATE team_resource_bindings b SET active = false, generation = b.generation + 1 WHERE b.resource_kind = 'lazy_policy' AND b.resource_id = ANY(ended) AND b.active;
 RETURN NULL;
END
$function$;
-- +goose StatementEnd
CREATE TRIGGER user_machines_end_browser_ports AFTER UPDATE OF owner_team_id ON paperboat.user_machines
 FOR EACH ROW WHEN (OLD.owner_team_id IS DISTINCT FROM NEW.owner_team_id) EXECUTE FUNCTION paperboat.end_browser_ports_of_moved_machine();

-- +goose Down
-- Forward only (zero users).
SELECT 1;
