-- +goose Up
-- The console and the admin panel this machine runs without having their names: it is getting ready to take them over, or another
-- machine did.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.installation_machines ADD COLUMN standby text[] NOT NULL DEFAULT '{}';

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.installation_machines DROP COLUMN standby;
