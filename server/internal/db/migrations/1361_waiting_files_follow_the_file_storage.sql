-- +goose Up
-- The file storage changed while these files were uploaded to it: their sender uploads them again from the first part.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_inbox_requests ADD COLUMN stored_restart boolean NOT NULL DEFAULT false;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
