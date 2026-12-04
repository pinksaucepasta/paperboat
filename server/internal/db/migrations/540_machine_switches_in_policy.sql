-- +goose Up
-- One way to turn a service off on a machine: the access policy (user decision 2026-12-04). The per-machine switch
-- (pb machine capabilities) is gone; a deny rule in the machine's home policy (its owner's personal policy, or the
-- owning team's for a team machine) replaces it:
--   src ["*"]           turns the service off on that machine for everyone, the owner and every team included;
--   src the owner       (user, role or group naming the owner of a personal machine) takes it from the owner alone.
-- A deny beats the owner default (prior art: Tailscale applies the tailnet policy to a node's own owner with no bypass,
-- ref/tailscale tailcfg/tailcfg.go:2767 SSHAction.Reject, ssh/tailssh/tailssh.go:389). Only a deny covering every port
-- (together) counts here (shortcut: an owner's partial private_access port deny is not enforced for the owner; upgrade when
-- someone needs per-port self-limits).
SET LOCAL lock_timeout = '5s';

-- 542 derives a tunnel_host switch (tunnel_manage) next to preview_launch, and the switches are copied into the observed
-- column: widen both allowed sets; 547 validates.
ALTER TABLE paperboat.user_machines DROP CONSTRAINT user_machines_configured_capabilities_check,
 ADD CONSTRAINT user_machines_configured_capabilities_check CHECK (configured_capabilities <@ ARRAY['file_receive','preview_launch',
  'tunnel_host','terminal_host','session_host','ssh_host','keep_awake','environment_injection']::text[]) NOT VALID,
 DROP CONSTRAINT user_machines_observed_capabilities_check,
 ADD CONSTRAINT user_machines_observed_capabilities_check CHECK (observed_capabilities <@ ARRAY['file_receive','preview_launch',
  'tunnel_host','terminal_host','session_host','ssh_host','keep_awake','environment_injection','file_transfer_modes',
  'ssh_unreachable']::text[]) NOT VALID,
 -- the switch set machine_switches derives with no deny, in its order: a new machine's insert trigger rewrites nothing
 ALTER COLUMN configured_capabilities SET DEFAULT ARRAY['file_receive','preview_launch','session_host','ssh_host','terminal_host',
  'tunnel_host']::text[];

-- +goose StatementBegin
CREATE FUNCTION paperboat.machine_policy_denies(actor text, machine text, capability text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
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
$$;
-- +goose StatementEnd

-- The owner of a personal machine may do everything on it unless its personal policy denies it.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_capability_allowed(actor text, machine text, capability text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT capability=ANY(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage','private_access']) AND (
  (EXISTS(SELECT 1 FROM user_machines WHERE id=machine AND user_id=actor AND owner_team_id IS NULL AND revoked_at IS NULL AND deleted_at IS NULL)
   -- the owner's personal policy is the home policy: no deny rule for the action there, no deny lookup (lists call this per row)
   AND NOT (EXISTS(SELECT 1 FROM workspace_policies w JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action = capability AND r.deny
     WHERE w.owner_account = actor) AND machine_policy_denies(actor, machine, capability)))
  OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=machine AND team_machine_capability_allowed(actor,b.team_id,machine,capability))
 );
$$;
-- +goose StatementEnd

-- A team rule never reaches past the owner's "off" for the machine (every team check reads this function).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_policy_rule_ports(actor text, team text, machine text, capability text) RETURNS int4multirange
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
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
$$;
-- +goose StatementEnd

-- The machine reports ssh_host itself while managed SSH is on there (there is no separate apply report any more):
-- the observed set is what the heartbeat reports. The two-argument form goes with capabilities_applied, one deploy later.
-- +goose StatementBegin
CREATE FUNCTION paperboat.machine_observed_capabilities(reported text[]) RETURNS text[]
    LANGUAGE sql IMMUTABLE
    AS $$
 SELECT coalesce(array_agg(DISTINCT c ORDER BY c), '{}'::text[]) FROM unnest(coalesce(reported, '{}'::text[])) AS c;
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only: the switch this replaces no longer exists.
