-- +goose Up
-- What a team's provider sent and how it was answered, failed sign-ins too, so that an admin sees why somebody is missing
-- (server/ee/teamidentity); and when a connection stopped working, so that the owner and the admins hear of it once.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.team_company_log (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 team_id text NOT NULL,
 at timestamptz NOT NULL DEFAULT now(),
 source text NOT NULL CHECK (source IN ('sign_in','directory')),
 action text NOT NULL CHECK (char_length(action) <= 40),
 subject text NOT NULL CHECK (char_length(subject) <= 320),
 ok boolean NOT NULL,
 answer text NOT NULL CHECK (char_length(answer) <= 300)
);
CREATE INDEX team_company_log_team ON paperboat.team_company_log(team_id, source, id DESC);
CREATE INDEX team_company_log_at ON paperboat.team_company_log(at);
-- A row: it fails since then. It goes with the first success.
CREATE TABLE paperboat.team_company_failures (
 team_id text NOT NULL,
 source text NOT NULL CHECK (source IN ('sign_in','directory')),
 since timestamptz NOT NULL DEFAULT now(),
 times int NOT NULL DEFAULT 1,
 told boolean NOT NULL DEFAULT false,
 PRIMARY KEY (team_id, source)
);
-- People whom the provider took out within an hour of left_since.
ALTER TABLE paperboat.team_scim
 ADD COLUMN left_since timestamptz,
 ADD COLUMN left_last timestamptz,
 ADD COLUMN left_count int NOT NULL DEFAULT 0,
 ADD COLUMN left_told boolean NOT NULL DEFAULT false;
-- Whom the provider had taken out of the team: its id for them, so that they are back once it gives them again.
ALTER TABLE paperboat.team_members ADD COLUMN directory_returns text;
-- Members a group named before the provider sent the person: value is what it named them by.
CREATE TABLE paperboat.team_scim_expected (
 team_id text NOT NULL,
 group_id text NOT NULL,
 value text NOT NULL CHECK (char_length(value) BETWEEN 1 AND 320),
 PRIMARY KEY (team_id, group_id, value),
 FOREIGN KEY (team_id, group_id) REFERENCES paperboat.team_scim_groups(team_id, id) ON DELETE CASCADE
);
CREATE INDEX team_scim_users_external ON paperboat.team_scim_users(team_id, external_id);
CREATE INDEX team_scim_expected_value ON paperboat.team_scim_expected(team_id, lower(value));
-- Whom the provider deleted, not only turned off, so that joining on first sign-in does not take them back.
CREATE TABLE paperboat.team_directory_removed (
 team_id text NOT NULL REFERENCES paperboat.team_scim(team_id) ON DELETE CASCADE,
 email text NOT NULL,
 removed_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (email, team_id)
);
CREATE INDEX team_directory_removed_team ON paperboat.team_directory_removed(team_id, removed_at);

-- +goose Down
-- Forward only (zero users).
SELECT 1;
