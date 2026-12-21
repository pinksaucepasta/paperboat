-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The installation a sign-in came from (584): signing in again from it revokes its older sessions.
ALTER TABLE paperboat.cli_client_sessions ADD COLUMN installation_hash text;

-- +goose Down
ALTER TABLE paperboat.cli_client_sessions DROP COLUMN installation_hash;
