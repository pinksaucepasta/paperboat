-- +goose Up
SET lock_timeout = '5s';
ALTER TABLE paperboat.control_tunnel_nodes DROP COLUMN site;

-- +goose Down
SET lock_timeout = '5s';
ALTER TABLE paperboat.control_tunnel_nodes ADD COLUMN site text;
