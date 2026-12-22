-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- The machine list and a machine's page ask whether the machine has a live peer identity; without this index each
-- machine shown read every identity of the product (1.3 ms per machine at 10,000 machines).
DROP INDEX CONCURRENTLY IF EXISTS paperboat.peer_network_identities_active_machine;
CREATE INDEX CONCURRENTLY peer_network_identities_active_machine ON paperboat.peer_network_identities (machine_id) WHERE revoked_at IS NULL;

-- +goose Down
-- Forward only.
