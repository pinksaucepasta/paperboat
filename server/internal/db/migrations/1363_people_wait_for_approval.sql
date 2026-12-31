-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- Who made an account by themselves and waits for an admin has users.status 'waiting' (package auth).
-- A CONCURRENTLY build that was interrupted leaves an invalid index of this name; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.users_waiting;
CREATE INDEX CONCURRENTLY users_waiting ON paperboat.users (created_at, id) WHERE status = 'waiting';
-- When the admins were last mailed about them, and who was the newest then.
ALTER TABLE paperboat.installation_health ADD COLUMN IF NOT EXISTS mailed_waiting_at timestamptz, ADD COLUMN IF NOT EXISTS mailed_waiting_newest timestamptz;
RESET lock_timeout;

-- +goose Down
ALTER TABLE paperboat.installation_health DROP COLUMN mailed_waiting_newest, DROP COLUMN mailed_waiting_at;
DROP INDEX CONCURRENTLY paperboat.users_waiting;
