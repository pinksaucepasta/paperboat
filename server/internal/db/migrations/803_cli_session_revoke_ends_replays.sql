-- +goose Up
-- 325's function, and the machines that replay a recording to the revoked CLI session: a team's machine heard nothing, so
-- the replay ran on until that machine's hourly check.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_cli_session_revoke_peer_network() RETURNS trigger
    LANGUAGE plpgsql AS $$
DECLARE hosts text[];
BEGIN
  hosts := ARRAY(
    SELECT m.id FROM paperboat.user_machines m
     WHERE m.user_id = NEW.user_id AND m.owner_team_id IS NULL AND m.revoked_at IS NULL AND m.deleted_at IS NULL
    UNION
    SELECT s.user_machine_id FROM paperboat.user_machine_access_sessions s WHERE s.cli_client_session_id = NEW.id
    UNION
    SELECT h.machine_id FROM paperboat.managed_ssh_certificate_holders h WHERE h.cli_client_session_id = NEW.id
    UNION
    SELECT a.machine_id FROM paperboat.recording_native_admissions a WHERE a.native_cli_session_id = NEW.id);
  PERFORM paperboat.publish_machine_topic(hosts, 'peer_network');
  PERFORM paperboat.publish_machine_topic(hosts, 'machine_access');
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose Down
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_cli_session_revoke_peer_network() RETURNS trigger
    LANGUAGE plpgsql AS $$
DECLARE hosts text[];
BEGIN
  hosts := ARRAY(
    SELECT m.id FROM paperboat.user_machines m
     WHERE m.user_id = NEW.user_id AND m.owner_team_id IS NULL AND m.revoked_at IS NULL AND m.deleted_at IS NULL
    UNION
    SELECT s.user_machine_id FROM paperboat.user_machine_access_sessions s WHERE s.cli_client_session_id = NEW.id
    UNION
    SELECT h.machine_id FROM paperboat.managed_ssh_certificate_holders h WHERE h.cli_client_session_id = NEW.id);
  PERFORM paperboat.publish_machine_topic(hosts, 'peer_network');
  PERFORM paperboat.publish_machine_topic(hosts, 'machine_access');
  RETURN NEW;
END $$;
-- +goose StatementEnd
