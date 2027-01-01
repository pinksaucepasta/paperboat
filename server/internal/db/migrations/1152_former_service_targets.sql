-- +goose Up
-- The addresses a followed device, and the apps on it, had before (sighting.go). A deny keeps them closed until another card
-- is seen there: a move is told by a card anyone on that network can imitate, and must not open the device it left.
-- service_id has no foreign key: a deny outlives the service it names.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.machine_service_former_targets (
    service_id text NOT NULL,
    machine_id text NOT NULL REFERENCES paperboat.user_machines(id) ON DELETE CASCADE,
    kind text NOT NULL,
    target text NOT NULL,
    port integer,
    mac macaddr NOT NULL,
    PRIMARY KEY (service_id, target)
);
CREATE INDEX machine_service_former_targets_machine ON paperboat.machine_service_former_targets(machine_id);

-- 1109's, with the former targets.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.service_policy_ports(actor text, policy bigint, actor_role text, service text, machine text, want_deny boolean)
    RETURNS int4multirange
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT coalesce(range_agg(CASE WHEN r.service_kind = 'host_port' THEN r.ports * int4range(r.service_port, r.service_port, '[]') ELSE r.ports END), '{}'::int4multirange) FROM workspace_policy_rules r
  WHERE r.policy_id = policy AND r.action = 'private_access' AND r.deny = want_deny
   AND ((r.target_kind = 'service' AND (r.target_id = service OR (want_deny AND r.service_machine = machine AND EXISTS(SELECT 1 FROM machine_port_names n
      LEFT JOIN machine_port_names named ON named.id = r.target_id -- where the service is now, else what it was
      WHERE n.id = service AND service_target_closes(coalesce(named.kind, r.service_kind), coalesce(named.target, r.service_target),
       coalesce(named.port, r.service_port), n.kind, n.target, n.port))
      OR want_deny AND r.service_machine = machine AND EXISTS(SELECT 1 FROM machine_port_names n JOIN machine_service_former_targets f ON f.service_id = r.target_id
       WHERE n.id = service AND service_target_closes(f.kind, f.target, f.port, n.kind, n.target, n.port))))) OR (r.target_kind = 'machine_services' AND r.target_id = machine)
     OR r.target_kind = 'all_services')
   AND (r.subject_kind = 'all' OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = actor_role OR (r.subject_id = 'admin' AND actor_role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = policy AND g.group_name = r.subject_id
      AND g.account_id = actor))));
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.service_denies(actor text, team text, machine text, port integer) RETURNS TABLE(kind text, target text)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY WITH p AS (
  SELECT w.id, 'owner'::text AS role FROM workspace_policies w JOIN user_machines m ON m.user_id = w.owner_account AND m.owner_team_id IS NULL
   WHERE service_denies.team IS NULL AND w.owner_account = service_denies.actor AND m.id = service_denies.machine
  UNION ALL
  SELECT w.id, CASE WHEN t.owner_account = service_denies.actor THEN 'owner' ELSE member.role END FROM workspace_policies w
   JOIN teams t ON t.team_id = w.team_id
   JOIN team_members member ON member.team_id = t.team_id AND member.account_id = service_denies.actor AND member.active
   WHERE w.team_id = service_denies.team
 ), r AS (
  SELECT r.* FROM p JOIN workspace_policy_rules r ON r.policy_id = p.id
  WHERE r.action = 'private_access' AND r.deny AND r.ports @> service_denies.port
   AND (r.subject_kind = 'all' OR (r.subject_kind = 'account' AND r.subject_id = service_denies.actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = p.role OR (r.subject_id = 'admin' AND p.role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id
      AND g.account_id = service_denies.actor)))
 )
 SELECT 'port'::text, NULL::text FROM r WHERE r.target_kind = 'all_machines' OR (r.target_kind = 'machine' AND r.target_id = service_denies.machine)
   OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = r.policy_id AND tg.tag = r.target_id
    AND tg.machine_id = service_denies.machine))
 UNION ALL
 SELECT coalesce(n.kind, r.service_kind), coalesce(n.target, r.service_target) FROM r LEFT JOIN machine_port_names n ON n.id = r.target_id
  WHERE r.target_kind = 'service' AND r.service_machine = service_denies.machine
   AND coalesce(coalesce(n.port, r.service_port) = service_denies.port, true)
 UNION ALL
 SELECT n.kind, n.target FROM r JOIN machine_port_names n ON n.machine_id = service_denies.machine AND (n.scope = 'machine' OR n.kind <> 'port')
  WHERE (r.target_kind = 'all_services' OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id))
   AND coalesce(n.port = service_denies.port, true)
 UNION ALL
 SELECT f.kind, f.target FROM r JOIN machine_service_former_targets f ON f.machine_id = service_denies.machine
  WHERE coalesce(f.port = service_denies.port, true) AND CASE r.target_kind WHEN 'service' THEN r.target_id = f.service_id
    WHEN 'all_services' THEN EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = f.service_id)
    WHEN 'machine_services' THEN r.target_id = f.machine_id AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = f.service_id) ELSE false END;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
