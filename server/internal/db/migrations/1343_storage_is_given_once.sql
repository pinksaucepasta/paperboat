-- +goose Up
-- A machine gives the server its new file storage once: afterwards it cannot undo what an admin chose since.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.installation_join_codes ADD COLUMN storage_given boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE paperboat.installation_join_codes DROP COLUMN storage_given;
