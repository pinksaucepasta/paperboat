-- +goose Up
-- An exit node's session names no destination port, so neither do its usage rows: the port was where a person went.
-- Everything that told a private access session from a terminal's by its port now asks for its source. The sessions
-- that still hold one are cleared by 1194 and the check is validated by 1195.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_access_sessions
 DROP CONSTRAINT machine_access_session_purpose,
 ADD CONSTRAINT machine_access_session_purpose CHECK (helper_terminal_session_id IS NOT NULL OR helper_file_session_id IS NOT NULL
  OR (capabilities = ARRAY['private_access'::text] AND machine_service_source_id IS NOT NULL AND machine_service_source_generation > 0
   AND (machine_service_source_kind = 'exit' AND machine_service_port IS NULL
    OR machine_service_source_kind = ANY (ARRAY['automatic'::text, 'lazy_policy'::text, 'tunnel'::text, 'lan_service'::text]) AND machine_service_port IS NOT NULL))) NOT VALID;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.revoke_invalid_team_machine_access() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE affected_machine text; affected_team text; affected_owner text; machine_ended boolean := false;
BEGIN
 IF TG_TABLE_NAME='user_machines' THEN
  affected_machine := NEW.id;
  machine_ended := NEW.state IN ('revoked','disconnected','deleted') OR NEW.revoked_at IS NOT NULL OR NEW.deleted_at IS NOT NULL;
 ELSE
  IF TG_OP='DELETE' THEN affected_team := OLD.team_id; ELSE affected_team := NEW.team_id; END IF;
  -- A personal policy decides its owner's sessions on their personal machines (a deny beats the owner too).
  IF TG_TABLE_NAME='workspace_policies' AND TG_OP<>'DELETE' AND NEW.team_id IS NULL THEN affected_owner := NEW.owner_account; END IF;
 END IF;
 UPDATE user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='machine_permission_revoked',
  helper_revoked_at=CASE WHEN a.credential_kind='control_plane_signed' THEN now() ELSE a.helper_revoked_at END
 WHERE a.state='active' AND ((affected_machine IS NOT NULL AND a.user_machine_id=affected_machine) OR (affected_team IS NOT NULL AND a.team_id=affected_team)
  OR (affected_owner IS NOT NULL AND ((a.team_id IS NULL AND a.user_id=affected_owner)
   OR EXISTS(SELECT 1 FROM user_machines om WHERE om.id=a.user_machine_id AND om.user_id=affected_owner AND om.owner_team_id IS NULL))))
  AND NOT (machine_ended AND a.expires_at <= now() AND a.credential_kind = 'control_plane_signed') AND (EXISTS(
  SELECT 1 FROM unnest(a.capabilities) capability
  WHERE CASE WHEN a.machine_service_source_kind IS NOT NULL THEN NOT machine_service_session_allowed(a.id) WHEN a.team_id IS NOT NULL THEN NOT team_machine_capability_allowed(a.user_id,a.team_id,a.user_machine_id,capability)
   ELSE NOT EXISTS(SELECT 1 FROM user_machines m WHERE m.id=a.user_machine_id AND m.user_id=a.user_id AND m.owner_team_id IS NULL AND m.revoked_at IS NULL AND m.deleted_at IS NULL)
    OR machine_policy_denies(a.user_id,a.user_machine_id,capability) END)
 OR EXISTS(SELECT 1 FROM user_machines m WHERE m.id=a.user_machine_id AND
  (m.state IN ('revoked','disconnected','deleted')
   OR ('terminal'=ANY(a.capabilities) AND NOT m.configured_capabilities @> ARRAY['terminal_host'])
   OR ('managed_ssh'=ANY(a.capabilities) AND NOT m.configured_capabilities @> ARRAY['ssh_host'])
   OR ('files'=ANY(a.capabilities) AND NOT m.configured_capabilities @> ARRAY['file_receive']))));
 -- Whoever watches a terminal its owner shared: their access ends with the owner's, whichever team it is shared in.
 UPDATE user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='terminal_session_permission_revoked',
  helper_revoked_at=CASE WHEN a.credential_kind='control_plane_signed' THEN now() ELSE a.helper_revoked_at END
 WHERE a.state='active' AND a.terminal_role IN ('viewer','interactive') AND ((affected_machine IS NOT NULL AND a.user_machine_id=affected_machine)
  OR (affected_team IS NOT NULL AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id=affected_team AND b.resource_kind='machine' AND b.resource_id=a.user_machine_id))
  OR (affected_owner IS NOT NULL AND EXISTS(SELECT 1 FROM user_machines om WHERE om.id=a.user_machine_id AND om.user_id=affected_owner AND om.owner_team_id IS NULL)))
  AND terminal_session_role(a.user_id,a.terminal_session_id) IS DISTINCT FROM a.terminal_role;
 RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.revoke_invalid_team_machine_access_bindings() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE affected_teams text[];
