-- +paperboat post-deploy
-- +goose Up
-- The WorkOS directory wrote these; the provider's people are in team_scim_users since 1385, and nothing reads them.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_identity_state DROP COLUMN directory, DROP COLUMN directory_groups, DROP COLUMN directory_users;

-- +goose Down
-- Forward only.
SELECT 1;
