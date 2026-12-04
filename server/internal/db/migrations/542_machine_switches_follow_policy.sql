-- +goose Up
-- The policy is the one way to turn a service off (540). Two parts finish that:
-- 1. user_machines.configured_capabilities becomes what the machine's home policy leaves on for everyone (a src ["*"]
--    deny turns it off), recomputed by the server whenever that can change: a policy save (teams.policy_store), a
--    machine created or moved to another owner (trigger below). Every check that reads the column (shared terminals,
--    files, previews and tunnels, the session-revoke and peer-refresh triggers that fire on its change) then enforces
--    a machine-wide deny with no copy of the rule. Nothing else writes these names any more.
-- 2. The owner-only paths that never read it check the deny themselves: private access (machine_service_authorities),
--    the publisher host check and the owner branch of the preview and tunnel management decisions.
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin
CREATE FUNCTION paperboat.machine_switches(machine text, current text[]) RETURNS text[]
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT ARRAY(SELECT DISTINCT c FROM unnest(
   array_remove(array_remove(array_remove(array_remove(array_remove(array_remove(coalesce(current, '{}'::text[]),
     'terminal_host'), 'session_host'), 'ssh_host'), 'file_receive'), 'preview_launch'), 'tunnel_host')
   || CASE WHEN machine_policy_denies('', machine, 'terminal') THEN '{}'::text[] ELSE ARRAY['terminal_host','session_host'] END
   || CASE WHEN machine_policy_denies('', machine, 'managed_ssh') THEN '{}'::text[] ELSE ARRAY['ssh_host'] END
   || CASE WHEN machine_policy_denies('', machine, 'files') THEN '{}'::text[] ELSE ARRAY['file_receive'] END
   || CASE WHEN machine_policy_denies('', machine, 'preview_manage') THEN '{}'::text[] ELSE ARRAY['preview_launch'] END
   || CASE WHEN machine_policy_denies('', machine, 'tunnel_manage') THEN '{}'::text[] ELSE ARRAY['tunnel_host'] END) c ORDER BY c);
$$;
-- +goose StatementEnd

-- Recompute the switches of the given machines; writes only rows that change. Not updated_at: preview leases read it as owner liveness.
-- +goose StatementBegin
CREATE FUNCTION paperboat.refresh_machine_switches(machines text[]) RETURNS void
    LANGUAGE sql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 UPDATE user_machines m SET configured_capabilities = machine_switches(m.id, m.configured_capabilities), version = version + 1
 WHERE m.id = ANY(machines) AND m.deleted_at IS NULL AND m.revoked_at IS NULL
   AND m.configured_capabilities IS DISTINCT FROM machine_switches(m.id, m.configured_capabilities);
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION paperboat.refresh_machine_switches_row() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.refresh_machine_switches(ARRAY[NEW.id]);
  RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_service_authorities(actor text, machine text, port integer) RETURNS TABLE(source_kind text, source_id text, source_generation bigint, team_id text)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH host AS (
 SELECT m.* FROM user_machines m JOIN users owner ON owner.id=m.user_id AND owner.status='active'
 WHERE m.id=machine AND port BETWEEN 1 AND 65535 AND m.revoked_at IS NULL AND m.deleted_at IS NULL
 AND m.state NOT IN ('pending','revoked','deleted') AND m.seat_state='occupied'
 AND EXISTS(SELECT 1 FROM users u WHERE u.id=actor AND u.status='active')
 AND NOT machine_policy_denies(actor, m.id, 'private_access')
 ), explicit AS (
 SELECT 'lazy_policy'::text kind,p.id,p.generation,p.account_id,p.access_mode,NULL::text owner_team_id FROM host m JOIN lazy_access_policies p ON p.machine_id=m.id
 WHERE p.authorization_source='explicit' AND p.installation_generation=m.installation_generation AND p.deleted_at IS NULL AND p.expires_at>now()
 AND p.target_address IN ('127.0.0.1:'||port,'[::1]:'||port)
 UNION ALL
 SELECT 'tunnel',t.id,r.generation,t.account_id,t.access_mode,t.owner_team_id FROM host m JOIN tunnels t ON t.created_by_host_id=m.id JOIN tunnel_routes r ON r.tunnel_id=t.id
 WHERE t.account_id=m.user_id AND t.desired_state='active' AND t.deleted_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>now())
 AND r.protocol='private_tcp' AND r.desired_state='active' AND r.deleted_at IS NULL AND r.origin_address IN ('127.0.0.1:'||port,'[::1]:'||port)
 )
 SELECT e.kind,e.id,e.generation,NULL::text FROM explicit e CROSS JOIN host m
 WHERE m.owner_team_id IS NULL AND m.user_id=actor AND e.account_id=m.user_id AND e.access_mode='private' AND e.owner_team_id IS NULL
 UNION ALL
 SELECT e.kind,e.id,e.generation,b.team_id FROM explicit e CROSS JOIN host m
 JOIN team_resource_bindings b ON b.resource_kind=e.kind AND b.resource_id=e.id AND b.owner_account=m.user_id AND b.active
 JOIN teams t ON t.team_id=b.team_id AND t.deleted_at IS NULL
 JOIN team_members member ON member.team_id=b.team_id AND member.account_id=actor AND member.active
 JOIN team_resource_grants g ON g.team_id=b.team_id AND g.account_id=actor AND g.resource_kind=e.kind AND g.resource_id=e.id AND g.active AND g.permission IN ('use','manage')
 WHERE team_paid_entitled(b.team_id) AND (e.owner_team_id IS NULL OR e.owner_team_id=b.team_id) AND (e.owner_team_id=b.team_id OR (m.owner_team_id IS NULL AND e.access_mode='team') OR m.owner_team_id=b.team_id)
 UNION ALL
 SELECT 'automatic',m.id,m.machine_service_policy_generation,NULL::text FROM host m
 WHERE (port IN (80,443) OR port>=1024) AND m.owner_team_id IS NULL AND m.user_id=actor AND m.personal_auto_enabled
 UNION ALL
 SELECT 'automatic',m.id,m.machine_service_policy_generation,b.team_id FROM host m
 JOIN team_resource_bindings b ON b.resource_kind='machine' AND b.resource_id=m.id AND b.active
 WHERE team_machine_port_allowed(actor,b.team_id,m.id,port)
 ;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_publisher_host_capability_allowed(actor text, team text, machine text, capability text) RETURNS boolean
