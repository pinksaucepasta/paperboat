-- +goose Up
-- One route deleted leaves the tunnel's list of people to its other routes. Before 1011 keeps one row for each tunnel, or
-- the route that row named would take the list along.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
DROP TRIGGER tunnel_routes_viewer_policies_delete ON paperboat.tunnel_routes;
DROP FUNCTION paperboat.delete_tunnel_route_viewer_policies();

-- +goose Down
-- Forward only (zero users).
SELECT 1;
