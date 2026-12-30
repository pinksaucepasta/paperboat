-- +goose Up
-- The secret of a setting an admin changes in the admin panel (the mail account's password), encrypted; NULL where it has none.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.installation_settings ADD COLUMN sealed bytea;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
