-- +goose Up
-- Which client version each machine runs, from the reporter_version of its runtime observation. Written by the
-- heartbeat's existing UPDATE and watched by no topic trigger.
ALTER TABLE paperboat.user_machines ADD COLUMN reporter_version text;

-- +goose Down
ALTER TABLE paperboat.user_machines DROP COLUMN reporter_version;
