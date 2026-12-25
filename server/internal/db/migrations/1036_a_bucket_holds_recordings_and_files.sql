-- +paperboat post-deploy
-- +goose Up
-- A connected bucket holds recordings and files for offline machines; there is nothing to choose. Post-deploy: the
-- previous server still reads the columns, and an insert without them takes their default.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_buckets DROP COLUMN IF EXISTS use_files;
ALTER TABLE paperboat.personal_buckets DROP COLUMN IF EXISTS use_files;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_buckets ADD COLUMN IF NOT EXISTS use_files boolean NOT NULL DEFAULT false;
ALTER TABLE paperboat.personal_buckets ADD COLUMN IF NOT EXISTS use_files boolean NOT NULL DEFAULT false;
