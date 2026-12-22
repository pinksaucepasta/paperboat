-- +goose Up
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843); -- tunnel_routes triggers lock shared 443 names
ALTER TABLE paperboat.tunnel_routes VALIDATE CONSTRAINT tunnel_routes_proxy_protocol_check;
ALTER TABLE paperboat.tunnel_routes VALIDATE CONSTRAINT tunnel_routes_protocol_check;
ALTER TABLE paperboat.tunnel_routes VALIDATE CONSTRAINT tunnel_routes_origin_scheme_check;
ALTER TABLE paperboat.tunnel_routes VALIDATE CONSTRAINT tunnel_routes_public_tcp_binding_check;

-- +goose Down
SELECT 1;
