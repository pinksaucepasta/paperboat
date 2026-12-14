-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The capability version (shared/capver) a relay sent with its latest observation, so a relay-side change that ships next
-- to the old one is chosen only for relays that report support. The relay's release is node_capacity.version (393).
-- Nullable, no backfill: NULL until the relay's next observation, which writes it in the UPDATE every observation runs.
ALTER TABLE paperboat.control_tunnel_nodes ADD COLUMN capability_version integer;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.control_tunnel_nodes DROP COLUMN capability_version;
