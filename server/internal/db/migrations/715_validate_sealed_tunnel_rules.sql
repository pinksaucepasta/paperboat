-- +goose Up
SET lock_timeout = '5s';
ALTER TABLE paperboat.tunnel_routes VALIDATE CONSTRAINT tunnel_routes_sealed_rules_check;

-- +goose Down
SELECT 1;
