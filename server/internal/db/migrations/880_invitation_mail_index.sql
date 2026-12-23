-- +goose NO TRANSACTION
-- +goose Up
-- Each deleted mail looks for the invitation that names it: here in 882, and in every retention run.
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.team_invitations_latest_mail;
CREATE INDEX CONCURRENTLY team_invitations_latest_mail ON paperboat.team_invitations (latest_mail_id) WHERE latest_mail_id IS NOT NULL;

-- +goose Down
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.team_invitations_latest_mail;
