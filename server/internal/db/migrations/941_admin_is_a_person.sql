-- +goose Up
SET LOCAL lock_timeout = '5s';
-- On a server with its own accounts an admin is a person: this row is their role in the admin panel, their password and
-- second factor are the account's (user_credentials). Null: an operator of the hosted service, apart from people.
ALTER TABLE paperboat.operator_accounts ADD COLUMN user_id text UNIQUE REFERENCES paperboat.users(id);
-- Opened with `pbh admin link` on the server's machine: the address rule for admins does not apply to it.
ALTER TABLE paperboat.operator_sessions ADD COLUMN any_address boolean NOT NULL DEFAULT false;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.operator_sessions DROP COLUMN any_address;
ALTER TABLE paperboat.operator_accounts DROP COLUMN user_id;
