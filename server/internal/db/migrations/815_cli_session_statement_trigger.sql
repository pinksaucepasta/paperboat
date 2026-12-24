-- +goose Up
-- See 813: ending CLI sessions ends their peer identities, bumps their peers, revokes their access sessions and wakes
-- their hosts once per statement. The E2EE key, managed SSH key and peer policy triggers stay per row (one index probe
-- or one notification each).
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin
CREATE FUNCTION paperboat.end_cli_sessions() RETURNS trigger LANGUAGE plpgsql SET plan_cache_mode = force_custom_plan AS $$
DECLARE
  ended text[] := ARRAY(SELECT id FROM new_rows WHERE state <> 'active' OR revoked_at IS NOT NULL);
  revoked text[] := ARRAY(SELECT id FROM new_rows WHERE state = 'revoked' EXCEPT SELECT id FROM old_rows WHERE state = 'revoked');
  users text[];
  ids text[];
  owners text[];
  hosts text[];
BEGIN
  -- The access sessions first and the identities after, the order of every other writer of both.
  IF cardinality(revoked) > 0 THEN
    -- Materialised: joined directly, the planner may probe the sessions per access session with id = ANY (revoked) beside the
    -- join key, and every probe sorts the array again (12 s for 20,000 sessions).
    WITH s AS MATERIALIZED (SELECT id, revocation_reason FROM paperboat.cli_client_sessions WHERE id = ANY (revoked))
    UPDATE paperboat.user_machine_access_sessions a
    SET state = 'revoked', revoked_at = coalesce(a.revoked_at, now()), updated_at = now(),
        revocation_reason = coalesce(a.revocation_reason, s.revocation_reason, 'client_revoked')
    FROM s WHERE a.cli_client_session_id = s.id AND a.state = 'active' AND a.revoked_at IS NULL;
  END IF;
  IF cardinality(ended) > 0 THEN
    WITH locked AS (
      SELECT n.user_id, n.endpoint_id FROM paperboat.peer_network_identities n
      WHERE n.role = 'cli' AND n.endpoint_id = ANY (ended) AND n.revoked_at IS NULL
      ORDER BY n.user_id, n.endpoint_id FOR NO KEY UPDATE)
    UPDATE paperboat.peer_network_identities n SET revoked_at = now()
    FROM locked l WHERE n.user_id = l.user_id AND n.endpoint_id = l.endpoint_id;
  END IF;
  SELECT array_agg(c.user_id), array_agg(c.id) INTO users, ids FROM (
    SELECT id, user_id, state, revoked_at FROM new_rows EXCEPT SELECT id, user_id, state, revoked_at FROM old_rows) c;
  IF ids IS NOT NULL THEN
    PERFORM paperboat.advance_peer_network_identities(users, ids, true);
  END IF;
  IF cardinality(revoked) = 0 THEN RETURN NULL; END IF;
  owners := ARRAY(SELECT DISTINCT user_id FROM paperboat.cli_client_sessions WHERE id = ANY (revoked));
  hosts := ARRAY(
    SELECT m.id FROM paperboat.user_machines m
     WHERE m.user_id = ANY (owners) AND m.owner_team_id IS NULL AND m.revoked_at IS NULL AND m.deleted_at IS NULL
    UNION
    SELECT a.user_machine_id FROM paperboat.user_machine_access_sessions a WHERE a.user_id = ANY (owners) AND a.cli_client_session_id = ANY (revoked)
    UNION
    SELECT h.machine_id FROM paperboat.managed_ssh_certificate_holders h WHERE h.cli_client_session_id = ANY (revoked)
    UNION
    SELECT n.machine_id FROM paperboat.recording_native_admissions n WHERE n.native_cli_session_id = ANY (revoked));
  PERFORM paperboat.publish_machine_topic(hosts, 'peer_network');
  PERFORM paperboat.publish_machine_topic(hosts, 'machine_access');
  RETURN NULL;
END $$;
-- +goose StatementEnd

DROP TRIGGER cli_session_ended_peer_identity ON paperboat.cli_client_sessions;
DROP TRIGGER cli_session_peer_network_generation ON paperboat.cli_client_sessions;
DROP TRIGGER trg_cli_client_sessions_revoke_access ON paperboat.cli_client_sessions;
DROP TRIGGER cli_client_sessions_publish_revoke_peer_network ON paperboat.cli_client_sessions;
CREATE TRIGGER cli_sessions_ended AFTER UPDATE ON paperboat.cli_client_sessions
    REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.end_cli_sessions();
DROP FUNCTION paperboat.revoke_ended_cli_peer_identity();
DROP FUNCTION paperboat.advance_peer_network_for_cli_session();
DROP FUNCTION paperboat.revoke_access_sessions_on_client_revocation();
DROP FUNCTION paperboat.publish_cli_session_revoke_peer_network();

-- +goose Down
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.revoke_ended_cli_peer_identity() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  UPDATE paperboat.peer_network_identities SET revoked_at = now()
  WHERE role = 'cli' AND endpoint_id = NEW.id AND revoked_at IS NULL;
  RETURN NEW;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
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
-- +goose StatementEnd
-- +goose StatementBegin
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
-- +goose StatementEnd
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