LANGUAGE sql STABLE SET search_path TO 'paperboat','pg_catalog' AS $$
 SELECT capability=ANY(ARRAY['preview_manage','tunnel_manage'])
 AND EXISTS(SELECT 1 FROM users WHERE id=actor AND status='active') AND NOT machine_policy_denies(actor, machine, capability) AND CASE WHEN team IS NULL THEN EXISTS(
  SELECT 1 FROM user_machines m WHERE m.id=machine AND m.user_id=actor AND m.owner_team_id IS NULL
   AND m.deleted_at IS NULL AND m.revoked_at IS NULL
 ) ELSE EXISTS(SELECT 1 FROM teams t JOIN team_members member USING(team_id) JOIN user_machines m ON m.id=machine
 WHERE t.team_id=team AND t.deleted_at IS NULL AND NOT t.suspended AND member.account_id=actor AND member.active
 AND ((m.user_id=actor AND m.owner_team_id IS NULL AND m.deleted_at IS NULL AND m.revoked_at IS NULL)
 OR team_machine_capability_allowed(actor,team,machine,capability))) END;
$$;
-- +goose StatementEnd

-- Previews and tunnels on a machine: host_capabilities is the switch column above. The owner keeps managing (stopping)
-- their own previews when previews are denied, since creating one already checks preview_manage; tunnels follow tunnel_host.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_preview_management_decision(actor text, team text, preview_id text, preview_account text,
    preview_team text, access_mode text, host_user text, host_team text, host_capabilities text[], host_manage boolean) RETURNS boolean
LANGUAGE sql STABLE AS $$
 SELECT (CASE WHEN team IS NULL THEN preview_team IS NULL AND preview_account=actor AND host_team IS NULL AND host_user=actor
  ELSE (host_capabilities @> ARRAY['preview_launch']::text[] OR (preview_account=actor AND host_user=actor AND host_team IS NULL))
   AND (access_mode IN ('private','team') OR (preview_account=actor AND host_user=actor AND host_team IS NULL))
   AND (preview_team=team OR (preview_team IS NULL AND paperboat.preview_bound_to_team(team, preview_id, preview_account))) END)
  AND (team IS NULL OR coalesce(host_manage, false));
$$;

-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.preview_management_decision(actor text, preview_id text, preview_account text, preview_team text,
    access_mode text, host_user text, host_team text, host_capabilities text[], team_host_manage boolean, host_manage boolean) RETURNS boolean
LANGUAGE sql STABLE AS $$
 SELECT (preview_team IS NOT NULL AND paperboat.workspace_preview_management_decision(actor, preview_team, preview_id, preview_account, preview_team,
   access_mode, host_user, host_team, host_capabilities, team_host_manage))
  OR (preview_team IS NULL AND ((preview_account=actor AND host_team IS NULL AND host_user=actor)
   OR (access_mode IN ('private','team') AND host_capabilities @> ARRAY['preview_launch']::text[] AND coalesce(host_manage, false))));
$$;

-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_tunnel_management_decision(actor text, team text, tunnel_id text, tunnel_account text, tunnel_team text, access_mode text, host_user text, host_team text, host_capabilities text[], host_manage boolean)
 RETURNS boolean
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 SELECT (CASE WHEN team IS NULL THEN tunnel_team IS NULL AND tunnel_account=actor AND host_team IS NULL AND host_user=actor AND host_capabilities @> ARRAY['tunnel_host']::text[]
  ELSE (host_capabilities @> ARRAY['tunnel_host']::text[] OR (tunnel_account=actor AND host_user=actor AND host_team IS NULL))
   AND (access_mode IN ('private','team') OR (tunnel_account=actor AND host_user=actor AND host_team IS NULL))
   AND (tunnel_team=team OR (tunnel_team IS NULL AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id=team
    AND b.resource_kind='tunnel' AND b.resource_id=tunnel_id AND b.owner_account=tunnel_account AND b.active))) END)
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
 SELECT (tunnel_team IS NOT NULL AND workspace_tunnel_management_decision(actor, tunnel_team, tunnel_id, tunnel_account, tunnel_team,
   access_mode, host_user, host_team, host_capabilities, team_host_manage))
  OR (tunnel_team IS NULL AND ((tunnel_account=actor AND host_team IS NULL AND host_user=actor AND host_capabilities @> ARRAY['tunnel_host']::text[])
   OR (access_mode IN ('private','team') AND NOT deleted AND host_capabilities @> ARRAY['tunnel_host']::text[]
    AND coalesce(host_manage, false))));
$function$;
-- +goose StatementEnd
-- +goose Down
-- Forward only: the switch this replaces no longer exists.
