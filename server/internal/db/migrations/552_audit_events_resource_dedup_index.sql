-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- The offline-audit dedup check (usermachines RecordOfflineAuditBacklog) reads a machine's prior idempotency keys by
-- resource_type, resource_id and idempotency_key. Leading with resource_id makes it an index-only scan; audit_events is
-- append-only, so the index costs inserts only. An interrupted CONCURRENTLY build leaves an invalid index; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_resource_dedup;
CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_events_resource_dedup
  ON paperboat.audit_events (resource_id, resource_type, idempotency_key);

-- +goose Down
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_resource_dedup;
