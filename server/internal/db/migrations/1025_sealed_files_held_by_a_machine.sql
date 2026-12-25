-- +goose Up
-- A send that waits (stored_prefix set) lies in a bucket or, without storage, sealed on a machine: held_machine_id names
-- it, and stored_prefix is then empty because no object has a key.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_inbox_requests ADD COLUMN held_machine_id text;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_inbox_requests DROP COLUMN held_machine_id;
