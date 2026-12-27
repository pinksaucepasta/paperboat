-- +goose Up
-- The agent reports a route whose target is an address tunnels never open.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.tunnel_route_origin_health DROP CONSTRAINT tunnel_route_origin_health_code_check;
ALTER TABLE paperboat.tunnel_route_origin_health ADD CONSTRAINT tunnel_route_origin_health_code_check
    CHECK (code IN ('refused', 'timeout', 'unreachable', 'tls', 'redirect_loop', 'certificate_changed', 'udp_over_tcp', 'blocked')) NOT VALID;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.tunnel_route_origin_health DROP CONSTRAINT tunnel_route_origin_health_code_check;
ALTER TABLE paperboat.tunnel_route_origin_health ADD CONSTRAINT tunnel_route_origin_health_code_check
    CHECK (code IN ('refused', 'timeout', 'unreachable', 'tls', 'redirect_loop', 'certificate_changed', 'udp_over_tcp')) NOT VALID;
