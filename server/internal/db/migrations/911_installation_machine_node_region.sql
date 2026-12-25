-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The region the server gave this machine's node: a claim for any other one is refused. NULL without a node.
ALTER TABLE paperboat.installation_machines ADD COLUMN node_region text CHECK (node_region ~ '^[a-z][a-z0-9_-]{0,31}$');

-- +goose Down
ALTER TABLE paperboat.installation_machines DROP COLUMN node_region;
