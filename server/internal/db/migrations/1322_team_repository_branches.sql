-- +goose Up
SET LOCAL lock_timeout = '5s';
-- A person has one row of their own per GitHub repository. The rows a team's connection gives them are per team and
-- branch: two teams may connect the same repository, and a rule may move to another branch.
DROP INDEX paperboat.control_config_repositories_external_identity;
-- small-table
CREATE UNIQUE INDEX control_config_repositories_external_identity ON paperboat.control_config_repositories
    USING btree (owner_user_id, provider, external_repository_id)
    WHERE (external_repository_id IS NOT NULL AND credential_capability IS DISTINCT FROM 'team_repository');

-- +goose Down
-- Forward only.
