-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The device type the daemon reported in its pairing request (see 580); approval copies it to the machine row.
-- Nullable, no backfill.
ALTER TABLE paperboat.user_machine_pairings ADD COLUMN device_type_detected text;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_pairings DROP COLUMN device_type_detected;