BEGIN
 IF TG_OP = 'DELETE' THEN
  affected_teams := ARRAY(SELECT DISTINCT team_id FROM old_bindings);
 ELSE
  affected_teams := ARRAY(SELECT DISTINCT team_id FROM new_bindings);
 END IF;
 IF cardinality(affected_teams) = 0 THEN RETURN NULL; END IF;
 UPDATE user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='machine_permission_revoked'
 WHERE a.state='active' AND a.team_id = ANY(affected_teams) AND (EXISTS(
  SELECT 1 FROM unnest(a.capabilities) capability
  WHERE CASE WHEN a.machine_service_source_kind IS NOT NULL THEN NOT machine_service_session_allowed(a.id) WHEN a.team_id IS NOT NULL THEN NOT team_machine_capability_allowed(a.user_id,a.team_id,a.user_machine_id,capability)
   ELSE NOT EXISTS(SELECT 1 FROM user_machines m WHERE m.id=a.user_machine_id AND m.user_id=a.user_id AND m.owner_team_id IS NULL AND m.revoked_at IS NULL AND m.deleted_at IS NULL) END)
 OR EXISTS(SELECT 1 FROM user_machines m WHERE m.id=a.user_machine_id AND
  (m.state IN ('revoked','disconnected','deleted')
   OR (a.capabilities && ARRAY['terminal','exec'] AND NOT m.configured_capabilities @> ARRAY['terminal_host'])
   OR ('managed_ssh'=ANY(a.capabilities) AND NOT m.configured_capabilities @> ARRAY['ssh_host'])
   OR ('files'=ANY(a.capabilities) AND NOT m.configured_capabilities @> ARRAY['file_receive']))));
 -- Whoever watches a terminal its owner shared: their access ends with the owner's, whichever team it is shared in.
 IF TG_OP = 'DELETE' THEN
   UPDATE user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='terminal_session_permission_revoked',
    helper_revoked_at=CASE WHEN a.credential_kind='control_plane_signed' THEN now() ELSE a.helper_revoked_at END
   WHERE a.state='active' AND a.terminal_role IN ('viewer','interactive') AND a.user_machine_id IN (SELECT resource_id FROM old_bindings WHERE resource_kind='machine')
    AND terminal_session_role(a.user_id,a.terminal_session_id) IS DISTINCT FROM a.terminal_role;
 ELSE
   UPDATE user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='terminal_session_permission_revoked',
    helper_revoked_at=CASE WHEN a.credential_kind='control_plane_signed' THEN now() ELSE a.helper_revoked_at END
   WHERE a.state='active' AND a.terminal_role IN ('viewer','interactive') AND a.user_machine_id IN (SELECT resource_id FROM new_bindings WHERE resource_kind='machine')
    AND terminal_session_role(a.user_id,a.terminal_session_id) IS DISTINCT FROM a.terminal_role;
 END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.peer_network_access_sessions(wanted_account text, wanted_endpoint text, at_time timestamptz, admitted text[])
 RETURNS TABLE(id text, cli text, machine text, cli_account text, machine_account text, expiry timestamptz, granted json, terminal_session text, session_role text)
 LANGUAGE plpgsql STABLE SET plan_cache_mode TO 'force_generic_plan' AS $$
