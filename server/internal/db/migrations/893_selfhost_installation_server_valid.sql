-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.selfhost_installations VALIDATE CONSTRAINT selfhost_installations_server;

-- +goose Down
SELECT 1;
