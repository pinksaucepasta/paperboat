-- +goose Up
-- An install command made with a team's API token adds a machine that belongs to the team; one a person makes adds their
-- own, shared with it. Constant default: metadata-only column add, no table rewrite.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_pairings ADD COLUMN by_team_token boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE paperboat.user_machine_pairings DROP COLUMN by_team_token;
