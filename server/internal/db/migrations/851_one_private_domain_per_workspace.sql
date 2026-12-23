-- +goose Up
-- One private domain per workspace: its computers show one name for each machine. challenge_reference names the workspace.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.workspace_domains VALIDATE CONSTRAINT workspace_domains_purpose;
ALTER TABLE paperboat.workspace_domains VALIDATE CONSTRAINT workspace_domains_private_no_certificate;
-- small-table: a workspace has a handful of domains.
CREATE UNIQUE INDEX workspace_domains_one_private ON paperboat.workspace_domains (challenge_reference) WHERE purpose = 'private';

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP INDEX paperboat.workspace_domains_one_private;
