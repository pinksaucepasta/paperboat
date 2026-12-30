-- +goose NO TRANSACTION
-- +goose Up
-- The admin panel's Errors page groups live errors by program, operation and code, newest first, and an error's page
-- lists other occurrences of the same error.
SET lock_timeout = '5s';
-- A CONCURRENTLY build that was interrupted leaves an invalid index of this name; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.support_report_groups_error;
CREATE INDEX CONCURRENTLY support_report_groups_error ON paperboat.support_report_groups (component, operation, code, last_seen DESC);
RESET lock_timeout;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS paperboat.support_report_groups_error;
