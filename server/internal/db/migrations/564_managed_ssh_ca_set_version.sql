-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The server signs each machine's managed SSH CA set (shared/managedssh CASetClaims) with a version that grows
-- whenever the served keys or revoked key IDs change (set_digest), so a host refuses an older signed set replayed to
-- it. Kept with the machine's fetch row: one row per machine, removed with the machine.
ALTER TABLE paperboat.managed_ssh_ca_fetches
    ADD COLUMN set_version bigint NOT NULL DEFAULT 0,
    ADD COLUMN set_digest bytea;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.managed_ssh_ca_fetches DROP COLUMN set_digest, DROP COLUMN set_version;
