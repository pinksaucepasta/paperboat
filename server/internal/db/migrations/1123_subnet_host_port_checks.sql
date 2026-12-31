-- +goose Up
-- 1122 for the found devices of a subnet, which nobody edits by hand.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.machine_subnet_hosts
 ADD COLUMN ports_missed jsonb,
 ADD COLUMN ports_more boolean NOT NULL DEFAULT false,
 ADD COLUMN ports_full_at timestamptz,
 ADD COLUMN ports_full_requested_at timestamptz;

-- +goose Down
-- Forward only.
