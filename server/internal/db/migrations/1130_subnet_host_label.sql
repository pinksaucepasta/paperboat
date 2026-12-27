-- +goose Up
-- label is what a found device is called while it has no name of its own ("Xiaomi device"): kept apart from name, so
-- that a scan it sleeps through never replaces its name.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.machine_subnet_hosts ADD COLUMN label text NOT NULL DEFAULT 'Network device';

-- +goose Down
-- Forward only.
