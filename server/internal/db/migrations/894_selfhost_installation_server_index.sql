-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- A CONCURRENTLY build that was interrupted leaves an invalid index of this name; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.selfhost_installations_server;
CREATE INDEX CONCURRENTLY selfhost_installations_server ON paperboat.selfhost_installations (server_id) WHERE server_id IS NOT NULL;
RESET lock_timeout;

-- +goose Down
DROP INDEX CONCURRENTLY paperboat.selfhost_installations_server;
