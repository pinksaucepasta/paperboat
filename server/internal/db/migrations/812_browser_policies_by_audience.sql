-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- The terminal list asks which terminals are open to an email or a team. Every terminal has a policy row, nearly all of them
-- the owner's alone, and without these indexes each list read them all.
-- A CONCURRENTLY build that was interrupted leaves an invalid index of this name; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.terminal_browser_access_policies_emails;
CREATE INDEX CONCURRENTLY terminal_browser_access_policies_emails
  ON paperboat.terminal_browser_access_policies USING gin (allowed_emails) WHERE audience='specific_emails';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.terminal_browser_access_policies_team;
CREATE INDEX CONCURRENTLY terminal_browser_access_policies_team
  ON paperboat.terminal_browser_access_policies (team_id) WHERE audience='team';

-- +goose Down
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.terminal_browser_access_policies_team;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.terminal_browser_access_policies_emails;
