-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- An ended preview keeps its endpoint (desired_state stays 'active') as long as its lease: 32,360 of 32,366 rows on prod.
-- endpoints_tunnel_id_key also holds their NULLs, so each edge pull walked all of them to find 6 tunnels (20 ms). The owner
-- indexes serve the takedown list of banned owners and the cascade of an account deletion.
-- A CONCURRENTLY build that was interrupted leaves an invalid index of this name; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.endpoints_active_tunnel;
CREATE INDEX CONCURRENTLY IF NOT EXISTS endpoints_active_tunnel ON paperboat.endpoints (tunnel_id) WHERE kind = 'tunnel' AND desired_state = 'active';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.endpoints_account;
CREATE INDEX CONCURRENTLY IF NOT EXISTS endpoints_account ON paperboat.endpoints (account_id);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.endpoints_owner_team;
CREATE INDEX CONCURRENTLY IF NOT EXISTS endpoints_owner_team ON paperboat.endpoints (owner_team_id) WHERE owner_team_id IS NOT NULL;

-- +goose Down
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.endpoints_active_tunnel;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.endpoints_account;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.endpoints_owner_team;
