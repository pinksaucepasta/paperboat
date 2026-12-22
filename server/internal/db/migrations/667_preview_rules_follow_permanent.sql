-- +goose Up
-- A rule that names a preview goes on applying to the tunnel the preview was made permanent as (660): the tunnel has a new
-- ID, and a deny on the preview must not be lost with the old one. shared/policy Compiled.Decide is the same evaluation.
-- Otherwise the function is as in 140.
SET LOCAL lock_timeout = '5s';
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
  SELECT account_id, created_by_host_id FROM tunnels WHERE kind = 'tunnel' AND id = resource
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

-- +goose Down
SET LOCAL lock_timeout = '5s';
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
  SELECT account_id, created_by_host_id FROM tunnels WHERE kind = 'tunnel' AND id = resource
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
     OR EXISTS(SELECT 1 FROM mach WHERE r.target_kind = 'all_machines'
       OR (r.target_kind = 'machine' AND r.target_id = mach.id)
       OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = mach.id))))
 )
 SELECT wanted IN ('inspect', 'replay') AND kind IN ('preview', 'tunnel') AND EXISTS(SELECT 1 FROM actor_role)
  AND (EXISTS(SELECT 1 FROM res WHERE owner = actor) OR EXISTS(SELECT 1 FROM mach WHERE personal = actor)
    OR (EXISTS(SELECT 1 FROM matching WHERE NOT deny) AND NOT EXISTS(SELECT 1 FROM matching WHERE deny)));
$$;
-- +goose StatementEnd
