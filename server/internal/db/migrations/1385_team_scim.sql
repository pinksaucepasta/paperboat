-- +goose Up
-- Our own SCIM server (server/ee/teamidentity): what a team's provider said about its people and groups. The team's members
-- are made equal to it by the sync; WorkOS syncs directories no more.
SET LOCAL lock_timeout = '5s';
-- A row: SCIM is on. Every change counts revision up; the sync is done when it applied that revision.
CREATE TABLE paperboat.team_scim (
 team_id text PRIMARY KEY,
 revision bigint NOT NULL DEFAULT 1,
 synced_revision bigint NOT NULL DEFAULT 0,
 synced_at timestamptz,
 sync_error text CHECK (sync_error IS NULL OR char_length(sync_error) <= 200),
 retry_after timestamptz,
 created_at timestamptz NOT NULL DEFAULT now()
);
-- Two at most, so that a new one can be entered at the provider before the old one goes. Only the hash is kept.
CREATE TABLE paperboat.team_scim_tokens (
 id text PRIMARY KEY,
 team_id text NOT NULL REFERENCES paperboat.team_scim(team_id) ON DELETE CASCADE,
 secret_hash bytea NOT NULL UNIQUE,
 created_by text NOT NULL,
 -- Made with a setup link: somebody else than created_by has it.
 by_link boolean NOT NULL DEFAULT false,
 created_at timestamptz NOT NULL DEFAULT now(),
 last_used_at timestamptz
);
CREATE INDEX team_scim_tokens_team ON paperboat.team_scim_tokens(team_id);
-- attributes is what the provider reads back; the columns are what counts here. email is empty without a usable address.
CREATE TABLE paperboat.team_scim_users (
 team_id text NOT NULL REFERENCES paperboat.team_scim(team_id) ON DELETE CASCADE,
 id text NOT NULL,
 user_name text NOT NULL,
 external_id text NOT NULL DEFAULT '',
 email text NOT NULL DEFAULT '',
 active boolean NOT NULL,
 attributes jsonb NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (team_id, id)
);
CREATE UNIQUE INDEX team_scim_users_name ON paperboat.team_scim_users(team_id, lower(user_name));
CREATE INDEX team_scim_users_email ON paperboat.team_scim_users(team_id, email);
CREATE TABLE paperboat.team_scim_groups (
 team_id text NOT NULL REFERENCES paperboat.team_scim(team_id) ON DELETE CASCADE,
 id text NOT NULL,
 name text NOT NULL,
 external_id text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (team_id, id)
);
CREATE UNIQUE INDEX team_scim_groups_name ON paperboat.team_scim_groups(team_id, lower(name));
CREATE TABLE paperboat.team_scim_members (
 team_id text NOT NULL,
 group_id text NOT NULL,
 user_id text NOT NULL,
 PRIMARY KEY (team_id, group_id, user_id),
 FOREIGN KEY (team_id, group_id) REFERENCES paperboat.team_scim_groups(team_id, id) ON DELETE CASCADE,
 FOREIGN KEY (team_id, user_id) REFERENCES paperboat.team_scim_users(team_id, id) ON DELETE CASCADE
);
CREATE INDEX team_scim_members_user ON paperboat.team_scim_members(team_id, user_id);

-- +goose Down
-- Forward only (zero users).
SELECT 1;
