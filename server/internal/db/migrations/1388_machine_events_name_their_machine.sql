-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Migration 1300's function, adding the event's machine to targets when it belongs to one machine (tunnels,
-- terminals, services, config, SSH, updates, network identities, team terminal shares/joins), without changing
-- activity_workspace_id or activity_machine_id so workspace and OnlyOwn visibility cannot widen.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.snapshot_activity_scope() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 machine text;
 machine_owner text;
 machine_team text;
 acting text;
 holder text; -- the person in whose own log it belongs when no machine holds it
 target_machine text;
 target_machine_name text;
BEGIN
 -- Do not accept a caller-supplied activity scope. A target's name may come from the caller, for what has no table to read
 -- it from (a hostname, an IP range, a region that is deleted in the same transaction, a published service).
 NEW.activity_workspace_id := NULL;
 NEW.activity_machine_id := NULL;
 NEW.activity_machine_name := NULL;
 acting := NEW.metadata->>'acting_workspace';
 IF acting IS NOT NULL THEN
  NEW.metadata := NEW.metadata - 'acting_workspace';
 END IF;
 IF NEW.resource_type='machine_access' THEN
  SELECT d.workspace INTO NEW.activity_workspace_id FROM paperboat.machine_access_decision(NEW.actor_user_id, NEW.resource_id,
   NEW.metadata->>'capability', coalesce((NEW.metadata->>'scope_set')::boolean, false), NEW.metadata->>'scope_team') d;
  SELECT m.id,m.alias,m.alias INTO NEW.activity_machine_id,NEW.activity_machine_name,NEW.activity_target_name
  FROM paperboat.user_machines m WHERE m.id=NEW.resource_id;
 ELSIF NEW.resource_type IN ('machine','user_machine','environment','config_environment','machine_ssh_target','machine_ssh_host_key_set',
   'user_machine_maintenance_approval','pairing','helper','peer_endpoint_enrollment','peer_endpoint_certificate','peer_network_identity') THEN
  -- Machine events made by the machine itself stay in its home workspace; actions a user or agent takes with an
  -- authorized acting workspace go into that workspace if the machine belongs to it and the actor is in it.
  machine := CASE
   WHEN NEW.resource_type IN ('machine','user_machine','machine_ssh_target') THEN NEW.resource_id
   WHEN NEW.resource_type IN ('environment','config_environment') THEN
    (SELECT m.id FROM paperboat.user_machines m WHERE m.environment_id=NEW.resource_id LIMIT 1)
   WHEN NEW.resource_type='machine_ssh_host_key_set' THEN
    (SELECT s.user_machine_id FROM paperboat.machine_ssh_host_key_sets s WHERE s.id=NEW.resource_id)
   WHEN NEW.resource_type='user_machine_maintenance_approval' THEN
    (SELECT a.user_machine_id FROM paperboat.user_machine_maintenance_approvals a WHERE a.id=NEW.resource_id)
   WHEN NEW.resource_type='pairing' THEN
    (SELECT p.user_machine_id FROM paperboat.user_machine_pairings p WHERE p.id=NEW.resource_id)
   WHEN NEW.resource_type='helper' THEN
    (SELECT m.id FROM paperboat.control_helpers h JOIN paperboat.user_machines m ON m.environment_id=h.environment_id WHERE h.id=NEW.resource_id LIMIT 1)
   ELSE NEW.metadata->>'endpoint_id' -- a machine's network identity; a CLI's names no machine
  END;
  SELECT coalesce('team:'||m.owner_team_id,'personal:'||m.user_id),m.id,m.alias,m.alias,m.user_id,m.owner_team_id
  INTO NEW.activity_workspace_id,NEW.activity_machine_id,NEW.activity_machine_name,NEW.activity_target_name,machine_owner,machine_team
  FROM paperboat.user_machines m WHERE m.id=machine;
  IF NEW.activity_workspace_id IS NOT NULL AND NEW.actor_type IN ('user','agent') AND NEW.actor_user_id IS NOT NULL AND acting IS NOT NULL THEN
   IF acting = 'personal:'||machine_owner AND machine_team IS NULL AND NEW.actor_user_id = machine_owner THEN
    NEW.activity_workspace_id := acting;
   ELSIF acting LIKE 'team:%' AND (
    machine_team = substr(acting, 6)
    OR (machine_team IS NULL AND EXISTS(
     SELECT 1 FROM paperboat.team_resource_bindings b
     JOIN paperboat.teams t ON t.team_id = b.team_id
     JOIN paperboat.team_members tm ON tm.team_id = b.team_id
     WHERE b.team_id = substr(acting, 6) AND b.resource_kind = 'machine' AND b.resource_id = NEW.activity_machine_id AND b.active
      AND t.deleted_at IS NULL AND NOT t.suspended
      AND tm.account_id = NEW.actor_user_id AND tm.active
    ))
   ) THEN
    NEW.activity_workspace_id := acting;
   END IF;
  END IF;
  IF NEW.activity_workspace_id IS NULL AND NEW.resource_type='pairing' THEN
   -- No machine yet: the team it is for, else who asked for it.
   SELECT coalesce('team:'||p.workspace_team_id,'personal:'||coalesce(p.bootstrap_owner_account,p.approved_by_user_id,NEW.actor_user_id))
   INTO NEW.activity_workspace_id FROM paperboat.user_machine_pairings p WHERE p.id=NEW.resource_id;
  ELSIF NEW.activity_workspace_id IS NULL THEN
   holder := CASE
    WHEN NEW.resource_type='helper' THEN
     (SELECT e.owner_user_id FROM paperboat.control_helpers h JOIN paperboat.control_environments e ON e.id=h.environment_id WHERE h.id=NEW.resource_id)
    WHEN NEW.resource_type IN ('peer_endpoint_enrollment','peer_endpoint_certificate','peer_network_identity') THEN NEW.actor_user_id
   END;
   NEW.activity_workspace_id := 'personal:'||holder;
  END IF;
 ELSIF NEW.resource_type='terminal_session' THEN
  SELECT coalesce('team:'||t.owner_team_id,'personal:'||t.owner_account),m.id,m.alias,t.name
  INTO NEW.activity_workspace_id,NEW.activity_machine_id,NEW.activity_machine_name,NEW.activity_target_name
  FROM paperboat.user_machine_terminal_sessions t
  JOIN paperboat.user_machines m ON m.id=t.user_machine_id WHERE t.id=NEW.resource_id;
 ELSIF NEW.resource_type IN ('tunnel','operation') THEN
  SELECT coalesce('team:'||t.owner_team_id,'personal:'||t.account_id),m.id,m.alias,t.name
  INTO NEW.activity_workspace_id,NEW.activity_machine_id,NEW.activity_machine_name,NEW.activity_target_name
  FROM paperboat.tunnels t LEFT JOIN paperboat.user_machines m ON m.id=t.created_by_host_id
  WHERE t.id=CASE WHEN NEW.resource_type='tunnel' THEN NEW.resource_id ELSE
   (SELECT coalesce(r.tunnel_id,d.tunnel_id,o.resource_id) FROM paperboat.operations o
    LEFT JOIN paperboat.tunnel_routes r ON o.resource_kind='route' AND r.id=o.resource_id
    LEFT JOIN paperboat.tunnel_domains d ON o.resource_kind='domain_binding' AND d.id=o.resource_id
    WHERE o.id=NEW.resource_id) END;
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
 ELSIF NEW.resource_type='recipe' THEN
  SELECT coalesce('team:'||r.team_id,'personal:'||r.account_id),r.name INTO NEW.activity_workspace_id,NEW.activity_target_name
  FROM paperboat.recipes r WHERE r.id=NEW.resource_id;
 ELSIF NEW.resource_type='environment_vault' THEN
  SELECT coalesce('team:'||v.team_id,'personal:'||v.owner_account),v.name INTO NEW.activity_workspace_id,NEW.activity_target_name
  FROM paperboat.environment_named_vaults v WHERE v.id=NEW.resource_id;
 ELSIF NEW.resource_type='api_token' THEN
  SELECT coalesce('team:'||k.team_id,'personal:'||k.account_id),k.name INTO NEW.activity_workspace_id,NEW.activity_target_name
  FROM paperboat.api_tokens k WHERE k.id=NEW.resource_id;
 ELSIF NEW.resource_type='machine_service' THEN
  -- An unpublished service is gone: its writer names the workspace it authorized, as team:<id> or personal:<account>.
  NEW.activity_workspace_id := NEW.metadata->>'workspace';
  SELECT m.id,m.alias INTO NEW.activity_machine_id,NEW.activity_machine_name
  FROM paperboat.user_machines m WHERE m.id=NEW.metadata->>'machine_id';
 ELSIF NEW.resource_type='client_session' THEN
  -- A sign-in by a recipe or an API token is in that one's workspace, every other in the person's own log.
  SELECT coalesce('team:'||coalesce(r.team_id,k.team_id),'personal:'||s.user_id),coalesce(r.name,k.name)
  INTO NEW.activity_workspace_id,NEW.activity_target_name
  FROM paperboat.cli_client_sessions s
  LEFT JOIN paperboat.recipes r ON r.id=s.recipe_id
  LEFT JOIN paperboat.api_tokens k ON k.id=NEW.metadata->>'api_token_id'
  WHERE s.id=NEW.resource_id;
 ELSIF NEW.resource_type IN ('user','account','workspace_policy','personal_recording','personal_inbox','personal_bucket') THEN
  SELECT 'personal:'||u.id INTO NEW.activity_workspace_id FROM paperboat.users u WHERE u.id=NEW.resource_id;
 ELSIF NEW.resource_type IN ('device_grant','account_e2ee_root','diagnostic_upload','support_reference','private_access') THEN
  -- The person's own. What nobody is signed in for yet (a computer that only asked to be added) is in no log.
  NEW.activity_workspace_id := 'personal:'||NEW.actor_user_id;
 ELSIF NEW.resource_type='config_repository' THEN
  NEW.activity_workspace_id := 'personal:'||(SELECT c.owner_user_id FROM paperboat.control_config_repositories c WHERE c.id=NEW.resource_id);
 ELSIF NEW.resource_type='billing_workspace' AND NEW.resource_id LIKE 'team:%' THEN
  SELECT 'team:'||t.team_id,t.display_name INTO NEW.activity_workspace_id,NEW.activity_target_name FROM paperboat.teams t WHERE t.team_id=substr(NEW.resource_id,6);
 ELSIF NEW.resource_type='billing_workspace' THEN
  SELECT 'personal:'||u.id INTO NEW.activity_workspace_id FROM paperboat.users u WHERE 'personal:'||u.id=NEW.resource_id;
 ELSIF NEW.resource_type='billing_workspace_operation' THEN
  NEW.activity_workspace_id := NEW.metadata->>'workspace_id';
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
 -- Name the event's machine in targets too, so searching by machine finds it without changing
 -- activity_workspace_id or activity_machine_id. Team terminal share/join events carry metadata.terminal_session_id.
 target_machine := NEW.activity_machine_id;
 target_machine_name := NEW.activity_machine_name;
 IF target_machine IS NULL AND NEW.resource_type='team' AND NEW.metadata->>'terminal_session_id' IS NOT NULL THEN
  SELECT m.id,m.alias INTO target_machine,target_machine_name
  FROM paperboat.user_machine_terminal_sessions t
  JOIN paperboat.user_machines m ON m.id=t.user_machine_id
  WHERE t.id=NEW.metadata->>'terminal_session_id';
 END IF;
 IF target_machine IS NOT NULL AND target_machine<>NEW.resource_id
  AND NOT EXISTS(SELECT 1 FROM jsonb_array_elements(coalesce(NEW.targets,'[]'::jsonb)) t WHERE t->>'id'=target_machine) THEN
  NEW.targets := coalesce(NEW.targets,'[]'::jsonb)||jsonb_build_array(
   CASE WHEN coalesce(target_machine_name,'')<>''
    THEN jsonb_build_object('type','machine','id',target_machine,'name',target_machine_name)
    ELSE jsonb_build_object('type','machine','id',target_machine)
   END);
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
