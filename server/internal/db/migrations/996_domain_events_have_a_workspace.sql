-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Migration 870's function with one more kind of target: a domain of a workspace, in that workspace's log under its hostname.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.snapshot_activity_scope() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 -- Do not accept a caller-supplied activity scope. A target's name may come from the caller, for what has no table to read
 -- it from (a hostname, an IP range, a region that is deleted in the same transaction).
 NEW.activity_workspace_id := NULL;
 NEW.activity_machine_id := NULL;
 NEW.activity_machine_name := NULL;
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
 ELSIF NEW.resource_type='tunnel' THEN
  SELECT coalesce('team:'||t.owner_team_id,'personal:'||t.account_id),m.id,m.alias,t.name
  INTO NEW.activity_workspace_id,NEW.activity_machine_id,NEW.activity_machine_name,NEW.activity_target_name
  FROM paperboat.tunnels t LEFT JOIN paperboat.user_machines m ON m.id=t.created_by_host_id WHERE t.id=NEW.resource_id;
 ELSIF NEW.resource_type='team' THEN
  SELECT 'team:'||t.team_id,t.display_name INTO NEW.activity_workspace_id,NEW.activity_target_name
  FROM paperboat.teams t WHERE t.team_id=NEW.resource_id;
 ELSIF NEW.resource_type='workspace_domain' THEN
  -- Removing one writes its event before the row goes.
  SELECT coalesce('team:'||d.owner_team_id,'personal:'||d.account_id),d.hostname INTO NEW.activity_workspace_id,NEW.activity_target_name
  FROM paperboat.workspace_domains d WHERE d.id=NEW.resource_id;
 ELSIF NEW.resource_type='selfhost_installation' THEN
  -- A removed self-hosted relay or edge: its scope and name are in the event (the rows are hard-deleted later).
  NEW.activity_workspace_id := CASE NEW.metadata->>'scope_kind' WHEN 'team' THEN 'team:'||(NEW.metadata->>'scope_id')
   WHEN 'account' THEN 'personal:'||(NEW.metadata->>'scope_id') END;
  NEW.activity_target_name := NEW.metadata->>'name';
 ELSIF NEW.resource_type='user' THEN
  SELECT 'personal:'||u.id INTO NEW.activity_workspace_id FROM paperboat.users u WHERE u.id=NEW.resource_id;
 ELSIF NEW.resource_type='billing_workspace' AND NEW.resource_id LIKE 'team:%' THEN
  SELECT 'team:'||t.team_id,t.display_name INTO NEW.activity_workspace_id,NEW.activity_target_name FROM paperboat.teams t WHERE t.team_id=substr(NEW.resource_id,6);
 ELSIF NEW.resource_type='operator_account' THEN
  SELECT o.email INTO NEW.activity_target_name FROM paperboat.operator_accounts o WHERE o.id=NEW.resource_id;
 END IF;
 -- What staff only looked at or was refused is no part of the customer's log.
 IF NEW.actor_type='admin' AND (NEW.result<>'success' OR NEW.event_type='customer_record.opened') THEN
  NEW.activity_workspace_id := NULL;
 END IF;
 -- Accounts get no name here: readers look their email up, so that it goes when the account is deleted.
 IF NEW.targets IS NOT NULL THEN
  SELECT jsonb_agg(CASE WHEN t.value->>'type'='machine' AND m.id IS NOT NULL THEN t.value||jsonb_build_object('name',m.alias) ELSE t.value END ORDER BY t.ordinality)
  INTO NEW.targets FROM jsonb_array_elements(NEW.targets) WITH ORDINALITY t
  LEFT JOIN paperboat.user_machines m ON t.value->>'type'='machine' AND m.id=t.value->>'id';
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
