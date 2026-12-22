-- +goose Up
-- Validates the checks 591 added NOT VALID (SHARE UPDATE EXCLUSIVE: writers keep going).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.machine_port_names VALIDATE CONSTRAINT machine_port_names_kind_check;
ALTER TABLE paperboat.machine_port_names VALIDATE CONSTRAINT machine_port_names_kind_fields_check;
ALTER TABLE paperboat.machine_port_names VALIDATE CONSTRAINT machine_port_names_kind_scope_check;
ALTER TABLE paperboat.machine_port_names VALIDATE CONSTRAINT machine_port_names_address_check;
ALTER TABLE paperboat.machine_port_names VALIDATE CONSTRAINT machine_port_names_target_check;
ALTER TABLE paperboat.machine_port_names VALIDATE CONSTRAINT machine_port_names_ports_check;
ALTER TABLE paperboat.machine_port_names VALIDATE CONSTRAINT machine_port_names_mac_check;

-- +goose Down
-- Forward only.
