-- +goose NO TRANSACTION
-- +goose Up
-- What the admin panel's log asks beside the actor and the resource: what staff did, what an event was also about (its
-- targets), and what one token, recipe or agent did. IF EXISTS clears an INVALID leftover on a rerun.
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_staff_cursor;
CREATE INDEX CONCURRENTLY audit_events_staff_cursor ON paperboat.audit_events (cursor_sequence DESC) WHERE actor_type = 'admin';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_targets;
CREATE INDEX CONCURRENTLY audit_events_targets ON paperboat.audit_events USING gin (targets jsonb_path_ops) WHERE targets IS NOT NULL;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_token_cursor;
CREATE INDEX CONCURRENTLY audit_events_token_cursor ON paperboat.audit_events (actor_token_id, cursor_sequence DESC) WHERE actor_token_id IS NOT NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_staff_cursor;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_targets;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_token_cursor;
