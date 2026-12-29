-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Make active terminal names and the default terminal unique per (machine, owner, workspace) so the same owner can
-- keep a name or default terminal in Personal and in each team sharing the machine.
DROP INDEX IF EXISTS paperboat.user_machine_terminal_sessions_active_name;
CREATE UNIQUE INDEX user_machine_terminal_sessions_active_name
  ON paperboat.user_machine_terminal_sessions USING btree (user_machine_id, owner_account, coalesce(owner_team_id, ''), lower(name))
  WHERE (deleted_at IS NULL);

DROP INDEX IF EXISTS paperboat.user_machine_terminal_sessions_one_default;
CREATE UNIQUE INDEX user_machine_terminal_sessions_one_default
  ON paperboat.user_machine_terminal_sessions USING btree (user_machine_id, owner_account, coalesce(owner_team_id, ''))
  WHERE (is_default AND (deleted_at IS NULL));

-- +goose Down
-- Forward only.
