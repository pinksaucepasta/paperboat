-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.installation_machines VALIDATE CONSTRAINT installation_machines_node_region_check;

-- +goose Down
SELECT 1;
