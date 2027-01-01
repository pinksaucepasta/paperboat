-- +goose Up
-- gone_at of a published host service: set while its machine no longer sees the device (1120 does the same for the
-- hosts of a subnet).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.machine_port_names ADD COLUMN gone_at timestamptz;

-- +goose Down
-- Forward only.
