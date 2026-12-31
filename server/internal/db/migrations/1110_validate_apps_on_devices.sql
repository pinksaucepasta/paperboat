-- +goose Up
-- Validates the checks and keys 1109 added NOT VALID (SHARE UPDATE EXCLUSIVE: writers keep going).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.machine_port_names VALIDATE CONSTRAINT machine_port_names_kind_check;
ALTER TABLE paperboat.machine_port_names VALIDATE CONSTRAINT machine_port_names_kind_fields_check;
ALTER TABLE paperboat.machine_port_names VALIDATE CONSTRAINT machine_port_names_kind_scope_check;
ALTER TABLE paperboat.machine_port_names VALIDATE CONSTRAINT machine_port_names_device_fkey;
ALTER TABLE paperboat.machine_port_names VALIDATE CONSTRAINT machine_port_names_network_fkey;

-- +goose Down
-- Forward only.
