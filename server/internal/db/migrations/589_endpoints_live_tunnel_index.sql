-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- Ended previews keep their endpoints and endpoints_tunnel_id_key holds their NULLs, so each edge pull walked them all.
-- The owner indexes serve the takedown list of banned owners and account deletion. An interrupted CONCURRENTLY build
-- leaves an invalid index; drop it first.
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
