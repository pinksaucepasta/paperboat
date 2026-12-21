-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The keyed hash of the installation (one install of pb or the Paperboat app) asking to sign in. Its new session
-- replaces that installation's older ones. Nullable: a client that names no installation replaces nothing.
ALTER TABLE paperboat.device_grants ADD COLUMN installation_hash text;

-- +goose Down
ALTER TABLE paperboat.device_grants DROP COLUMN installation_hash;
