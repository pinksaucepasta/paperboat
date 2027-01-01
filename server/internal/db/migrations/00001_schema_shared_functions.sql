-- Functions that triggers of several areas run.

-- +goose Up
-- +goose StatementBegin

SET LOCAL check_function_bodies = false; -- a function may name tables and functions that come later

CREATE FUNCTION paperboat.canonical_email_address(value text) RETURNS text
    LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
    AS $$
 SELECT split_part(split_part(lower(btrim(value)),'@',1),'+',1)||'@'||split_part(lower(btrim(value)),'@',2)
$$;

CREATE FUNCTION paperboat.check_operator_actor() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF NEW.actor_user_id IS NOT NULL
    AND NOT EXISTS (SELECT 1 FROM paperboat.operator_accounts WHERE id=NEW.actor_user_id)
    AND NOT EXISTS (SELECT 1 FROM paperboat.users WHERE id=NEW.actor_user_id) THEN
  RAISE EXCEPTION 'unknown actor identity' USING ERRCODE='23503';
 END IF;
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.check_shared_443_names_v1() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM shared_443_names_v1 a
    CROSS JOIN LATERAL unnest(ARRAY[a.hostname, '*.'||substring(a.hostname FROM position('.' IN a.hostname)+1)]) AS taken(hostname)
    JOIN shared_443_names_v1 b ON b.hostname = taken.hostname AND NOT b.passthrough
    WHERE a.passthrough
  ) THEN
    RAISE EXCEPTION 'hostname is already published in the other TLS mode on port 443; delete the conflicting route or domain, or choose another hostname'
      USING ERRCODE='23505',CONSTRAINT='shared_443_hostname_mode_conflict';
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.end_exit_offers() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 IF TG_TABLE_NAME = 'user_machines' THEN
  DELETE FROM paperboat.machine_exit_offers WHERE machine_id = OLD.id;
 ELSE
  DELETE FROM paperboat.machine_exit_offers WHERE machine_id = OLD.resource_id AND team_id = OLD.team_id;
 END IF;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.end_preview_handover() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
