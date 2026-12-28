-- +goose Up
-- A published host's open ports are found by themselves. ports stays the set that is served; ports_kept are the ones a
-- person added (a check never takes them away), ports_removed the ones a person took away (nothing puts them back),
-- ports_missed how many full checks in a row found a port closed, and ports_more that the device has more open ports
-- than are listed. ports_full_at is the last check of every TCP port, ports_full_requested_at that somebody opened the
-- device and waits for one.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.machine_port_names
 ADD COLUMN ports_kept text,
 ADD COLUMN ports_removed text,
 ADD COLUMN ports_missed jsonb,
 ADD COLUMN ports_more boolean NOT NULL DEFAULT false,
 ADD COLUMN ports_full_at timestamptz,
 ADD COLUMN ports_full_requested_at timestamptz;

-- +goose Down
-- Forward only.
