-- +paperboat post-deploy
-- +goose Up
-- No server code names the readable file list; the previous server still wrote it.
SET lock_timeout = '5s';
ALTER TABLE paperboat.team_inbox_requests DROP COLUMN IF EXISTS manifest;

-- +goose Down
-- Forward only (zero users): what the column held is not rebuilt.
SELECT 1;
