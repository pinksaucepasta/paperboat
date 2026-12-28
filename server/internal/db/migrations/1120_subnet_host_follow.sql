-- +goose Up
-- A found device keeps working when its LAN address changes: mac is how the publishing machine knows it again (follow),
-- gone_at is set while that machine no longer sees it (the list shows it as gone; it keeps its address). first_seen
-- says which of two rows for one card is the one people know.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.machine_subnet_hosts
 ADD COLUMN mac macaddr,
 ADD COLUMN gone_at timestamptz,
 ADD COLUMN first_seen timestamptz NOT NULL DEFAULT now();

-- +goose Down
-- Forward only.
