-- +goose Up
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
-- A machine reports the regional relay it is homed on; peers get it on the machine's peer entry and send their relay
-- handshake there. A change publishes peer_network at once, and the column is written only when it changes. No CHECK:
-- only an eligible relay of the account is ever written (endpointsUpdate).
ALTER TABLE paperboat.peer_network_identities ADD COLUMN home_relay text;

CREATE TRIGGER peer_network_identities_publish_home_relay
    AFTER UPDATE OF home_relay ON paperboat.peer_network_identities
    FOR EACH ROW WHEN (OLD.home_relay IS DISTINCT FROM NEW.home_relay)
    EXECUTE FUNCTION paperboat.publish_peer_identity();

-- +goose Down
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
DROP TRIGGER peer_network_identities_publish_home_relay ON paperboat.peer_network_identities;
ALTER TABLE paperboat.peer_network_identities DROP COLUMN home_relay;
