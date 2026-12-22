-- +goose Up
-- A terminal is its owner's only while they may use `terminal` on its machine, the rule of a native connect
-- (machine_capability_allowed). Someone removed from the team kept it, and so did everyone they had shared it with.
-- terminal_session_role now answers NULL once the owner lost the machine, and the two revoke functions also end the
-- live sessions of the people the terminal is shared with. The rest of both functions is unchanged (544, 416).
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.terminal_session_role(actor text, session text) RETURNS text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE
  WHEN NOT EXISTS(SELECT 1 FROM user_machine_terminal_sessions s WHERE s.id=session AND machine_capability_allowed(s.owner_account,s.user_machine_id,'terminal')) THEN NULL
  WHEN EXISTS(SELECT 1 FROM user_machine_terminal_sessions s WHERE s.id=session AND s.owner_account=actor AND s.deleted_at IS NULL) THEN 'owner'
  ELSE (SELECT CASE WHEN selected.account_id IS NOT NULL THEN CASE WHEN selected.active THEN selected.role END ELSE all_grant.role END
   FROM team_resource_bindings b
   JOIN teams t USING(team_id)
   JOIN team_members m ON m.team_id=b.team_id AND m.account_id=actor AND m.active
   LEFT JOIN team_terminal_session_grants selected ON selected.team_id=b.team_id AND selected.terminal_session_id=b.resource_id AND selected.audience='selected_member' AND selected.account_id=actor
   LEFT JOIN team_terminal_session_grants all_grant ON all_grant.team_id=b.team_id AND all_grant.terminal_session_id=b.resource_id AND all_grant.audience='all_members' AND all_grant.active
   WHERE b.resource_kind='terminal_session' AND b.resource_id=session AND b.active AND t.deleted_at IS NULL
    AND team_paid_entitled(b.team_id)
    AND (selected.account_id IS NOT NULL OR all_grant.team_id IS NOT NULL)
   ORDER BY CASE WHEN selected.account_id IS NOT NULL THEN 0 ELSE 1 END LIMIT 1)
 END;
$$;
-- +goose StatementEnd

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
  WHERE CASE WHEN a.machine_service_port IS NOT NULL THEN NOT machine_service_session_allowed(a.id) WHEN a.team_id IS NOT NULL THEN NOT team_machine_capability_allowed(a.user_id,a.team_id,a.user_machine_id,capability)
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
  WHERE CASE WHEN a.machine_service_port IS NOT NULL THEN NOT machine_service_session_allowed(a.id) WHEN a.team_id IS NOT NULL THEN NOT team_machine_capability_allowed(a.user_id,a.team_id,a.user_machine_id,capability)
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

-- +goose Down
-- Forward only.
