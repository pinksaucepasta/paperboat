-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_access_sessions VALIDATE CONSTRAINT machine_access_session_purpose;

-- +goose Down
-- Forward only.