#variable_conflict use_column
BEGIN RETURN QUERY
 SELECT a.id,a.cli_client_session_id,a.user_machine_id,a.user_id,m.user_id,a.expires_at,array_to_json(a.capabilities),coalesce(a.terminal_session_id,''),coalesce(a.terminal_role,'')
  FROM paperboat.user_machine_access_sessions a
  JOIN paperboat.cli_client_sessions c ON c.id=a.cli_client_session_id AND c.user_id=a.user_id AND c.state='active' AND c.revoked_at IS NULL
  JOIN paperboat.user_machines m ON m.id=a.user_machine_id AND m.environment_id=a.environment_id AND m.revoked_at IS NULL AND m.deleted_at IS NULL
  JOIN paperboat.control_environments e ON e.id=a.environment_id AND e.owner_user_id=m.user_id AND e.desired_state='active' AND e.revoked_at IS NULL
  JOIN paperboat.users actor ON actor.id=a.user_id AND actor.status='active'
  JOIN paperboat.users owner ON owner.id=m.user_id AND owner.status='active'
  WHERE a.state='active' AND a.revoked_at IS NULL
 AND (a.expires_at>at_time OR a.id=ANY(admitted))
  AND ((a.cli_client_session_id=wanted_endpoint AND a.user_id=wanted_account) OR (a.user_machine_id=wanted_endpoint AND m.user_id=wanted_account))
  AND ((a.machine_service_source_kind IS NOT NULL AND paperboat.machine_service_session_allowed(a.id))
   OR (a.terminal_role IN ('viewer','interactive') AND a.team_id IS NOT NULL AND m.state='online' AND m.online AND m.configured_capabilities @> ARRAY['terminal_host'] AND m.observed_capabilities @> ARRAY['terminal_host']
   AND paperboat.terminal_session_role(a.user_id,a.terminal_session_id)=a.terminal_role
   AND EXISTS(SELECT 1 FROM paperboat.teams t JOIN paperboat.team_members tm ON tm.team_id=t.team_id AND tm.account_id=a.user_id JOIN paperboat.team_resource_bindings b ON b.team_id=t.team_id AND b.resource_kind='terminal_session' AND b.resource_id=a.terminal_session_id AND b.active LEFT JOIN paperboat.team_terminal_session_grants sg ON sg.team_id=t.team_id AND sg.terminal_session_id=a.terminal_session_id AND sg.audience='selected_member' AND sg.account_id=a.user_id LEFT JOIN paperboat.team_terminal_session_grants ag ON ag.team_id=t.team_id AND ag.terminal_session_id=a.terminal_session_id AND ag.audience='all_members' WHERE t.team_id=a.team_id AND t.deleted_at IS NULL AND paperboat.team_paid_entitled(t.team_id) AND tm.active AND tm.membership_generation=a.terminal_membership_generation AND b.generation=a.terminal_binding_generation AND CASE WHEN sg.account_id IS NOT NULL THEN sg.generation ELSE ag.generation END=a.terminal_grant_generation))
   OR (a.machine_service_source_kind IS NULL AND coalesce(a.terminal_role,'owner')='owner' AND a.team_id IS NULL AND a.user_id=m.user_id AND m.owner_team_id IS NULL)
   OR (coalesce(a.terminal_role,'owner')='owner' AND a.team_id IS NOT NULL AND NOT ('private_access'=ANY(a.capabilities)) AND NOT EXISTS(
    SELECT 1 FROM unnest(a.capabilities) capability
    WHERE NOT paperboat.team_machine_capability_allowed(a.user_id,a.team_id,a.user_machine_id,capability))))
  -- Within the bound every client's newest session comes first, so one client's many cannot push out another's.
  ORDER BY (a.id=ANY(admitted)) DESC, (a.expires_at>at_time) DESC, row_number() OVER (PARTITION BY a.cli_client_session_id ORDER BY a.expires_at DESC, a.id), a.expires_at DESC, a.id LIMIT 257;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.snapshot_native_usage_authority() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO paperboat.native_usage_authorities(access_session_id,machine_id,installation_generation,workspace_id,resource_kind,resource_id,resource_name,resource_route_id,machine_name,capabilities,admitted_at,expires_at,retain_until,actor_account_id)
 SELECT NEW.id,m.id,m.installation_generation,
 CASE WHEN pub.id IS NOT NULL THEN coalesce('team:'||pub.owner_team_id,'personal:'||pub.account_id) WHEN t.id IS NOT NULL THEN coalesce('team:'||t.owner_team_id,'personal:'||t.owner_account) ELSE coalesce('team:'||NEW.team_id,'team:'||m.owner_team_id,'personal:'||m.user_id) END,
 CASE WHEN pub.id IS NOT NULL THEN 'tunnel' WHEN NEW.machine_service_source_kind='lazy_policy' THEN 'lazy_policy' WHEN NEW.machine_service_port IS NOT NULL OR NEW.machine_service_source_kind='exit' THEN 'machine_service' WHEN t.id IS NOT NULL THEN 'terminal' ELSE 'machine' END,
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
-- Forward only.
