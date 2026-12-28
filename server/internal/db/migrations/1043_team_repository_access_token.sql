-- +goose Up
-- On a server without a GitHub app a team's repository is read with an access token made for only that repository,
-- encrypted here, instead of with an installation of the app.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_config_repositories
 ALTER COLUMN installation_id DROP NOT NULL,
 ADD COLUMN token_ciphertext bytea,
 ADD COLUMN token_expires_at timestamptz,
 ADD CONSTRAINT team_config_repositories_one_credential CHECK (num_nonnulls(installation_id, token_ciphertext) = 1) NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
