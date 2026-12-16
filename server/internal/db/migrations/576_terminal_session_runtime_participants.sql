-- +goose Up
-- Who is attached to a session, as the host last reported it (its signed runtime observation), so participant lists
-- work without a live snapshot through an edge. Nullable, no default: metadata-only ADD COLUMN.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_terminal_sessions ADD COLUMN runtime_participants jsonb;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_terminal_sessions DROP COLUMN runtime_participants;
