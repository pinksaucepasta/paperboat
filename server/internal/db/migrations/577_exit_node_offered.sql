-- +goose Up
SET LOCAL lock_timeout = '5s';
-- A machine manager offers the machine as an exit node (browsers and proxy-aware apps through the local PAC and
-- proxy); policy action exit_node decides who may use it, the machine owner always.
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.user_machines ADD COLUMN exit_node_offered boolean NOT NULL DEFAULT false;

-- +goose Down
-- Forward only.
