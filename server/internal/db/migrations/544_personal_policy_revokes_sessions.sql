-- +goose Up
-- A personal policy change revokes its owner's sessions the new rules deny (a deny beats the owner since 540); before,
-- the revoke trigger only knew team and machine changes. The switch-column checks stay: since 542 that column is the
-- machine-wide off set of the policy. A personal policy change also wakes the owner's machines for peer_network, as a
-- team policy change does for the team's machines (the trigger is in 545).
SET LOCAL lock_timeout = '5s';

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
 RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_personal_policy_peer_network() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  -- machine_access too: the machines re-read which managed SSH certificates they must refuse.
  PERFORM paperboat.publish_machine_topic(ARRAY(SELECT m.id FROM paperboat.user_machines m WHERE m.user_id=NEW.owner_account
    AND m.owner_team_id IS NULL AND m.deleted_at IS NULL AND m.revoked_at IS NULL), topic)
  FROM unnest(ARRAY['peer_network','machine_access']) topic;
  RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
