-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- The billing overview and every browser terminal admission count a workspace's open terminals
-- (WHERE workspace_id=$ AND resource_kind='terminal' ...); the table's only index is on retain_until, so each count read it all.
-- Not covering attached_until: the edge renews it, and an indexed column would make every renewal a non-HOT update.
-- A CONCURRENTLY build that was interrupted leaves an invalid index of this name; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.native_usage_authorities_workspace_kind;
CREATE INDEX CONCURRENTLY IF NOT EXISTS native_usage_authorities_workspace_kind
  ON paperboat.native_usage_authorities (workspace_id, resource_kind, resource_id);

-- +goose Down
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.native_usage_authorities_workspace_kind;
