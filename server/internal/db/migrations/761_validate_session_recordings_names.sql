-- +goose Up
-- Validates the checks 760 added NOT VALID (SHARE UPDATE EXCLUSIVE: writers keep going).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.session_recordings VALIDATE CONSTRAINT session_recordings_exec_fields_check;
ALTER TABLE paperboat.session_recordings VALIDATE CONSTRAINT session_recordings_name_sealed_check;
ALTER TABLE paperboat.session_recordings VALIDATE CONSTRAINT session_recordings_key_sealed_check;

-- +goose Down
-- Forward only.
