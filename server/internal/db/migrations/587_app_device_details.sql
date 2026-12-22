-- +goose Up
SET LOCAL lock_timeout = '5s';
-- What the Paperboat app says it runs on, reported by the app itself each time it starts (PUT /v1/apps/{app_id}/device);
-- NULL until it has, and always for a session that is not an app's.
ALTER TABLE paperboat.cli_client_sessions ADD COLUMN app_model text, ADD COLUMN app_os_version text, ADD COLUMN app_version text;

-- +goose Down
ALTER TABLE paperboat.cli_client_sessions DROP COLUMN app_model, DROP COLUMN app_os_version, DROP COLUMN app_version;
