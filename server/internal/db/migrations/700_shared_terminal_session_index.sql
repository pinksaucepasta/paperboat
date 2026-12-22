-- +goose NO TRANSACTION
-- +goose Up
-- 701 looks for live viewers of shared terminals on every team, policy, binding and machine change: the few rows this
-- index holds, whatever the size of the table.
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.user_machine_access_sessions_shared_terminal_active;
CREATE INDEX CONCURRENTLY user_machine_access_sessions_shared_terminal_active ON paperboat.user_machine_access_sessions (user_machine_id) WHERE state = 'active' AND terminal_role IN ('viewer', 'interactive');

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS paperboat.user_machine_access_sessions_shared_terminal_active;
