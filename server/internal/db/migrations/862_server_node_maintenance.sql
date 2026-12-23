-- +goose Up
-- Whether each server refuses requests now, and why: '' (it serves), 'switch' or 'file' (a file on its own machine).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.control_server_nodes ADD COLUMN maintenance text NOT NULL DEFAULT '';

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.control_server_nodes DROP COLUMN maintenance;
