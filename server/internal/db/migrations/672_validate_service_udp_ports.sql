-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.machine_port_names VALIDATE CONSTRAINT machine_port_names_ports_check;

-- +goose Down
-- Forward only.
