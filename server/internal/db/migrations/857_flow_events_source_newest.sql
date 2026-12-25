-- +goose NO TRANSACTION
-- +goose Up
-- A member's own page of Logs reads their newest flows in a team (flowlog.ownFlowsSQL). Account erasure uses it too, so
-- the index on the account alone goes.
SET lock_timeout = '5s';
-- A CONCURRENTLY build that was interrupted leaves an invalid index of this name; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.flow_events_source_newest;
CREATE INDEX CONCURRENTLY flow_events_source_newest
  ON paperboat.flow_events (src_account_id, workspace_id, started_at DESC, id) WHERE src_account_id IS NOT NULL;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.flow_events_source;

-- +goose Down
-- Forward only.
SELECT 1;
