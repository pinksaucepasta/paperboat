-- +goose NO TRANSACTION
-- +goose Up
-- 1029 looks for held sends of every machine that comes online: the few rows this index holds, whatever the size of the
-- table.
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.team_inbox_requests_held;
CREATE INDEX CONCURRENTLY team_inbox_requests_held ON paperboat.team_inbox_requests (stored_machine_id) WHERE held_machine_id IS NOT NULL AND status IN ('approved', 'consumed');

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS paperboat.team_inbox_requests_held;
