-- +goose Up
-- The server an installation is a part of; NULL for Paperboat's own nodes.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.selfhost_installations ADD COLUMN server_id text;
ALTER TABLE paperboat.selfhost_installations ADD CONSTRAINT selfhost_installations_server FOREIGN KEY (server_id)
    REFERENCES paperboat.selfhost_servers(server_id) ON DELETE SET NULL NOT VALID;

-- +goose Down
ALTER TABLE paperboat.selfhost_installations DROP COLUMN server_id;
