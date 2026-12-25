-- +goose NO TRANSACTION
-- +goose Up
-- One private domain per workspace, any number of the installation's and one default among those. IF EXISTS clears an INVALID
-- leftover on a rerun.
SET lock_timeout = '5s';
ALTER TABLE paperboat.workspace_domains VALIDATE CONSTRAINT workspace_domains_owner;
ALTER TABLE paperboat.workspace_domains VALIDATE CONSTRAINT workspace_domains_default_owner;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.workspace_domains_private;
CREATE UNIQUE INDEX CONCURRENTLY workspace_domains_private ON paperboat.workspace_domains
    (challenge_reference, (CASE WHEN account_id IS NULL THEN hostname ELSE '' END)) WHERE purpose = 'private';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.workspace_domains_one_private;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.workspace_domains_one_default;
CREATE UNIQUE INDEX CONCURRENTLY workspace_domains_one_default ON paperboat.workspace_domains (is_default) WHERE is_default;

-- +goose Down
-- Forward only.
