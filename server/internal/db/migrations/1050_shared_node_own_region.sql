-- +goose Up
-- Whoever was given a node has it in a region of their own, under a node ID that begins with that region's ID. Neither is known to the
-- others who have the node.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.selfhost_server_accounts ADD COLUMN region text NOT NULL DEFAULT '', ADD COLUMN slug text NOT NULL DEFAULT '';

-- +goose Down
-- Forward only (zero users).
SELECT 1;
