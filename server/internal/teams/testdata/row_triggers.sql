-- The triggers of a revoke, run once per row instead of once per statement.
SET LOCAL lock_timeout = '5s';
CREATE OR REPLACE FUNCTION paperboat.revoke_ended_cli_peer_identity() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  UPDATE paperboat.peer_network_identities SET revoked_at = now()
  WHERE role = 'cli' AND endpoint_id = NEW.id AND revoked_at IS NULL;
  RETURN NEW;
END $$;
CREATE OR REPLACE FUNCTION paperboat.advance_peer_network_for_cli_session() RETURNS trigger LANGUAGE plpgsql SET enable_seqscan = off SET plan_cache_mode = force_custom_plan AS $$
DECLARE
  ids text[] := ARRAY(
    SELECT NEW.id
    UNION SELECT a.user_machine_id FROM user_machine_access_sessions a WHERE a.user_id = NEW.user_id AND a.cli_client_session_id = NEW.id);
BEGIN
  UPDATE peer_network_identities n
  SET relay_revocation_generation = CASE WHEN n.endpoint_id = NEW.id THEN n.config_generation + 1 ELSE n.relay_revocation_generation END,
      config_generation = n.config_generation + 1, updated_at = now()
  WHERE n.user_id = NEW.user_id AND n.endpoint_id = ANY (ids);
  RETURN NEW;
END $$;
CREATE OR REPLACE FUNCTION paperboat.revoke_access_sessions_on_client_revocation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF OLD.state = 'active' AND NEW.state = 'revoked' THEN
        UPDATE user_machine_access_sessions
        SET state = 'revoked',
            revoked_at = coalesce(revoked_at, now()),
            updated_at = now(),
            revocation_reason = coalesce(revocation_reason, NEW.revocation_reason, 'client_revoked')
        WHERE cli_client_session_id = NEW.id AND state = 'active' AND revoked_at IS NULL;
    END IF;
    RETURN NEW;
END;
$$;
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
DROP TRIGGER cli_sessions_ended ON paperboat.cli_client_sessions;
CREATE TRIGGER cli_session_ended_peer_identity
  AFTER UPDATE OF state, revoked_at ON paperboat.cli_client_sessions
  FOR EACH ROW
  WHEN (NEW.state <> 'active' OR NEW.revoked_at IS NOT NULL)
  EXECUTE FUNCTION paperboat.revoke_ended_cli_peer_identity();
CREATE TRIGGER cli_session_peer_network_generation AFTER UPDATE OF state, revoked_at ON paperboat.cli_client_sessions FOR EACH ROW EXECUTE FUNCTION paperboat.advance_peer_network_for_cli_session();
CREATE TRIGGER trg_cli_client_sessions_revoke_access AFTER UPDATE OF state ON paperboat.cli_client_sessions FOR EACH ROW WHEN ((old.state IS DISTINCT FROM new.state)) EXECUTE FUNCTION paperboat.revoke_access_sessions_on_client_revocation();
CREATE TRIGGER cli_client_sessions_publish_revoke_peer_network
    AFTER UPDATE OF state, revoked_at ON paperboat.cli_client_sessions
    FOR EACH ROW WHEN (NEW.state = 'revoked' AND OLD.state IS DISTINCT FROM NEW.state)
    EXECUTE FUNCTION paperboat.publish_cli_session_revoke_peer_network();
DROP FUNCTION paperboat.end_cli_sessions();

SET LOCAL lock_timeout = '5s';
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
DROP TRIGGER certificate_peer_network_generation ON paperboat.peer_endpoint_certificates;
CREATE TRIGGER certificate_peer_network_generation AFTER UPDATE OF revoked_at, expires_at ON paperboat.peer_endpoint_certificates FOR EACH ROW EXECUTE FUNCTION paperboat.advance_peer_network_for_certificate();
DROP FUNCTION paperboat.advance_peer_network_for_certificates();

SET LOCAL lock_timeout = '5s';
CREATE OR REPLACE FUNCTION paperboat.advance_peer_network_for_identity() RETURNS trigger LANGUAGE plpgsql SET enable_seqscan = off SET plan_cache_mode = force_custom_plan AS $$
DECLARE
  ids text[] := ARRAY(
    SELECT a.user_machine_id FROM user_machine_access_sessions a WHERE a.user_id = NEW.user_id AND a.cli_client_session_id = NEW.endpoint_id
    UNION SELECT a.cli_client_session_id FROM user_machine_access_sessions a WHERE a.user_id = NEW.user_id AND a.user_machine_id = NEW.endpoint_id);
BEGIN
  UPDATE peer_network_identities n
  SET config_generation = n.config_generation + 1, updated_at = now()
  WHERE n.user_id = NEW.user_id AND n.endpoint_id <> NEW.endpoint_id AND n.endpoint_id = ANY (ids);
  RETURN NEW;
END $$;
DROP TRIGGER identity_peer_network_generation ON paperboat.peer_network_identities;
CREATE TRIGGER identity_peer_network_generation AFTER UPDATE OF wireguard_public_key, disco_public_key, key_generation, quic_certificate_fingerprint, revoked_at ON paperboat.peer_network_identities FOR EACH ROW EXECUTE FUNCTION paperboat.advance_peer_network_for_identity();
CREATE TRIGGER peer_network_identities_publish_update
    AFTER UPDATE OF wireguard_public_key, quic_certificate_fingerprint, virtual_address, key_generation, revoked_at, disco_public_key ON paperboat.peer_network_identities
    FOR EACH ROW WHEN (OLD.wireguard_public_key IS DISTINCT FROM NEW.wireguard_public_key
        OR OLD.quic_certificate_fingerprint IS DISTINCT FROM NEW.quic_certificate_fingerprint
        OR OLD.virtual_address IS DISTINCT FROM NEW.virtual_address OR OLD.key_generation IS DISTINCT FROM NEW.key_generation
        OR OLD.revoked_at IS DISTINCT FROM NEW.revoked_at OR OLD.disco_public_key IS DISTINCT FROM NEW.disco_public_key)
    EXECUTE FUNCTION paperboat.publish_peer_identity();
DROP FUNCTION paperboat.advance_peer_network_for_identities();
DROP FUNCTION paperboat.advance_peer_network_identities(text[], text[], boolean);
