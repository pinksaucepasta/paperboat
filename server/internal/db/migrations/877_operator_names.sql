-- +goose Up
-- What an operator is called in the admin panel; empty until they say so.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.operator_accounts ADD COLUMN display_name text NOT NULL DEFAULT '';

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.operator_accounts DROP COLUMN display_name;
