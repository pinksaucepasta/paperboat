-- +goose NO TRANSACTION
-- +goose Up
-- An ended tunnel's address is still held by managed_hostnames; only a machine's own names (private access) are used
-- again by the next lease, so tunnels themselves are unique by address while they live (834 drops the whole-table
-- constraint).
-- Ended temporary tunnels stay in the history and soon outnumber the live ones of a machine: tunnels_live_by_host.
-- IF EXISTS clears an INVALID leftover on a rerun.
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.tunnels_live_stable_endpoint;
CREATE UNIQUE INDEX CONCURRENTLY tunnels_live_stable_endpoint ON paperboat.tunnels (stable_endpoint) WHERE deleted_at IS NULL;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.tunnels_live_by_host;
CREATE INDEX CONCURRENTLY tunnels_live_by_host ON paperboat.tunnels (created_by_host_id, created_at DESC, id DESC) WHERE deleted_at IS NULL;

-- +goose Down
-- Forward only.
SELECT 1;
