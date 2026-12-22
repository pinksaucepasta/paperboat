-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- An ended preview keeps its assignments (desired='removed') as long as its lease, 30 days: 64,800 of 64,834 rows on prod.
-- Marking a lost carrier's routes down read every row of the edge (11,285 buffers, 32 ms, 1.8/s). This holds only the
-- rows being served.
-- A CONCURRENTLY build that was interrupted leaves an invalid index of this name; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.endpoint_edge_assignments_carrier_ready;
CREATE INDEX CONCURRENTLY IF NOT EXISTS endpoint_edge_assignments_carrier_ready ON paperboat.endpoint_edge_assignments (carrier_session_id) WHERE observed_ready;

-- +goose Down
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.endpoint_edge_assignments_carrier_ready;
