-- +goose Up
-- See 813: the peer identities of changed certificates are bumped once per statement.
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin
CREATE FUNCTION paperboat.advance_peer_network_for_certificates() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  users text[];
  ids text[];
BEGIN
  SELECT array_agg(c.user_id), array_agg(c.endpoint_id) INTO users, ids FROM (
    SELECT fingerprint, user_id, endpoint_id, revoked_at, expires_at FROM new_rows
    EXCEPT SELECT fingerprint, user_id, endpoint_id, revoked_at, expires_at FROM old_rows) c;
  IF ids IS NOT NULL THEN
    PERFORM paperboat.advance_peer_network_identities(users, ids, true);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd

DROP TRIGGER certificate_peer_network_generation ON paperboat.peer_endpoint_certificates;
CREATE TRIGGER certificate_peer_network_generation AFTER UPDATE ON paperboat.peer_endpoint_certificates
    REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.advance_peer_network_for_certificates();
DROP FUNCTION paperboat.advance_peer_network_for_certificate();

-- +goose Down
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.advance_peer_network_for_certificate() RETURNS trigger LANGUAGE plpgsql SET enable_seqscan = off SET plan_cache_mode = force_custom_plan AS $$
DECLARE
  ids text[] := ARRAY(
    SELECT NEW.endpoint_id
    UNION SELECT a.user_machine_id FROM user_machine_access_sessions a WHERE a.user_id = NEW.user_id AND a.cli_client_session_id = NEW.endpoint_id
    UNION SELECT a.cli_client_session_id FROM user_machine_access_sessions a WHERE a.user_id = NEW.user_id AND a.user_machine_id = NEW.endpoint_id);
BEGIN
  UPDATE peer_network_identities n
  SET relay_revocation_generation = CASE WHEN n.endpoint_id = NEW.endpoint_id THEN n.config_generation + 1 ELSE n.relay_revocation_generation END,
      config_generation = n.config_generation + 1, updated_at = now()
  WHERE n.user_id = NEW.user_id AND n.endpoint_id = ANY (ids);
  RETURN NEW;
END $$;
-- +goose StatementEnd
DROP TRIGGER certificate_peer_network_generation ON paperboat.peer_endpoint_certificates;
CREATE TRIGGER certificate_peer_network_generation AFTER UPDATE OF revoked_at, expires_at ON paperboat.peer_endpoint_certificates FOR EACH ROW EXECUTE FUNCTION paperboat.advance_peer_network_for_certificate();
DROP FUNCTION paperboat.advance_peer_network_for_certificates();
