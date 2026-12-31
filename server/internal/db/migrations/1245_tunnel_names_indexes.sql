-- +goose NO TRANSACTION
-- +goose Up
-- A tunnel may hold more than one name under the global tunnel domain; everything else keeps one name per port and domain.
-- 1246 drops the constraint that allowed one name for all. IF EXISTS clears an INVALID leftover on a rerun.
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.managed_hostnames_owner;
CREATE UNIQUE INDEX CONCURRENTLY managed_hostnames_owner ON paperboat.managed_hostnames (resource_kind, resource_id, port, domain) WHERE resource_kind <> 'tunnel';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.managed_hostnames_tunnel;
CREATE INDEX CONCURRENTLY managed_hostnames_tunnel ON paperboat.managed_hostnames (resource_id) WHERE resource_kind = 'tunnel';
-- An expired tunnel gives its name up (1246) but can be extended, so its row stays; the name may be another's meanwhile.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.tunnels_standing_stable_endpoint;
CREATE UNIQUE INDEX CONCURRENTLY tunnels_standing_stable_endpoint ON paperboat.tunnels (stable_endpoint) WHERE deleted_at IS NULL AND summary_code <> 'expired';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.tunnels_live_stable_endpoint;
RESET lock_timeout;

-- +goose Down
CREATE UNIQUE INDEX CONCURRENTLY tunnels_live_stable_endpoint ON paperboat.tunnels (stable_endpoint) WHERE deleted_at IS NULL;
DROP INDEX CONCURRENTLY paperboat.tunnels_standing_stable_endpoint;
DROP INDEX CONCURRENTLY paperboat.managed_hostnames_tunnel;
DROP INDEX CONCURRENTLY paperboat.managed_hostnames_owner;
