-- +goose NO TRANSACTION
-- +goose Up
-- Retention deletes edge usage receipts by age (created_at), a batch of the oldest rows at a time from this index.
SET lock_timeout = '5s';
-- A failed concurrent build leaves an INVALID index that IF NOT EXISTS would keep: drop any leftover, then build.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.control_usage_receipts_created;
CREATE INDEX CONCURRENTLY control_usage_receipts_created ON paperboat.control_usage_receipts (created_at);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS paperboat.control_usage_receipts_created;
