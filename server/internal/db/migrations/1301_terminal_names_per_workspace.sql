-- +goose NO TRANSACTION
-- +goose Up
-- Active terminal names and the default terminal are unique per (machine, owner, workspace), so the same owner can keep a name or
-- default terminal in Personal and in each team sharing the machine. Built beside the old indexes, which ask for more, so terminals
-- are written meanwhile. An interrupted build leaves an invalid index: dropped first.
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.user_machine_terminal_sessions_active_name_next;
CREATE UNIQUE INDEX CONCURRENTLY user_machine_terminal_sessions_active_name_next
  ON paperboat.user_machine_terminal_sessions USING btree (user_machine_id, owner_account, coalesce(owner_team_id, ''), lower(name))
  WHERE (deleted_at IS NULL);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.user_machine_terminal_sessions_active_name;
ALTER INDEX paperboat.user_machine_terminal_sessions_active_name_next RENAME TO user_machine_terminal_sessions_active_name;

DROP INDEX CONCURRENTLY IF EXISTS paperboat.user_machine_terminal_sessions_one_default_next;
CREATE UNIQUE INDEX CONCURRENTLY user_machine_terminal_sessions_one_default_next
  ON paperboat.user_machine_terminal_sessions USING btree (user_machine_id, owner_account, coalesce(owner_team_id, ''))
  WHERE (is_default AND (deleted_at IS NULL));
DROP INDEX CONCURRENTLY IF EXISTS paperboat.user_machine_terminal_sessions_one_default;
ALTER INDEX paperboat.user_machine_terminal_sessions_one_default_next RENAME TO user_machine_terminal_sessions_one_default;
RESET lock_timeout;

-- +goose Down
-- Forward only.
