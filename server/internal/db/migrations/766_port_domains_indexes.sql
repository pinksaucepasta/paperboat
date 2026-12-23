-- +goose NO TRANSACTION
-- +goose Up
-- One live web tunnel per hostname, as before, and one live binding per hostname and route. IF EXISTS on the new names
-- clears an INVALID leftover on a rerun.
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.tunnel_domains_live_web_hostname_unique;
CREATE UNIQUE INDEX CONCURRENTLY tunnel_domains_live_web_hostname_unique ON paperboat.tunnel_domains (hostname) WHERE deleted_at IS NULL AND NOT port_only;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.tunnel_domains_live_route_hostname_unique;
CREATE UNIQUE INDEX CONCURRENTLY tunnel_domains_live_route_hostname_unique ON paperboat.tunnel_domains (route_id, hostname) WHERE deleted_at IS NULL;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.tunnel_domains_live_hostname_unique;

-- +goose Down
-- Forward only.
SELECT 1;
