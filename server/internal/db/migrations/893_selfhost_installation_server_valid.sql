-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.selfhost_installations VALIDATE CONSTRAINT selfhost_installations_server;
CREATE INDEX selfhost_installations_server ON paperboat.selfhost_installations (server_id) WHERE server_id IS NOT NULL;

-- +goose Down
DROP INDEX paperboat.selfhost_installations_server;
