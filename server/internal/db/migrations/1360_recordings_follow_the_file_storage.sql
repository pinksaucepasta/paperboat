-- +goose Up
-- The file storage changed before this recording was all copied to it: its machine copies it again from the first segment.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.session_recordings ADD COLUMN archive_restart boolean NOT NULL DEFAULT false;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
