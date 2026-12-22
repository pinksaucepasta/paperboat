-- +paperboat post-deploy
-- +goose Up
-- A terminal's folder, title and the people attached to it are read from its machine over an encrypted channel
-- (shared/terminaldetails); no server code names these columns. Post-deploy: the previous server still reads them.
SET lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_terminal_sessions
    DROP COLUMN IF EXISTS launch_cwd,
    DROP COLUMN IF EXISTS title,
    DROP COLUMN IF EXISTS runtime_participants;

-- +goose Down
-- Forward only (zero users): what the columns held is not rebuilt.
SELECT 1;
