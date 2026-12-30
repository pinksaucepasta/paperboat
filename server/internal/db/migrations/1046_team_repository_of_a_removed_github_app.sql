-- +goose Up
-- The GitHub App this repository was connected through was removed: only connecting it again helps, also with a new app.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_config_repositories ADD COLUMN app_removed boolean NOT NULL DEFAULT false;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
