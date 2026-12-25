-- +goose Up
-- Validates the check 1037 added NOT VALID (SHARE UPDATE EXCLUSIVE: writers keep going).
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843); -- tunnel_routes triggers lock shared 443 names
ALTER TABLE paperboat.tunnel_routes VALIDATE CONSTRAINT tunnel_routes_origin_address_check;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
