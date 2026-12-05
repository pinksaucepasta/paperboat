-- +goose Up
SET lock_timeout = '5s';
-- Activity scope: as 147, plus selfhost_installation events (a removed relay or edge shows in its team's or account's
-- feed; Paperboat's own global nodes stay out of every workspace feed).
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
  SELECT coalesce('team:'||t.owner_team_id,'personal:'||t.owner_account),m.id,m.alias,coalesce(t.title,t.name)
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

-- +goose Down
SET lock_timeout = '5s';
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
  SELECT coalesce('team:'||t.owner_team_id,'personal:'||t.owner_account),m.id,m.alias,coalesce(t.title,t.name)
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
 ELSIF NEW.resource_type='user' THEN
  SELECT 'personal:'||u.id INTO NEW.activity_workspace_id FROM paperboat.users u WHERE u.id=NEW.resource_id;
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
