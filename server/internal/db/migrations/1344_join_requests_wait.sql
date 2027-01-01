-- +goose Up
-- A join that failed waits, so that one team with a declined card does not keep everybody else out; and a member keeps the role
-- they had before the directory listed them, until one of its groups gives them a role (server/ee/teamidentity). A join counts
-- from the sign-in that asked for it, however long it waits.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_jit_requests ADD COLUMN retry_after timestamptz, ADD COLUMN signed_in_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE paperboat.team_members ADD COLUMN directory_role_kept boolean NOT NULL DEFAULT false;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
