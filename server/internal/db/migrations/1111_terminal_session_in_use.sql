-- +goose Up
-- A constant default rewrites nothing. The host's report says whether somebody is attached to a session (never who);
-- lists put those first.
SET lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_terminal_sessions ADD COLUMN in_use boolean NOT NULL DEFAULT false;

-- +goose Down
SET lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_terminal_sessions DROP COLUMN in_use;
