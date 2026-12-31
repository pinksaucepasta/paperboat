-- +goose Up
-- The groups a team's own provider names at sign-in: those of each person, and what the last test sign-in brought.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_company_identities ADD COLUMN groups text[] NOT NULL DEFAULT '{}',
 -- never: the last sign-in did not ask for them, or there was none. known: groups are those of the last answer, also none. left_out: the provider said that it
 -- left them out, and groups are older ones.
 ADD COLUMN groups_state text NOT NULL DEFAULT 'never' CHECK (groups_state IN ('never','known','left_out'));
ALTER TABLE paperboat.team_oidc_providers
 ADD COLUMN groups_tested_at timestamptz,
 -- NULL: the provider sent no groups claim in the test.
 ADD COLUMN groups_tested text[],
 -- Why somebody's groups could not be read at their last sign-in; nothing was changed then.
 ADD COLUMN groups_problem text;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
