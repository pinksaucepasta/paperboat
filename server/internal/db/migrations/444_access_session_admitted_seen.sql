-- +goose Up
-- When a client last named an expired access session as admitted (an open stream still uses it), so idle expired
-- sessions can be told apart and retired before the retention period. Nullable, no default: a catalog change only.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_access_sessions ADD COLUMN admitted_seen_at timestamptz;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_access_sessions DROP COLUMN admitted_seen_at;
