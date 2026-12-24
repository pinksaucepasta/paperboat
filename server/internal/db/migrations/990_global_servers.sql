-- +goose Up
-- The nodes for everyone (scope global) are servers too: the admin panel adds and shows them as the console does a workspace's own.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.selfhost_servers DROP CONSTRAINT selfhost_servers_scope_kind_check,
    ADD CONSTRAINT selfhost_servers_scope_kind_check CHECK (scope_kind IN ('account','team','global')) NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
