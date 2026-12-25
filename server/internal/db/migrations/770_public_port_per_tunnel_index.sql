-- +goose NO TRANSACTION
-- +goose Up
-- A public port number is taken once per pool of edges (migration 771), so a route's number is unique within its
-- tunnel only; which tunnel holds it is decided by paperboat.tunnel_public_ports alone, which already covered both indexes.
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.tunnel_routes_public_port_per_tunnel;
CREATE UNIQUE INDEX CONCURRENTLY tunnel_routes_public_port_per_tunnel ON paperboat.tunnel_routes (tunnel_id, protocol, public_tcp_port)
 WHERE protocol IN ('tcp','udp') AND desired_state <> 'deleted';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.tunnel_routes_public_tcp_port;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.tunnel_routes_public_udp_port;

-- +goose Down
-- Forward only.
SELECT 1;
