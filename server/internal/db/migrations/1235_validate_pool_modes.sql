-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.selfhost_pool_policies VALIDATE CONSTRAINT selfhost_pool_modes;

-- +goose Down
SELECT 1;
