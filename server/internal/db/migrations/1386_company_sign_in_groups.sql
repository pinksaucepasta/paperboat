-- +goose Up
-- The groups a team's own provider names at sign-in: those of each person, and what the last test sign-in brought.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_company_identities ADD COLUMN groups text[] NOT NULL DEFAULT '{}',
 -- The provider did not say the groups at the last sign-in, and none are known from before.
 ADD COLUMN groups_left_out boolean NOT NULL DEFAULT false;
ALTER TABLE paperboat.team_oidc_providers
 ADD COLUMN groups_tested_at timestamptz,
 -- NULL: the provider sent no groups claim in the test.
 ADD COLUMN groups_tested text[],
 -- Why somebody's groups could not be read at their last sign-in; nothing was changed then.
 ADD COLUMN groups_problem text;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
