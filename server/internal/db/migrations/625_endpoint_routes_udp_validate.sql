-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.endpoint_routes VALIDATE CONSTRAINT endpoint_routes_protocol_check;

-- +goose Down
SELECT 1;
