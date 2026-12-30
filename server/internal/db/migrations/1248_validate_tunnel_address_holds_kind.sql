-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.tunnel_address_holds VALIDATE CONSTRAINT tunnel_address_holds_kind_check;

-- +goose Down
SELECT 1;
