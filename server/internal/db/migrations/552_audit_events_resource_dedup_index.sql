-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- The offline-audit dedup check (usermachines/offline_audit.go RecordOfflineAuditBacklog)
-- reads every prior idempotency key of one machine before inserting a host batch:
-- WHERE resource_type = ANY($1) AND resource_id = $2 AND idempotency_key = ANY($3).
-- The existing indexes cannot answer it: idx_audit_events_resource stops after
-- (resource_type, resource_id) and heap-fetches every row of the machine to filter
-- keys (337k rows prod: 42 calls x 55 ms); the idempotency_scope unique index leads
-- with event_type, which the predicate does not have. Leading with the single-value
-- equality (resource_id, few hundred machines over 337k rows) makes the probe an
-- index-only scan. audit_events is append-only (reject_audit_event_mutation), so the
-- extra index costs INSERTs only, never UPDATEs.
-- A CONCURRENTLY build that was interrupted leaves an invalid index of this name; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_resource_dedup;
CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_events_resource_dedup
  ON paperboat.audit_events (resource_id, resource_type, idempotency_key);

-- +goose Down
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_resource_dedup;
