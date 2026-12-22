-- +goose Up
-- The agent reports a UDP route it serves over its slower TCP connection, because UDP is blocked on its network.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.tunnel_route_origin_health DROP CONSTRAINT tunnel_route_origin_health_code_check;
ALTER TABLE paperboat.tunnel_route_origin_health DROP CONSTRAINT tunnel_route_origin_health_check;
ALTER TABLE paperboat.tunnel_route_origin_health ADD CONSTRAINT tunnel_route_origin_health_code_check
    CHECK (code IN ('refused', 'timeout', 'unreachable', 'tls', 'redirect_loop', 'certificate_changed', 'udp_over_tcp')) NOT VALID;
ALTER TABLE paperboat.tunnel_route_origin_health ADD CONSTRAINT tunnel_route_origin_health_check
    CHECK ((state = 'unreachable') = (code IS NOT NULL AND code <> 'udp_over_tcp')) NOT VALID;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.tunnel_route_origin_health DROP CONSTRAINT tunnel_route_origin_health_code_check;
ALTER TABLE paperboat.tunnel_route_origin_health DROP CONSTRAINT tunnel_route_origin_health_check;
ALTER TABLE paperboat.tunnel_route_origin_health ADD CONSTRAINT tunnel_route_origin_health_code_check
    CHECK (code IN ('refused', 'timeout', 'unreachable', 'tls', 'redirect_loop', 'certificate_changed')) NOT VALID;
ALTER TABLE paperboat.tunnel_route_origin_health ADD CONSTRAINT tunnel_route_origin_health_check
    CHECK ((state = 'unreachable') = (code IS NOT NULL)) NOT VALID;