DECLARE changed jsonb := CASE WHEN TG_OP = 'DELETE' THEN to_jsonb(OLD) ELSE to_jsonb(NEW) END;
BEGIN
 IF changed ? 'resource_kind' AND changed->>'resource_kind' <> 'tunnel' THEN
  RETURN NULL;
 END IF;
 PERFORM stop_permanent_preview(h.preview_id) FROM preview_handovers h JOIN preview_leases p ON p.id = h.preview_id
 WHERE h.tunnel_id = coalesce(changed->>'tunnel_id', changed->>'resource_id', changed->>'id') AND h.created_xid <> pg_current_xact_id()::text::bigint
  AND p.terminal_state = 'active';
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.lock_shared_443_names_v1() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM pg_advisory_xact_lock(1885686843);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.notify_all_carriers() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'carrier:');
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_peer_policy_account_row() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE r record;
BEGIN
  IF TG_OP = 'DELETE' THEN r := OLD; ELSE r := NEW; END IF;
  CASE TG_TABLE_NAME
  WHEN 'peer_network_identities' THEN
    PERFORM paperboat.publish_peer_policy(ARRAY['account:' || r.user_id, r.endpoint_id, r.machine_id]);
  WHEN 'peer_endpoint_certificates' THEN
    PERFORM paperboat.publish_peer_policy(ARRAY['account:' || r.user_id, r.endpoint_id]);
  WHEN 'cli_client_sessions' THEN
    PERFORM paperboat.publish_peer_policy(ARRAY['account:' || r.user_id, r.id]);
  WHEN 'users' THEN
    PERFORM paperboat.publish_peer_policy(ARRAY['account:' || r.id]);
  WHEN 'control_environments' THEN
    PERFORM paperboat.publish_peer_policy(ARRAY['account:' || r.owner_user_id]
      || CASE WHEN TG_OP = 'UPDATE' THEN ARRAY['account:' || OLD.owner_user_id] ELSE '{}'::text[] END);
  WHEN 'user_machine_terminal_sessions' THEN
    PERFORM paperboat.publish_peer_policy(ARRAY(
      SELECT k FROM paperboat.user_machine_access_sessions s, LATERAL unnest(ARRAY[s.cli_client_session_id, s.user_machine_id]) k
      WHERE s.terminal_session_id = r.id AND s.state = 'active'));
  WHEN 'control_config_assignments', 'control_config_sync_statuses' THEN
    PERFORM paperboat.publish_peer_policy(ARRAY[r.machine_id]
      || ARRAY(SELECT 'account:' || e.owner_user_id FROM paperboat.control_environments e WHERE e.id = r.environment_id));
  WHEN 'billing_workspaces' THEN -- a team's paid entitlement (team_paid_entitled); personal relay quota is read per request
    PERFORM paperboat.publish_peer_policy(paperboat.peer_policy_team_keys(ARRAY(SELECT x FROM unnest(ARRAY[r.team_id, CASE WHEN TG_OP = 'UPDATE' THEN OLD.team_id END]) x WHERE x IS NOT NULL)));
  WHEN 'recording_keys' THEN
    PERFORM paperboat.publish_peer_policy(paperboat.peer_policy_team_keys(ARRAY[r.team_id]));
  -- Grants and admissions name the client endpoint and the machine, before and after; not their accounts, so an exec
  -- does not drop every other document of the account. A lazy policy has no client endpoint: its account.
  WHEN 'user_machine_access_sessions' THEN
    PERFORM paperboat.publish_peer_policy(ARRAY['self:' || r.user_machine_id, 'self:' || r.cli_client_session_id]);
  WHEN 'inspector_credentials' THEN
    PERFORM paperboat.publish_peer_policy(ARRAY[r.native_machine_id, r.native_cli_session_id]
      || CASE WHEN TG_OP = 'UPDATE' THEN ARRAY[OLD.native_machine_id, OLD.native_cli_session_id] ELSE '{}'::text[] END);
  WHEN 'config_compare_admissions', 'recording_native_admissions' THEN
    PERFORM paperboat.publish_peer_policy(ARRAY[r.machine_id, r.native_cli_session_id]
      || CASE WHEN TG_OP = 'UPDATE' THEN ARRAY[OLD.machine_id, OLD.native_cli_session_id] ELSE '{}'::text[] END);
  WHEN 'lazy_access_policies' THEN
    PERFORM paperboat.publish_peer_policy(ARRAY['account:' || r.account_id, r.machine_id]
      || CASE WHEN TG_OP = 'UPDATE' THEN ARRAY['account:' || OLD.account_id, OLD.machine_id] ELSE '{}'::text[] END);
  END CASE;
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.publish_peer_policy_teams() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE keys text[];
BEGIN
  IF TG_OP = 'INSERT' THEN
    keys := paperboat.peer_policy_team_keys(ARRAY(SELECT DISTINCT team_id FROM new_rows));
    IF TG_TABLE_NAME = 'team_members' THEN
      keys := keys || ARRAY(SELECT DISTINCT 'account:' || account_id FROM new_rows);
    ELSIF TG_TABLE_NAME = 'team_resource_bindings' THEN
      keys := keys || paperboat.peer_policy_machine_keys(ARRAY(SELECT DISTINCT resource_id FROM new_rows WHERE resource_kind = 'machine'));
    END IF;
  ELSIF TG_OP = 'DELETE' THEN
    keys := paperboat.peer_policy_team_keys(ARRAY(SELECT DISTINCT team_id FROM old_rows));
    IF TG_TABLE_NAME = 'team_members' THEN
      keys := keys || ARRAY(SELECT DISTINCT 'account:' || account_id FROM old_rows);
    ELSIF TG_TABLE_NAME = 'team_resource_bindings' THEN
      keys := keys || paperboat.peer_policy_machine_keys(ARRAY(SELECT DISTINCT resource_id FROM old_rows WHERE resource_kind = 'machine'));
    END IF;
  ELSE
    keys := paperboat.peer_policy_team_keys(ARRAY(SELECT team_id FROM new_rows UNION SELECT team_id FROM old_rows));
    IF TG_TABLE_NAME = 'team_resource_bindings' THEN
      keys := keys || paperboat.peer_policy_machine_keys(ARRAY(SELECT resource_id FROM new_rows WHERE resource_kind = 'machine'
        UNION SELECT resource_id FROM old_rows WHERE resource_kind = 'machine'));
    END IF;
  END IF;
  PERFORM paperboat.publish_peer_policy(keys);
  RETURN NULL;
END $$;

