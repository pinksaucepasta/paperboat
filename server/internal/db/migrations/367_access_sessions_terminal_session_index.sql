-- +goose NO TRANSACTION
-- +goose Up
-- The trigger of 366 looks up active access sessions by terminal_session_id once per deleted session row; without this
-- index, deleting a machine with many terminal sessions scans the table for each while holding the 443 names lock.
SET lock_timeout = '5s';
-- A failed concurrent build leaves an INVALID index that IF NOT EXISTS would keep: drop any leftover, then build.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.user_machine_access_sessions_terminal_active;
CREATE INDEX CONCURRENTLY user_machine_access_sessions_terminal_active
 ON paperboat.user_machine_access_sessions (terminal_session_id) WHERE state = 'active';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS paperboat.user_machine_access_sessions_terminal_active;
