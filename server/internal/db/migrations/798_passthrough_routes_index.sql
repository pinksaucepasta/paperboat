-- +goose Up
SET lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
-- Every new preview looks for a passthrough route with its name; few routes are passthrough.
-- small-table
CREATE INDEX tunnel_routes_passthrough ON paperboat.tunnel_routes (tunnel_id) WHERE protocol = 'tls';

-- +goose Down
SET lock_timeout = '5s';
DROP INDEX paperboat.tunnel_routes_passthrough;
