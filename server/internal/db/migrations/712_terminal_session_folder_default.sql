-- +goose Up
-- The server no longer knows which folder a terminal starts in or shows (its machine does). Rows made until 719 drops
-- the column hold nothing.
SET lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_terminal_sessions ALTER COLUMN launch_cwd SET DEFAULT '';
-- As 549 and 076, naming a terminal by its name only: 719 drops the title.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.snapshot_activity_scope() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 -- Do not accept a caller-supplied activity scope.
 NEW.activity_workspace_id := NULL;
 NEW.activity_machine_id := NULL;
 NEW.activity_machine_name := NULL;
 NEW.activity_target_name := NULL;
 IF NEW.resource_type='machine_access' THEN
  SELECT d.workspace INTO NEW.activity_workspace_id FROM paperboat.machine_access_decision(NEW.actor_user_id, NEW.resource_id,
   NEW.metadata->>'capability', coalesce((NEW.metadata->>'scope_set')::boolean, false), NEW.metadata->>'scope_team') d;
  SELECT m.id,m.alias,m.alias INTO NEW.activity_machine_id,NEW.activity_machine_name,NEW.activity_target_name
  FROM paperboat.user_machines m WHERE m.id=NEW.resource_id;
 ELSIF NEW.resource_type IN ('machine','user_machine','environment') THEN
  SELECT coalesce('team:'||m.owner_team_id,'personal:'||m.user_id),m.id,m.alias,m.alias
  INTO NEW.activity_workspace_id,NEW.activity_machine_id,NEW.activity_machine_name,NEW.activity_target_name
  FROM paperboat.user_machines m WHERE
  (NEW.resource_type='environment' AND m.environment_id=NEW.resource_id)
  OR (NEW.resource_type<>'environment' AND m.id=NEW.resource_id);
 ELSIF NEW.resource_type='terminal_session' THEN
  SELECT coalesce('team:'||t.owner_team_id,'personal:'||t.owner_account),m.id,m.alias,t.name
  INTO NEW.activity_workspace_id,NEW.activity_machine_id,NEW.activity_machine_name,NEW.activity_target_name
  FROM paperboat.user_machine_terminal_sessions t
  JOIN paperboat.user_machines m ON m.id=t.user_machine_id WHERE t.id=NEW.resource_id;
 ELSIF NEW.resource_type='preview_lease' THEN
  SELECT coalesce('team:'||p.owner_team_id,'personal:'||p.account_id),m.id,m.alias,p.endpoint
  INTO NEW.activity_workspace_id,NEW.activity_machine_id,NEW.activity_machine_name,NEW.activity_target_name
  FROM paperboat.preview_leases p LEFT JOIN paperboat.user_machines m ON m.id=p.owner_machine_id WHERE p.id=NEW.resource_id;
 ELSIF NEW.resource_type='tunnel' THEN
  SELECT coalesce('team:'||t.owner_team_id,'personal:'||t.account_id),m.id,m.alias,t.name
  INTO NEW.activity_workspace_id,NEW.activity_machine_id,NEW.activity_machine_name,NEW.activity_target_name
  FROM paperboat.tunnels t LEFT JOIN paperboat.user_machines m ON m.id=t.created_by_host_id WHERE t.id=NEW.resource_id;
 ELSIF NEW.resource_type='team' THEN
  SELECT 'team:'||t.team_id,t.display_name INTO NEW.activity_workspace_id,NEW.activity_target_name
  FROM paperboat.teams t WHERE t.team_id=NEW.resource_id;
 ELSIF NEW.resource_type='selfhost_installation' THEN
  -- A removed self-hosted relay or edge: its scope and name are in the event (the rows are hard-deleted later).
  NEW.activity_workspace_id := CASE NEW.metadata->>'scope_kind' WHEN 'team' THEN 'team:'||(NEW.metadata->>'scope_id')
   WHEN 'account' THEN 'personal:'||(NEW.metadata->>'scope_id') END;
  NEW.activity_target_name := NEW.metadata->>'name';
 ELSIF NEW.resource_type='user' THEN
  SELECT 'personal:'||u.id INTO NEW.activity_workspace_id FROM paperboat.users u WHERE u.id=NEW.resource_id;
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.snapshot_native_usage_authority() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO paperboat.native_usage_authorities(access_session_id,machine_id,installation_generation,workspace_id,resource_kind,resource_id,resource_name,resource_route_id,machine_name,capabilities,admitted_at,expires_at,retain_until,actor_account_id)
 SELECT NEW.id,m.id,m.installation_generation,
 CASE WHEN pub.id IS NOT NULL THEN coalesce('team:'||pub.owner_team_id,'personal:'||pub.account_id) WHEN t.id IS NOT NULL THEN coalesce('team:'||t.owner_team_id,'personal:'||t.owner_account) ELSE coalesce('team:'||NEW.team_id,'team:'||m.owner_team_id,'personal:'||m.user_id) END,
 CASE WHEN pub.id IS NOT NULL THEN 'tunnel' WHEN NEW.machine_service_source_kind='lazy_policy' THEN 'lazy_policy' WHEN NEW.machine_service_port IS NOT NULL THEN 'machine_service' WHEN t.id IS NOT NULL THEN 'terminal' ELSE 'machine' END,
 coalesce(pub.id,CASE WHEN NEW.machine_service_source_kind='lazy_policy' THEN NEW.machine_service_source_id END,t.id,m.id),
 coalesce(pub.name,CASE WHEN NEW.machine_service_port IS NOT NULL THEN m.alias||':'||NEW.machine_service_port END,t.name,m.alias),
 CASE WHEN NEW.machine_service_port IS NOT NULL THEN 'tcp:'||NEW.machine_service_port ELSE '' END,m.alias,
 CASE WHEN t.id IS NOT NULL AND cardinality(NEW.capabilities)=0 THEN ARRAY['terminal'] ELSE NEW.capabilities END,NEW.created_at,least(NEW.expires_at,coalesce(NEW.revoked_at,NEW.expires_at)),NEW.expires_at+interval '7 days',NEW.user_id
 FROM paperboat.user_machines m
 LEFT JOIN paperboat.user_machine_terminal_sessions t ON t.id=coalesce(NEW.terminal_session_id,nullif(NEW.operation_id,'')) AND t.user_machine_id=m.id
 LEFT JOIN paperboat.tunnels pub ON NEW.machine_service_source_kind='tunnel' AND pub.id=NEW.machine_service_source_id AND pub.created_by_host_id=m.id
 WHERE m.id=NEW.user_machine_id
 ON CONFLICT(access_session_id) DO UPDATE SET
 actor_account_id=coalesce(native_usage_authorities.actor_account_id,EXCLUDED.actor_account_id),
 expires_at=EXCLUDED.expires_at,retain_until=greatest(native_usage_authorities.retain_until,EXCLUDED.retain_until);
 RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose Down
SET lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_terminal_sessions ALTER COLUMN launch_cwd DROP DEFAULT;
