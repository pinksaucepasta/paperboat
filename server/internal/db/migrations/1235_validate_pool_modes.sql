-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.selfhost_pool_policies VALIDATE CONSTRAINT selfhost_pool_modes, VALIDATE CONSTRAINT selfhost_pool_policies_installation_ids_check;

-- +goose Down
SELECT 1;
