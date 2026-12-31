-- +goose Up
-- A link for the person who sets up a team's company sign-in and directory at its company, and has no account here. One per
-- team: a new one replaces it, cancelling or finishing ends it by its time. The link and the browsers it opened in are
-- stored as hashes only.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.team_setup_links (
 id text PRIMARY KEY,
 team_id text NOT NULL UNIQUE,
 created_by text NOT NULL,
 token_hash bytea NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
 created_at timestamptz NOT NULL DEFAULT now(),
 expires_at timestamptz NOT NULL,
 opened_at timestamptz
);
CREATE TABLE paperboat.team_setup_sessions (
 session_hash bytea PRIMARY KEY CHECK (octet_length(session_hash) = 32),
 link_id text NOT NULL REFERENCES paperboat.team_setup_links(id) ON DELETE CASCADE,
 created_at timestamptz NOT NULL DEFAULT now(),
 expires_at timestamptz NOT NULL
);
CREATE INDEX team_setup_sessions_link ON paperboat.team_setup_sessions(link_id);

-- +goose Down
-- Forward only (zero users).
SELECT 1;
