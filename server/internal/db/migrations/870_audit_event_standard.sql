-- +goose Up
-- One event per action, in the shape the industry's audit logs share (WorkOS, GitHub, Google Cloud, OCSF): who, what, to
-- what, from where, the result, why, and before and after. New here:
--   note     an operator's own words. Customers never see it; reason is a refusal's code or the words a customer was sent.
--   result   also "failed": the server broke off, and the change may have happened
--   targets  what the event is also about: [{"type","id","name"}], besides resource_type, resource_id and its name
--   changes  settings that changed: [{"field","before","after"}], never a secret
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.audit_events ADD COLUMN note text, ADD COLUMN targets jsonb, ADD COLUMN changes jsonb;
ALTER TABLE paperboat.audit_events DROP CONSTRAINT audit_events_reason_check, DROP CONSTRAINT audit_events_result_check;
ALTER TABLE paperboat.audit_events
 ADD CONSTRAINT audit_events_result_known CHECK (result IN ('success', 'denied', 'failed')) NOT VALID,
 ADD CONSTRAINT audit_events_reason_length CHECK (reason IS NULL OR length(reason) <= 500) NOT VALID,
 ADD CONSTRAINT audit_events_note_length CHECK (note IS NULL OR length(note) <= 500) NOT VALID;

-- +goose StatementBegin
-- The actor's email when the event happened: a customer's or an operator's.
CREATE OR REPLACE FUNCTION paperboat.snapshot_audit_actor() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 NEW.actor_email := NULL;
 IF NEW.actor_type='admin' THEN
  SELECT o.email INTO NEW.actor_email FROM paperboat.operator_accounts o WHERE o.id=NEW.actor_user_id;
 ELSIF NEW.actor_user_id IS NOT NULL THEN
  SELECT u.primary_email INTO NEW.actor_email FROM paperboat.users u WHERE u.id=NEW.actor_user_id;
 END IF;
 IF NEW.result='success' AND NEW.event_type LIKE '%.denied' THEN
  NEW.result := 'denied';
 END IF;
 RETURN NEW;
END $$;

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

-- Migration 211's function with the machine's event under its new name.
CREATE OR REPLACE FUNCTION paperboat.revoke_machine_environment() RETURNS trigger
LANGUAGE plpgsql SET search_path TO paperboat,pg_catalog AS $$
BEGIN
 UPDATE control_environments SET desired_state='revoked',revoked_at=coalesce(revoked_at,now()),
  desired_version=desired_version+1,updated_at=now()
 WHERE id=NEW.environment_id AND desired_state<>'revoked';
 UPDATE control_helpers SET state='revoked',revoked_at=now(),updated_at=now()
 WHERE environment_id=NEW.environment_id AND state IN ('pending','active') AND revoked_at IS NULL;
 UPDATE control_helper_enrollments SET state='revoked',revoked_at=now()
 WHERE environment_id=NEW.environment_id AND state='pending' AND revoked_at IS NULL;
 UPDATE control_connector_generations SET state='revoked',revoked_at=now(),version=version+1,updated_at=now()
 WHERE environment_id=NEW.environment_id AND state IN ('pending','admitted','draining') AND revoked_at IS NULL;
 UPDATE control_routes SET desired_state=CASE WHEN applied_node_id IS NULL THEN 'detached' ELSE 'detaching' END,
  desired_revision=desired_revision+1,version=version+1,updated_at=now()
 WHERE environment_id=NEW.environment_id AND desired_state NOT IN ('detaching','detached');
 PERFORM revoke_config_sync_for_environment(NEW.environment_id);
 UPDATE cli_client_sessions SET state='revoked',revoked_at=coalesce(revoked_at,now()),
  revocation_reason=coalesce(revocation_reason,'machine_removed'),version=version+1
 WHERE user_machine_id=NEW.id AND state='active';
 UPDATE cli_access_tokens SET revoked_at=coalesce(revoked_at,now())
 WHERE cli_client_session_id IN (SELECT id FROM cli_client_sessions WHERE user_machine_id=NEW.id);
 UPDATE cli_refresh_tokens SET state='revoked',revoked_at=coalesce(revoked_at,now())
 WHERE cli_client_session_id IN (SELECT id FROM cli_client_sessions WHERE user_machine_id=NEW.id) AND state<>'revoked';
 UPDATE user_machine_access_sessions SET state='revoked',revoked_at=coalesce(revoked_at,now()),
  revocation_reason=coalesce(revocation_reason,'user_machine_revoked'),updated_at=now()
 WHERE user_machine_id=NEW.id AND state='active';
 INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,idempotency_key,metadata)
 VALUES('event_'||gen_random_uuid()::text,NEW.user_id,'system','machine.revoked','user_machine',NEW.id,
  'machine.revoked:'||NEW.id,jsonb_build_object('alias',NEW.alias))
 ON CONFLICT(event_type,resource_type,resource_id,idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING;
 RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
