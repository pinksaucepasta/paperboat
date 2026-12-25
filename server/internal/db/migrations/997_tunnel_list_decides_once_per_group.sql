-- +goose Up
-- 837's list of tunnels asked the permission functions twice for every tunnel, before the page was cut: 5 seconds for the
-- 6,600 temporary tunnels a team keeps in its history. Tunnels alike in all the decision reads now share one, and tunnels of
-- other workspaces are left out before any permission is looked up.
-- The two decisions keep their plans between calls, as 590 has it for the functions they
-- call (0.25 ms became 0.05). The answers are the same.
SET LOCAL lock_timeout = '5s';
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
   AND (access_mode IN ('private','team') OR (tunnel_account=actor AND host_user=actor AND host_team IS NULL))
   AND (tunnel_team=team OR (tunnel_team IS NULL AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id=team
    AND b.resource_kind='tunnel' AND b.resource_id=$3 AND b.owner_account=tunnel_account AND b.active))) END)
  AND (team IS NULL OR coalesce(host_manage, false)));
END
$function$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.tunnel_management_decision(actor text, tunnel_id text, tunnel_account text, tunnel_team text, access_mode text, deleted boolean, host_user text, host_team text, host_capabilities text[], team_host_manage boolean, host_manage boolean)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT (tunnel_team IS NOT NULL AND workspace_tunnel_management_decision(actor, tunnel_team, $2, tunnel_account, tunnel_team,
   access_mode, host_user, host_team, host_capabilities, team_host_manage))
  OR (tunnel_team IS NULL AND ((tunnel_account=actor AND host_team IS NULL AND host_user=actor
    AND (host_capabilities @> ARRAY['tunnel_host']::text[] OR EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=$2)))
   OR (access_mode IN ('private','team') AND NOT deleted AND host_capabilities @> ARRAY['tunnel_host']::text[]
    AND coalesce(host_manage, false)))));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.listed_tunnel_ids(actor text, workspace_set boolean, workspace_team text, q text, state text, lifetime text,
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
  SELECT t.id, t.account_id, t.owner_team_id, t.access_mode, t.created_by_host_id AS host_id, t.created_at,
   t.deleted_at IS NOT NULL AS deleted, l.tunnel_id IS NOT NULL AS leased,
   -- Not EXISTS: the planner would hash every tunnel shared with the workspace for the few that have no team.
   CASE WHEN workspace_team IS NOT NULL AND t.owner_team_id IS NULL THEN (SELECT b.active FROM team_resource_bindings AS b
    WHERE b.team_id = workspace_team AND b.resource_kind = 'tunnel' AND b.resource_id = t.id AND b.owner_account = t.account_id AND b.active LIMIT 1) END AS bound
  FROM tunnels AS t LEFT JOIN tunnel_leases AS l ON l.tunnel_id = t.id
  WHERE t.created_by_host_id IN (SELECT hosts.id FROM hosts)
    AND (t.account_id = actor OR t.access_mode IN ('private', 'team'))
    -- What workspace_tunnel_management_decision asks of the tunnel's own row, before any permission is looked up.
    AND (NOT workspace_set OR CASE WHEN workspace_team IS NULL THEN t.owner_team_id IS NULL AND t.account_id = actor
     ELSE t.owner_team_id = workspace_team OR t.owner_team_id IS NULL END)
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
 ), groups AS MATERIALIZED (
  -- The decisions below read of a tunnel its owner, team, access, machine and whether it is deleted, temporary or shared with
  -- the workspace: tunnels alike in all of these get one decision, on any one of them.
  SELECT c.account_id, c.owner_team_id, c.access_mode, c.host_id, c.deleted, min(c.id) AS one,
   array_agg(c.id) AS ids, array_agg(c.created_at) AS created
  FROM candidates AS c GROUP BY c.account_id, c.owner_team_id, c.access_mode, c.host_id, c.deleted, c.leased, c.bound
 ), used AS MATERIALIZED (
  SELECT m.* FROM user_machines AS m WHERE m.deleted_at IS NULL AND m.id = ANY(ARRAY(SELECT g.host_id FROM groups AS g))
 ), host_rights AS MATERIALIZED (
  SELECT m.id, machine_capability_allowed(actor, m.id, 'tunnel_manage') AS manage FROM used AS m
  WHERE m.id IN (SELECT g.host_id FROM groups AS g WHERE g.owner_team_id IS NULL)
 ), team_rights AS MATERIALIZED (
  SELECT t.id, t.team_id, workspace_publisher_host_capability_allowed(actor, t.team_id, t.id, 'tunnel_manage') AS manage
  FROM (SELECT g.host_id AS id, g.owner_team_id AS team_id FROM groups AS g WHERE g.owner_team_id IS NOT NULL
   UNION SELECT m.id, workspace_team FROM used AS m WHERE workspace_team IS NOT NULL) AS t
 )
 SELECT x.id FROM groups AS g JOIN used AS m ON m.id = g.host_id
  LEFT JOIN host_rights AS h ON h.id = m.id
  LEFT JOIN team_rights AS own ON own.id = m.id AND own.team_id = g.owner_team_id
  LEFT JOIN team_rights AS ws ON ws.id = m.id AND ws.team_id = workspace_team
  CROSS JOIN LATERAL unnest(g.ids, g.created) AS x(id, created_at)
 WHERE tunnel_management_decision(actor, g.one, g.account_id, g.owner_team_id, g.access_mode, g.deleted, m.user_id,
   m.owner_team_id, m.configured_capabilities, own.manage, h.manage)
  -- For the workspace's own tunnel that was this very decision.
  AND (NOT workspace_set OR g.owner_team_id = workspace_team OR workspace_tunnel_management_decision(actor, workspace_team, g.one,
   g.account_id, g.owner_team_id, g.access_mode, m.user_id, m.owner_team_id, m.configured_capabilities, ws.manage))
 ORDER BY x.created_at DESC, x.id DESC
 LIMIT row_limit;
END $$;
-- +goose StatementEnd

-- +goose Down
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
-- +goose StatementEnd
-- +goose StatementBegin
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
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.listed_tunnel_ids(actor text, workspace_set boolean, workspace_team text, q text, state text, lifetime text,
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
