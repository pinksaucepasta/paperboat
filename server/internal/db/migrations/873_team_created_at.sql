-- +goose Up
-- When the team was made: the admin panel lists the newest first. Its first member joined with it, which 874 fills in.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.teams ADD COLUMN created_at timestamptz NOT NULL DEFAULT now();

-- +goose Down
ALTER TABLE paperboat.teams DROP COLUMN created_at;
