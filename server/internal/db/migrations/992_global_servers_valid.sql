-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.selfhost_servers VALIDATE CONSTRAINT selfhost_servers_scope_kind_check;

-- +goose Down
SELECT 1;
