-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The key of the node (tunnels, relay) this machine runs, as selfhost_installations knows it; NULL without one. Removing the
-- machine removes that node.
ALTER TABLE paperboat.installation_machines ADD COLUMN node_public_key bytea UNIQUE CHECK (octet_length(node_public_key) = 32);

-- +goose Down
ALTER TABLE paperboat.installation_machines DROP COLUMN node_public_key;
