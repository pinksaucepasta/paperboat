-- +goose Up
-- Revoking a 1,000-machine team's credentials took 4.8 s in one transaction, 80-90% of it in row triggers on
-- cli_client_sessions, peer_endpoint_certificates and peer_network_identities (this migration and 814, 815). They now
-- run once per statement over transition tables (new EXCEPT old, as 448: transition tables have no statistics).
-- A statement bumps an identity's generation once instead of once per changed peer: config_generation and
-- relay_revocation_generation are only compared for order and change, never counted. An UPDATE that writes the same
-- values no longer bumps anything.
-- Prior art: migrations 416, 448, 460 (primary key probes from materialised arrays) and 473 (locks in key order).
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin
-- Bumps the identities of the access-session peers of the (users[i], ids[i]) endpoints; with fence also the endpoints'
-- own identities, whose relay credentials end.
CREATE FUNCTION paperboat.advance_peer_network_identities(users text[], ids text[], fence boolean) RETURNS void
    LANGUAGE plpgsql SET enable_seqscan = off SET plan_cache_mode = force_custom_plan AS $$
DECLARE
  target_users text[];
  target_ids text[];
  own boolean[];
BEGIN
  SELECT array_agg(t.u), array_agg(t.i), array_agg(t.own) INTO target_users, target_ids, own FROM (
    SELECT p.u, p.i, bool_or(p.own) AS own FROM (
      SELECT c.u, c.i, true AS own FROM unnest(users, ids) c(u, i) WHERE fence
      UNION ALL
      SELECT a.user_id, a.user_machine_id, false FROM unnest(users, ids) c(u, i)
        JOIN paperboat.user_machine_access_sessions a ON a.user_id = c.u AND a.cli_client_session_id = c.i
      UNION ALL
      SELECT a.user_id, a.cli_client_session_id, false FROM unnest(users, ids) c(u, i)
        JOIN paperboat.user_machine_access_sessions a ON a.user_id = c.u AND a.user_machine_id = c.i) p
    GROUP BY p.u, p.i) t;
  IF target_ids IS NULL THEN RETURN; END IF;
  WITH locked AS (
    SELECT n.user_id, n.endpoint_id, t.own FROM unnest(target_users, target_ids, own) t(u, i, own)
      JOIN paperboat.peer_network_identities n ON n.user_id = t.u AND n.endpoint_id = t.i
      ORDER BY n.user_id, n.endpoint_id FOR NO KEY UPDATE OF n)
  UPDATE paperboat.peer_network_identities n
  SET relay_revocation_generation = CASE WHEN l.own THEN n.config_generation + 1 ELSE n.relay_revocation_generation END,
      config_generation = n.config_generation + 1, updated_at = now()
  FROM locked l WHERE n.user_id = l.user_id AND n.endpoint_id = l.endpoint_id;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- This trigger's own update (and every config_generation bump) changes none of the compared columns, so it stops there.
CREATE FUNCTION paperboat.advance_peer_network_for_identities() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  users text[];
  ids text[];
  machines text[];
BEGIN
  SELECT array_agg(c.user_id), array_agg(c.endpoint_id), array_agg(c.machine_id) FILTER (WHERE c.machine_id IS NOT NULL)
  INTO users, ids, machines FROM (
    SELECT user_id, endpoint_id, machine_id, wireguard_public_key, disco_public_key, key_generation, quic_certificate_fingerprint, virtual_address, revoked_at FROM new_rows
    EXCEPT SELECT user_id, endpoint_id, machine_id, wireguard_public_key, disco_public_key, key_generation, quic_certificate_fingerprint, virtual_address, revoked_at FROM old_rows) c;
  IF ids IS NULL THEN RETURN NULL; END IF;
  PERFORM paperboat.advance_peer_network_identities(users, ids, false);
  PERFORM paperboat.publish_account_topic(ARRAY(
    SELECT unnest(paperboat.machines_audience_accounts(machines))
    UNION SELECT user_id FROM new_rows WHERE machine_id IS NULL AND endpoint_id = ANY (ids)), 'peer_network');
  RETURN NULL;
END $$;
-- +goose StatementEnd

DROP TRIGGER identity_peer_network_generation ON paperboat.peer_network_identities;
DROP TRIGGER peer_network_identities_publish_update ON paperboat.peer_network_identities;
CREATE TRIGGER identity_peer_network_generation AFTER UPDATE ON paperboat.peer_network_identities
    REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.advance_peer_network_for_identities();
DROP FUNCTION paperboat.advance_peer_network_for_identity();

-- +goose Down
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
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
-- +goose StatementEnd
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
