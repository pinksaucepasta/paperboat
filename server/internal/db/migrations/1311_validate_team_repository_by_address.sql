-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_config_repositories VALIDATE CONSTRAINT team_config_repositories_external_repository_id_check;
ALTER TABLE paperboat.team_config_repositories VALIDATE CONSTRAINT team_config_repositories_one_credential;

-- +goose Down
-- Forward only.
SELECT 1;
