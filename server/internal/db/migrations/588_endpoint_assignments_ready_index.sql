-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- Ended previews keep removed assignments for 30 days and far outnumber served ones; this index holds only the rows
-- being served. An interrupted CONCURRENTLY build leaves an invalid index; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.endpoint_edge_assignments_carrier_ready;
CREATE INDEX CONCURRENTLY IF NOT EXISTS endpoint_edge_assignments_carrier_ready ON paperboat.endpoint_edge_assignments (carrier_session_id) WHERE observed_ready;

-- +goose Down
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.endpoint_edge_assignments_carrier_ready;
