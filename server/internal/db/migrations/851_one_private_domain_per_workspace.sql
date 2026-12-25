-- +goose NO TRANSACTION
-- +goose Up
-- One private domain per workspace: its computers show one name for each machine. challenge_reference names the workspace.
-- IF EXISTS clears an INVALID leftover on a rerun.
SET lock_timeout = '5s';
ALTER TABLE paperboat.workspace_domains VALIDATE CONSTRAINT workspace_domains_purpose;
ALTER TABLE paperboat.workspace_domains VALIDATE CONSTRAINT workspace_domains_private_no_certificate;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.workspace_domains_one_private;
CREATE UNIQUE INDEX CONCURRENTLY workspace_domains_one_private ON paperboat.workspace_domains (challenge_reference) WHERE purpose = 'private';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS paperboat.workspace_domains_one_private;
