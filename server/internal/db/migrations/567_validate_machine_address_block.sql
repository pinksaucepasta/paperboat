-- +goose Up
-- Validates the check 565 added NOT VALID (SHARE UPDATE EXCLUSIVE: writers keep going).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.control_sync_leases VALIDATE CONSTRAINT control_sync_leases_address_slot_check;

-- +goose Down
-- Forward only.
