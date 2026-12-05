-- +goose Up
-- A short per-session lease so exactly one server process refreshes a browser session's WorkOS
-- token at a time, without holding a row lock or transaction across the WorkOS call.
-- Nullable, no default: metadata-only ADD COLUMN.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.sessions ADD COLUMN refresh_lease_until timestamptz, ADD COLUMN refresh_lease_holder text;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.sessions DROP COLUMN refresh_lease_until, DROP COLUMN refresh_lease_holder;
