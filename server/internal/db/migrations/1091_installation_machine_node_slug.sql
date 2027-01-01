-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The region display name and node ID chosen when this machine joined (for example "Mumbai" and "mumbai-1").
ALTER TABLE paperboat.installation_machines
    DROP CONSTRAINT IF EXISTS installation_machines_node_region_check,
    ADD CONSTRAINT installation_machines_node_region_check CHECK (node_region ~ '^[a-z]([a-z0-9_-]{0,38}[a-z0-9])?$') NOT VALID,
    ADD COLUMN node_slug text CHECK (node_slug ~ '^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$'),
    ADD COLUMN node_region_name text CHECK (length(trim(node_region_name)) BETWEEN 1 AND 48);

-- +goose Down
ALTER TABLE paperboat.installation_machines
    DROP COLUMN node_slug,
    DROP COLUMN node_region_name;
