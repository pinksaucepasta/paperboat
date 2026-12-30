-- +goose Up
-- The groups that a sign-in provider of a server with its own accounts names, and the teams and roles they give.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.sign_in_provider_groups (
 provider_id text NOT NULL REFERENCES paperboat.sign_in_providers(id) ON DELETE CASCADE,
 group_name text NOT NULL CHECK (char_length(group_name) BETWEEN 1 AND 256),
 team_id text NOT NULL REFERENCES paperboat.teams(team_id) ON DELETE CASCADE,
 role text NOT NULL CHECK (role IN ('member','admin','auditor')),
 PRIMARY KEY (provider_id, group_name, team_id)
);
CREATE INDEX sign_in_provider_groups_team ON paperboat.sign_in_provider_groups(team_id);
ALTER TABLE paperboat.user_identities ADD COLUMN groups text[] NOT NULL DEFAULT '{}'; -- of the last sign-in
ALTER TABLE paperboat.sign_in_providers
 ADD COLUMN groups_tested_at timestamptz,
 -- NULL: the provider sent no groups claim in the test.
 ADD COLUMN groups_tested text[],
 -- Why somebody's groups could not be read or used at their last sign-in.
 ADD COLUMN groups_problem text;
ALTER TABLE paperboat.sign_in_provider_trips
 DROP CONSTRAINT sign_in_provider_trips_purpose_check,
 ADD CONSTRAINT sign_in_provider_trips_purpose_check CHECK (CASE WHEN team_id IS NULL
  THEN provider_id IS NOT NULL AND purpose IN ('sign_in','connect','admin_panel','test')
  ELSE provider_id IS NULL AND purpose IN ('company','company_test') END) NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
