-- +goose Up
-- Validates the checks 556 added NOT VALID (SHARE UPDATE EXCLUSIVE: writers keep going).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.session_recordings VALIDATE CONSTRAINT session_recordings_kind_check;
ALTER TABLE paperboat.session_recordings VALIDATE CONSTRAINT session_recordings_command_sealed_check;
ALTER TABLE paperboat.session_recordings VALIDATE CONSTRAINT session_recordings_run_as_check;
ALTER TABLE paperboat.session_recordings VALIDATE CONSTRAINT session_recordings_exec_fields_check;

-- +goose Down
-- Forward only.
