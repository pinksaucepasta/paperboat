-- +goose Up
-- A person can also use only Paperboat's relays.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.selfhost_pool_policies DROP CONSTRAINT selfhost_pool_modes, ADD CONSTRAINT selfhost_pool_modes CHECK (
 (capability='relay' AND scope_kind='account' AND mode IN('mixed','self-hosted-only','managed-only')) OR
 (capability='tunnel' AND mode IN('managed-only','self-hosted-only'))) NOT VALID;

-- +goose Down
SELECT 1;
