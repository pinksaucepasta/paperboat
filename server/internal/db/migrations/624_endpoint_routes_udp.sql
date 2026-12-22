-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.endpoint_routes
    DROP CONSTRAINT endpoint_routes_protocol_check,
    ADD CONSTRAINT endpoint_routes_protocol_check CHECK (protocol IN ('http', 'ws', 'tcp', 'udp', 'tls', 'private_tcp')) NOT VALID;

-- +goose Down
SELECT 1;
