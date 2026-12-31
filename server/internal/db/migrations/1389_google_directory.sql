-- +goose Up
-- A team whose people and groups are read from Google's Directory API: a row next to team_scim, which holds what was read the
-- same way as what other providers send (server/ee/teamidentity/google.go).
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.team_google_directory (
 team_id text PRIMARY KEY REFERENCES paperboat.team_scim(team_id) ON DELETE CASCADE,
 client_email text NOT NULL CHECK (char_length(client_email) <= 320),
 key_cipher bytea NOT NULL,
 saved_by text NOT NULL,
 by_link boolean NOT NULL DEFAULT false, -- with a setup link, as team_scim_tokens.by_link
 saved_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 due_at timestamptz NOT NULL DEFAULT now(),
 -- When the last read that was applied began, and when a mapping changed: until a read began after it, the members of a newly
 -- mapped group are not known, and nobody is added or removed.
 read_at timestamptz,
 mapped_at timestamptz,
 read_error text CHECK (char_length(read_error) <= 300),
 -- How many people the last read would remove, when that is more than half: an admin says yes first.
 held int NOT NULL DEFAULT 0,
 confirmed boolean NOT NULL DEFAULT false
);
CREATE INDEX team_google_directory_due ON paperboat.team_google_directory(due_at);

-- +goose Down
-- Forward only (zero users).
SELECT 1;
