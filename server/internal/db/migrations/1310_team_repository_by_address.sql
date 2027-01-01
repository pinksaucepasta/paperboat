-- +goose Up
-- A team also connects repositories by their address (GitLab, its own Git server, ssh, a path): the server holds no
-- credential for one, and its ID is git_ and a digest of the address.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_config_repositories
 DROP CONSTRAINT team_config_repositories_external_repository_id_check,
 DROP CONSTRAINT team_config_repositories_one_credential,
 ADD CONSTRAINT team_config_repositories_external_repository_id_check CHECK (external_repository_id ~ '^([1-9][0-9]{0,18}|git_[0-9a-f]{32})$') NOT VALID,
 ADD CONSTRAINT team_config_repositories_one_credential CHECK (num_nonnulls(installation_id, token_ciphertext) = CASE WHEN external_repository_id LIKE 'git\_%' THEN 0 ELSE 1 END) NOT VALID;

-- +goose Down
-- Forward only.
SELECT 1;
