-- +goose Up
-- Validates the check 1106 added NOT VALID (SHARE UPDATE EXCLUSIVE: writers keep going).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.machine_port_names VALIDATE CONSTRAINT machine_port_names_kind_scope_check;

-- +goose Down
-- Forward only.
