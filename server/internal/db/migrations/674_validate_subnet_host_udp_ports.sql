-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.machine_subnet_hosts VALIDATE CONSTRAINT machine_subnet_hosts_ports_check;

-- +goose Down
-- Forward only.
