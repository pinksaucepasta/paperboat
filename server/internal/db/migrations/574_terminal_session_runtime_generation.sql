-- +goose Up
-- The process generation the host last reported for a session (its signed runtime observation), so a share can bind
-- it without a live snapshot through an edge. Nullable, no default: metadata-only ADD COLUMN.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_terminal_sessions ADD COLUMN runtime_generation bigint;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_terminal_sessions DROP COLUMN runtime_generation;
