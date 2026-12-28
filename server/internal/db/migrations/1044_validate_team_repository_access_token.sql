-- +goose Up
-- Validates the check 1043 added NOT VALID (SHARE UPDATE EXCLUSIVE: writers keep going).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_config_repositories VALIDATE CONSTRAINT team_config_repositories_one_credential;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
