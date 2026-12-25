-- +goose Up
-- A hostname is bound to one route, though several (paths) may answer at it. While that route is disabled another one
-- holds the hostname; this is the route it goes back to (tunnelv1 handOverDomainsTx).
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.tunnel_domains ADD COLUMN home_route_id text;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.tunnel_domains DROP COLUMN home_route_id;