CREATE FUNCTION paperboat.revoke_invalid_team_machine_access() RETURNS trigger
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
 UPDATE user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason=CASE WHEN TG_TABLE_NAME='workspace_policies' AND a.machine_service_source_kind IS NOT NULL AND machine_service_session_renewed(a.id) THEN 'policy_renewed' ELSE 'machine_permission_revoked' END,
  helper_revoked_at=CASE WHEN a.credential_kind='control_plane_signed' THEN now() ELSE a.helper_revoked_at END
 WHERE a.state='active' AND ((affected_machine IS NOT NULL AND a.user_machine_id=affected_machine) OR (affected_team IS NOT NULL AND a.team_id=affected_team)
  OR (affected_owner IS NOT NULL AND ((a.team_id IS NULL AND a.user_id=affected_owner)
   OR EXISTS(SELECT 1 FROM user_machines om WHERE om.id=a.user_machine_id AND om.user_id=affected_owner AND om.owner_team_id IS NULL))))
  AND NOT (machine_ended AND a.expires_at <= now() AND a.credential_kind = 'control_plane_signed') AND (EXISTS(
  SELECT 1 FROM unnest(a.capabilities) capability
  WHERE CASE WHEN a.machine_service_source_kind IS NOT NULL THEN NOT machine_service_session_allowed(a.id) WHEN a.team_id IS NOT NULL THEN NOT login_team_machine_capability_allowed(a.cli_client_session_id,a.user_id,a.team_id,a.user_machine_id,capability)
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
  OR (affected_team IS NOT NULL AND a.team_id=affected_team)
  OR (affected_team IS NOT NULL AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id=affected_team AND b.resource_kind='machine' AND b.resource_id=a.user_machine_id))
  OR (affected_owner IS NOT NULL AND EXISTS(SELECT 1 FROM user_machines om WHERE om.id=a.user_machine_id AND om.user_id=affected_owner AND om.owner_team_id IS NULL))
  OR (affected_owner IS NOT NULL AND EXISTS(SELECT 1 FROM user_machine_terminal_sessions ts WHERE ts.id=a.terminal_session_id AND ts.owner_account=affected_owner)))
  AND login_terminal_session_role(a.cli_client_session_id,a.user_id,a.terminal_session_id) IS DISTINCT FROM a.terminal_role;
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.revoke_invalid_terminal_session_access() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE affected_team text; affected_session text; affected_account text; fence_all boolean := false; all_audience boolean := false;
BEGIN
 IF TG_TABLE_NAME='team_terminal_session_grants' THEN
  affected_team:=COALESCE(NEW.team_id,OLD.team_id); affected_session:=COALESCE(NEW.terminal_session_id,OLD.terminal_session_id);
  affected_account:=COALESCE(NEW.account_id,OLD.account_id); all_audience:=affected_account IS NULL;
 ELSIF TG_TABLE_NAME='team_resource_bindings' THEN affected_team:=COALESCE(NEW.team_id,OLD.team_id); affected_session:=COALESCE(NEW.resource_id,OLD.resource_id); fence_all:=true;
 ELSIF TG_TABLE_NAME='team_members' THEN affected_team:=COALESCE(NEW.team_id,OLD.team_id); affected_account:=COALESCE(NEW.account_id,OLD.account_id);
 ELSE affected_team:=COALESCE(NEW.team_id,OLD.team_id); fence_all:=true; END IF;
 UPDATE user_machine_access_sessions a SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='terminal_session_permission_revoked'
 WHERE a.state='active' AND a.terminal_role IN ('viewer','interactive')
  AND (affected_team IS NULL OR a.team_id=affected_team) AND (affected_session IS NULL OR a.terminal_session_id=affected_session)
  AND (fence_all OR affected_account IS NULL OR a.user_id=affected_account)
  AND (TG_TABLE_NAME<>'team_terminal_session_grants' AND terminal_session_role(a.user_id,a.terminal_session_id) IS DISTINCT FROM a.terminal_role
   OR TG_TABLE_NAME='team_terminal_session_grants' AND (NOT all_audience OR NOT EXISTS(SELECT 1 FROM team_terminal_session_grants selected WHERE selected.team_id=a.team_id AND selected.terminal_session_id=a.terminal_session_id AND selected.audience='selected_member' AND selected.account_id=a.user_id)));
 RETURN NULL;
END $$;

CREATE FUNCTION paperboat.snapshot_machine_history() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 IF TG_TABLE_NAME='team_inbox_requests' THEN
  SELECT alias INTO NEW.source_machine_name FROM user_machines WHERE id=NEW.source_machine_id;
  IF NOT FOUND THEN
   SELECT name INTO STRICT NEW.source_machine_name FROM phones
    WHERE id=NEW.source_machine_id AND user_id=NEW.sender_account;
  END IF;
  SELECT alias INTO STRICT NEW.destination_machine_name FROM user_machines WHERE id=NEW.destination_machine_id;
 ELSE
  SELECT user_id,alias INTO STRICT NEW.user_id,NEW.machine_name FROM user_machines WHERE id=NEW.user_machine_id;
 END IF;
 RETURN NEW;
END $$;

CREATE FUNCTION paperboat.tunnel_viewers_changed() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 PERFORM paperboat.tunnel_access_changed(ARRAY(SELECT DISTINCT resource_id FROM old_rows WHERE resource_kind = 'tunnel'));
 RETURN NULL;
END $$;

-- +goose StatementEnd
