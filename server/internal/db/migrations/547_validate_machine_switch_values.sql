-- +goose Up
-- Validates the constraint 540 widened NOT VALID (SHARE UPDATE EXCLUSIVE: writers keep going).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machines VALIDATE CONSTRAINT user_machines_configured_capabilities_check;
ALTER TABLE paperboat.user_machines VALIDATE CONSTRAINT user_machines_observed_capabilities_check;

-- +goose Down
-- Forward only.
